package proxy

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

// 一个受管进程从冷启动开始拒绝所有旧管理写。唯一允许写的入口显式设置选主版本，
// 在同一串行区核验整份稳定路由和运行身份。未分类的新旧路由默认拒绝。
type controlGate struct {
	move      *GuardedMove
	mu        sync.Mutex
	id        models.ClusterIdentity
	key       consoleauth.Key
	reader    models.TermReader
	endpoints string
	installed models.Term
	applied   string
	frozen    map[int]string
}

func WithControl(id models.ClusterIdentity, endpoints string, key consoleauth.Key, reader models.TermReader) Option {
	return func(p *Proxy) { p.control = &controlGate{id: id, key: key, reader: reader, endpoints: endpoints} }
}

type StableConfig struct {
	Slots    []*models.Slot        `json:"slots"`
	ACL      *models.ACL           `json:"acl,omitempty"`
	QPS      *models.ProxyQPSLimit `json:"qps,omitempty"`
	Policies []models.Policy       `json:"policies,omitempty"`
}
type controlMessage struct {
	Move *models.SlotMovePermit `json:"move,omitempty"`
	models.Admission
	Route  *models.RoutePermit `json:"route,omitempty"`
	Nonce  string              `json:"nonce"`
	Config *StableConfig       `json:"config,omitempty"`
	Proof  string              `json:"proof"`
}
type admissionReceipt struct {
	models.Admission
	Applied string `json:"applied"`
	Proof   string `json:"proof"`
}

func (m controlMessage) digest() string {
	m.Proof = ""
	data, _ := json.Marshal(m)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}
func (c *ApiClient) Admit(ctx context.Context, a models.Admission, cfg *StableConfig, key consoleauth.Key) error {
	_, err := c.AdmitWithReceipt(ctx, a, cfg, key)
	return err
}

// AdmitWithReceipt 仅在目标身份、完整请求摘要及签名都核对通过后返回回执。
func (c *ApiClient) AdmitWithReceipt(ctx context.Context, a models.Admission, cfg *StableConfig, key consoleauth.Key) (string, error) {
	if c.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.timeout)
		defer cancel()
	}
	return c.controlRequest(ctx, controlMessage{Admission: a, Config: cfg}, key)
}

func (c *ApiClient) ApplyRoutePermit(ctx context.Context, a models.Admission, q models.RoutePermit, key consoleauth.Key) error {
	_, err := c.controlRequest(ctx, controlMessage{Admission: a, Route: &q}, key)
	return err
}
func (c *ApiClient) controlRequest(ctx context.Context, msg controlMessage, key consoleauth.Key) (string, error) {
	msg.Nonce = rand.Text()
	digest := msg.digest()
	msg.Proof = key.Attest("control-v1", digest)
	var ack admissionReceipt
	if err := c.ApiPutJsonWithContext(ctx, c.encodeURL("/api/proxy/control/%s", c.xauth), msg, &ack); err != nil {
		return "", err
	}
	if ack.Admission != msg.Admission || ack.Applied != digest || !key.ValidAttestation(ack.Proof, "receipt-v1", digest) {
		return "", fmt.Errorf("invalid Proxy admission receipt")
	}
	// 持久回执比较同一选主版本下的配置意图。阶段切换会改变完整消息签名，但不会改变配置摘要。
	return msg.Config.digest(), nil
}

// Digest 用完整准入配置核对迁移前后每个入口各自的路由。
func (c *StableConfig) Digest() string { return c.digest() }
func (c *StableConfig) digest() string {
	data, _ := json.Marshal(c)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func (p *Proxy) controlRequests(next http.Handler) http.Handler {
	if p.control == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			next.ServeHTTP(w, r)
			return
		}
		if r.Method != http.MethodPut || !rpc.ConstantTimeCompareString(r.URL.EscapedPath(), "/api/proxy/control/"+p.XAuth()) || r.URL.RawQuery != "" {
			http.Error(w, "control term required", http.StatusConflict)
			return
		}
		var msg controlMessage
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<20))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&msg) != nil || decoder.Decode(new(any)) != io.EOF {
			http.Error(w, "invalid control request", 400)
			return
		}
		ack, err := p.admit(r.Context(), msg)
		if err != nil {
			http.Error(w, "control admission rejected", 409)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ack)
	})
}

