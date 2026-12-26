package coreclient

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/models"
)

type targetKey struct{}

// WithCluster 只接收由调用方通过目录认证的身份，不能从请求头推导。
func WithCluster(r *http.Request, id models.ClusterIdentity) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), targetKey{}, id))
}

// 每个 Transport 绑定同一信任域。命令行服务凭据按部署配置，Console 额外绑定目录身份。
// 同名重新登记或目录撤销时替换整个对象，旧请求只能持有已失效的引用。
type cursor struct {
	identity models.ClusterIdentity
	lower    int64
	leader   leaderHint
	model    *legacyModel
}

func (t *Transport) PublishDirectory(scopes map[string]models.ClusterIdentity) {
	t.mu.Lock()
	defer t.mu.Unlock()
	next := make(map[string]*cursor, len(scopes))
	for name, id := range scopes {
		if name != id.Name || id.Validate() != nil {
			continue
		}
		if old := t.cursors[name]; old != nil && old.identity == id {
			next[name] = old
		} else {
			next[name] = &cursor{identity: id}
		}
	}
	t.cursors = next
	t.bound = true
}

func (t *Transport) target(r *http.Request, name string) *cursor {
	t.mu.Lock()
	defer t.mu.Unlock()
	if name == "" {
		return &cursor{}
	}
	id, _ := r.Context().Value(targetKey{}).(models.ClusterIdentity)
	if id.Name == "" {
		id.Name = name
	}
	c := t.cursors[name]
	if c == nil && !t.bound && id.Name == name {
		c = &cursor{identity: id}
		t.cursors[name] = c
	}
	if c == nil || c.identity != id {
		return nil
	}
	return c
}

func (t *Transport) floor(c *cursor) (int64, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if c == nil {
		return 0, false
	}
	return c.lower, c.identity.Name == "" || t.cursors[c.identity.Name] == c
}

func (c *cursor) matches(h http.Header) bool {
	id, g := h.Get("X-Kibikv-Cluster-Id"), h.Get("X-Kibikv-Generation")
	if c.identity.ID == "" || id == "" && g == "" {
		return true
	}
	return len(h.Values("X-Kibikv-Cluster-Id")) == 1 && len(h.Values("X-Kibikv-Generation")) == 1 &&
		id == c.identity.ID && g == strconv.FormatUint(c.identity.Generation, 10)
}

func (t *Transport) confirm(c *cursor, rev int64, h http.Header) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if c.identity.Name == "" || t.cursors[c.identity.Name] != c || rev <= 0 {
		return
	}
	c.lower = max(c.lower, rev)
	c.model = nil
	// 只有完整响应才影响下一次选址，响应头不能扩展信任范围。
	addr := h.Get("X-Kibikv-Leader")
	epoch, err := strconv.ParseInt(h.Get("X-Kibikv-Epoch"), 10, 64)
	if err == nil && epoch > 0 && epoch >= c.leader.epoch && slices.Contains(t.Hosts, addr) {
		c.leader = leaderHint{addr, epoch, time.Now().Add(5 * time.Second)}
	}
}

// 签名前合并同域下界。歧义或非法输入由原服务端校验，不能用缓存覆盖错误。
func requireRevision(r *http.Request, lower int64) int64 {
	q, err := url.ParseQuery(r.URL.RawQuery)
	headers := r.Header.Values(consoleauth.RevisionHeader)
	values, query := q["min_revision"]
	if err != nil || len(headers) > 1 || query && (len(headers) > 0 || len(values) != 1) {
		return lower
	}
	if !query {
		values = headers
	}
	value := ""
	if len(values) > 0 {
		value = values[0]
		n, err := strconv.ParseInt(value, 10, 64)
		if err != nil || n < 0 {
			return lower
		}
		if n >= lower {
			return n
		}
	}
	if lower == 0 {
		return lower
	}
	value = strconv.FormatInt(lower, 10)
	if query {
		q.Set("min_revision", value)
		r.URL.RawQuery = q.Encode()
	} else {
		r.Header.Set(consoleauth.RevisionHeader, value)
	}
	return lower
}

// 只旁路核对有版本的管理 JSON。大响应照常流式交付，放弃推进本次下界，避免无界复制。
type observedBody struct {
	io.ReadCloser
	expected int64
	data     []byte
	confirm  func([]byte)
}