func (p *Proxy) admit(ctx context.Context, msg controlMessage) (admissionReceipt, error) {
	var ack admissionReceipt
	g := p.control
	t := msg.Term
	digest := msg.digest()
	if len(msg.Nonce) < 24 || t.ClusterIdentity != g.id || t.Protocol != models.LeaseProtocol || t.Epoch <= 0 || msg.Token != p.model.Token || msg.StartTime != p.model.StartTime ||
		!g.key.ValidAttestation(msg.Proof, "control-v1", digest) {
		return ack, fmt.Errorf("identity mismatch")
	}
	if msg.Config != nil {
		if len(msg.Config.Slots) != models.MaxSlotNum {
			return ack, fmt.Errorf("incomplete stable topology")
		}
		for i, s := range msg.Config.Slots {
			if s == nil || s.Id != i || s.Locked || s.MigrateFrom != "" || s.MigrateFromGroupId != 0 || s.DispatchEpoch != t.Epoch || s.DispatchSeq != 1 || (s.ForwardMethod != models.ForwardSync && s.ForwardMethod != models.ForwardSemiAsync) || s.MigrateMaster != (models.MasterEvidence{}) {
				return ack, fmt.Errorf("invalid stable route")
			}
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if p.IsClosed() || t.Epoch < g.installed.Epoch || (t.Epoch == g.installed.Epoch && (!t.SameOwner(g.installed) || t.Mod < g.installed.Mod)) {
		return ack, fmt.Errorf("stale control term")
	}
	if t.Phase != models.Recovering && t.Phase != models.Ready && t.Phase != models.RecoveryOnly {
		return ack, fmt.Errorf("unexpected phase")
	}
	verify := func() error {
		check, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		return g.reader.CheckTerm(check, t)
	}
	if err := verify(); err != nil {
		return ack, err
	}
	if g.move != nil {
		if t != g.move.term || msg.Route != nil {
			g.move.blocked.Store(true)
			p.router.slots[g.move.permit.Slot].publishBlocked()
		}
		if msg.Config != nil || msg.Route != nil {
			return ack, errRouteConflict
		}
	}
	if msg.Move != nil {
		if msg.Config != nil || msg.Route != nil || g.move != nil || !t.SameOwner(g.installed) || t.Phase != models.Ready {
			return ack, errRouteConflict
		}
		if err := p.applySlotMove(ctx, t, *msg.Move); err != nil {
			return ack, err
		}
	} else if msg.Route != nil {
		if msg.Config != nil || !t.SameOwner(g.installed) || t.Phase != models.RecoveryOnly {
			return ack, fmt.Errorf("route permit not installed")
		}
		if err := p.applyPermit(ctx, t, *msg.Route); err != nil {
			return ack, err
		}
	} else if msg.Config == nil {
		if t.Epoch > g.installed.Epoch {
			g.applied = ""
		}
		g.installed = t
	} else {
		intent := msg.Config.digest()
		if len(g.frozen) != 0 || !t.SameOwner(g.installed) || t.Phase == models.RecoveryOnly || (g.applied != "" && g.applied != intent) {
			return ack, fmt.Errorf("term not admitted or conflicting intent")
		}
		if g.applied == "" {
			if err := p.installStable(msg.Config, verify); err != nil {
				return ack, err
			}
			g.applied = intent
		}
	}
	return admissionReceipt{Admission: msg.Admission, Applied: digest, Proof: g.key.Attest("receipt-v1", digest)}, nil
}

// 新进程在全部检查完成前不开放业务。已在线进程只核对稳定事实，不能以管理
// 重新选主为由退回旧路由、改主或重新启动。错误不会把部分预检结果变成成功回执。
func (p *Proxy) installStable(c *StableConfig, verify func() error) error {
	if p.IsOnline() {
		actual := p.Slots()
		for i, s := range c.Slots {
			cur := actual[i]
			if cur.Locked || cur.BackendAddr != s.BackendAddr || cur.BackendAddrGroupId != s.BackendAddrGroupId || cur.MigrateFrom != "" || cur.BackendMaster != s.BackendMaster {
				return fmt.Errorf("existing route conflict")
			}
		}
		return verify()
	}
	if c.ACL != nil && c.ACL.Revision > 0 {
		if err := p.SetACL(c.ACL); err != nil {
			return err
		}
	}
	if c.QPS != nil && c.QPS.Revision > 0 {
		if err := p.SetQPSLimit(&QPSLimitConfig{Revision: c.QPS.Revision, Limit: c.QPS.Limit}); err != nil {
			return err
		}
	}
	for _, policy := range c.Policies {
		if err := p.router.applyPolicy(p.model.Token, policy); err != nil {
			return err
		}
	}
	if err := verify(); err != nil {
		return err
	}
	if err := p.FillSlots(c.Slots); err != nil {
		return err
	}
	if err := verify(); err != nil {
		return err
	}
	p.SetTopomAdminAddr(p.control.endpoints + "/clusters/" + p.control.id.Name)
	return p.Start()
}