func (b *observedBody) Read(buf []byte) (int, error) {
	n, err := b.ReadCloser.Read(buf)
	if b.confirm != nil {
		if len(b.data)+n > 1<<20 || (err != nil && err != io.EOF) {
			b.confirm = nil
			b.data = nil
		} else {
			b.data = append(b.data, buf[:n]...)
			if err == io.EOF || int64(len(b.data)) == b.expected {
				if (b.expected < 0 || int64(len(b.data)) == b.expected) && json.Valid(b.data) {
					b.confirm(b.data)
				}
				b.confirm = nil
				b.data = nil
			}
		}
	}
	return n, err
}

func staleRead(r *http.Request) *http.Response {
	const body = `{"error":"revision_unavailable"}`
	h := http.Header{"Content-Type": {"application/json"}, "Cache-Control": {"no-store"}}
	return &http.Response{Request: r, StatusCode: 503, Status: "503 Service Unavailable", Header: h, Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body))}
}

// 直接写响应按原接口区分固定成功值与结构化回执。两类响应都必须有原操作号和提交版本。
func (c *cursor) writeProof(path, operation, digest string, rev int64, h http.Header, raw, request []byte) bool {
	if rev <= 0 || len(h.Values(consoleauth.OperationHeader)) != 1 || h.Get(consoleauth.OperationHeader) != operation {
		return false
	}
	move := strings.HasPrefix(path, "/api/topom/slot-move/")
	task := strings.HasPrefix(path, "/api/topom/tasks/")
	if !move && !task {
		var message string
		return json.Unmarshal(raw, &message) == nil && message == "OK"
	}
	var rec models.OperationReceipt
	if json.Unmarshal(raw, &rec) != nil || rec.ID != operation || rec.Name != c.identity.Name || rec.Digest != digest || rec.Revision != rev || rec.State == "" ||
		c.identity.ID != "" && rec.ClusterIdentity != c.identity {
		return false
	}
	if move {
		return rec.Action == "slot-move"
	}
	return taskProof(request, rec)
}

func taskProof(request []byte, rec models.OperationReceipt) bool {
	var body struct {
		Action string `json:"action"`
	}
	return json.Unmarshal(request, &body) == nil && body.Action != "" && rec.Action == "tasks/"+body.Action && rec.State == "committed"
}

// 旧持久模式没有租约回执。只信任同一签名地址返回的完整持久模型，不由写响应缺头猜测模式。
// 目录身份、已确认版本或显式的租约模式始终优先。
type legacyModel struct {
	addr      string
	until     time.Time
	confirmed bool
}

// 读取开始即撤销旧依据。未读完、解析失败和更早发出的响应均不能恢复它。
func (t *Transport) replaceModel(c *cursor, p *legacyModel) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.bound && c.identity.ID == "" && t.cursors[c.identity.Name] == c && c.lower == 0 {
		c.model = p
	}
}

func (t *Transport) observeModel(c *cursor, p *legacyModel, raw []byte) {
	var model models.Topom
	if json.Unmarshal(raw, &model) != nil {
		return
	}
	id := models.ClusterIdentity{ID: model.ClusterID, Generation: model.Generation, Name: model.ProductName}
	if model.Leadership != nil || model.OwnerID == "" || id.Name != c.identity.Name || id.Validate() != nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if c.model == p {
		p.confirmed = true
	}
}

// 固定写出前已经取得的依据。同一地址的并发读取如果在写出后才返回，也不能补作本次写入的依据。
func (t *Transport) modelAtWrite(c *cursor, addr string) *legacyModel {
	t.mu.Lock()
	defer t.mu.Unlock()
	p := c.model
	if p == nil || !p.confirmed || p.addr != addr || !time.Now().Before(p.until) {
		return nil
	}
	return p
}

func (t *Transport) persistent(c *cursor, previous *legacyModel, h http.Header) bool {
	if len(h.Values(consoleauth.OperationHeader)) != 0 || len(h.Values("X-Kibikv-Revision")) != 0 {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.bound || c.identity.ID != "" || t.cursors[c.identity.Name] != c || c.lower > 0 {
		return false
	}
	if v := h.Values(consoleauth.ModeHeader); len(v) > 0 {
		return len(v) == 1 && v[0] == models.ManagedPersistent
	}
	return previous != nil && c.model == previous && time.Now().Before(previous.until)
}
