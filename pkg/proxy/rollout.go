package proxy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/realli07kkk/kibikv/internal/identifier"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/route"
	"github.com/realli07kkk/kibikv/pkg/utils"
	"github.com/realli07kkk/kibikv/pkg/utils/httpx"
)

var errProxyDraining = errors.New("proxy draining")
var leaseID = identifier.MustCompile(20, 64, "[a-zA-Z0-9_-]+")

type drainLease struct {
	id    string
	until time.Time
}

func (l drainLease) active(now time.Time) bool { return l.id != "" && now.Before(l.until) }

type Drain struct {
	Boot    string `json:"boot"`
	Lease   string `json:"lease"`
	Release bool   `json:"release,omitempty"`
}

// Proof 仅用于核对当前排空归属。读回的摘要不能用作续期或解除凭据。
func (d Drain) Proof() string {
	if d.Boot == "" || !leaseID.MatchString(d.Lease) {
		return ""
	}
	digest := sha256.Sum256([]byte(d.Boot + "\x00" + d.Lease))
	return hex.EncodeToString(digest[:])
}

type RolloutStatus struct {
	// 仅在显式申请接管核对时回传同一轮使用的实际路由。
	Slots          []*models.Slot           `json:"slots,omitempty"`
	Accepting      bool                     `json:"accepting"`
	Token          string                   `json:"token"`
	Boot           string                   `json:"boot"`
	Start          string                   `json:"start"`
	Artifact       string                   `json:"artifact"`
	Version        string                   `json:"version"`
	Routes         string                   `json:"routes"`
	Alive          bool                     `json:"alive"`
	Serving        bool                     `json:"serving"`
	NeedsReconcile bool                     `json:"needs_reconcile"`
	Ready          bool                     `json:"ready"`
	PrimaryOnly    bool                     `json:"primary_only"`
	Registered     bool                     `json:"registered"`
	ACLEnabled     bool                     `json:"acl_enabled"`
	ACLRevision    int64                    `json:"acl_revision"`
	QPS            *QPSLimitStats           `json:"qps,omitempty"`
	Policies       map[string]PolicyVersion `json:"policies,omitempty"`
	Clients        int                      `json:"clients"`
	InFlight       int64                    `json:"in_flight"`
	Draining       bool                     `json:"draining"`
	Expires        int64                    `json:"expires,omitempty"`
	ReplyBytes     int64                    `json:"reply_bytes,omitempty"`
	Blocked        int                      `json:"blocked,omitempty"`
	DrainProof     string                   `json:"drain_proof,omitempty"`
	PendingBytes   int64                    `json:"pending_bytes,omitempty"`
	Dedicated      int                      `json:"dedicated,omitempty"`
	Waiting        int                      `json:"waiting,omitempty"`
}

// 只在启用升级的进程启动时计算一次。运行时磁盘上的路径可能已指向下一版本。
func executableSHA() (string, error) {
	path, e := os.Executable()
	if e != nil {
		return "", e
	}
	f, e := os.Open(path)
	if e != nil {
		return "", e
	}
	defer f.Close()
	h := sha256.New()
	if _, e = io.Copy(h, f); e != nil {
		return "", e
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// RouteDigest 对比实际生效的路由。每轮下发的水位不参与摘要。
func RouteDigest(slots []*models.Slot, primaryOnly bool) string {
	return route.StableDigest(slots, primaryOnly)
}

func (p *Proxy) drain(d *Drain, now time.Time) (RolloutStatus, error) {
	m := &p.router.sessions
	v := RolloutStatus{Token: p.model.Token, Boot: m.boot, Start: p.model.StartTime, Artifact: p.artifactSHA, Version: utils.Version}
	m.registry.Lock()
	defer m.registry.Unlock()
	if now.IsZero() {
		now = time.Now()
	}
	if m.registry.drained != nil {
		return v, ErrClosedProxy
	}
	if d != nil {
		_, retired := m.retiredDrains[d.Proof()]
		if retired || v.Artifact == "" || d.Boot != m.boot || !leaseID.MatchString(d.Lease) ||
			m.drain.active(now) && m.drain.id != d.Lease ||
			d.Release && m.drain.id != d.Lease ||
			!d.Release && m.drain.id == d.Lease && !m.drain.active(now) {
			return v, errors.New("unsupported, changed or busy proxy")
		}
		if d.Release {
			m.drain.until = time.Time{} // 迟到的同号续期不得重建已解除的排空。
		} else {
			// 编排中断时不永久封住入口。从负载均衡中移除 Proxy仍由部署程序单独管理。
			if m.drain.id != "" && m.drain.id != d.Lease {
				if m.retiredDrains == nil {
					m.retiredDrains = make(map[string]struct{})
				}
				m.retiredDrains[Drain{Boot: m.boot, Lease: m.drain.id}.Proof()] = struct{}{}
			}
			m.drain = drainLease{d.Lease, now.Add(3 * time.Minute)}
		}
	}
	if m.drain.active(now) {
		v.Draining = true
		v.Expires = m.drain.until.Unix()
		v.DrainProof = Drain{Boot: m.boot, Lease: m.drain.id}.Proof()
	}
	v.Clients = len(m.registry.sessions)
	return v, nil
}

func (a *apiServer) Rollout(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if err := a.verifyXAuth(r); err != nil {
		a.writeError(w, err)
		return
	}
	var d *Drain
	if r.Method == http.MethodPut {
		d = new(Drain)
		data, e := io.ReadAll(http.MaxBytesReader(w, r.Body, 1024))
		if e != nil || httpx.DecodeStrictJSON(data, d) != nil {
			a.writeError(w, errors.New("invalid drain request"))
			return
		}
	}
	p := a.proxy
	v, err := p.drain(d, time.Time{})
	if err != nil {
		a.writeError(w, err)
		return
	}
	stats := p.Stats(0)
	v.Registered = p.config.EtcdRegisterOnline
	v.Ready = stats.Online && !stats.Closed && !stats.Sentinels.Switched &&
		(!v.Registered || stats.Registration != nil && stats.Registration.Registered && stats.Registration.EstimatedTTL > 0)
	v.PrimaryOnly = stats.Backend.PrimaryOnly
	slots := p.Slots()
	v.Routes = RouteDigest(slots, v.PrimaryOnly)
	if r.Method == http.MethodGet && r.URL.Query().Get("slots") == "1" {
		v.Slots = slots
	}
	// 获取路由与策略时可能被阻塞。必须核对仍是同一份排空，再读取剩余工作。
	last, err := p.drain(nil, time.Time{})
	if err != nil || last.DrainProof != v.DrainProof {
		a.writeError(w, errors.New("drain ownership changed"))
		return
	}
	v.Clients, v.Expires = last.Clients, last.Expires
	v.Accepting = stats.Online && !stats.Closed && !v.Draining
	v.Alive = !stats.Closed
	v.NeedsReconcile = v.Routes == "" || stats.Sentinels.Switched
	for _, state := range stats.Sentinels.Routes {
		if state.Since != 0 || state.Conflict != "" {
			v.NeedsReconcile = true
			break
		}
	}
	// 保留旧 Ready 语义，排空中的进程仍能被原升级器探活。
	v.Serving = v.Ready && !v.Draining && !v.NeedsReconcile
	v.ACLRevision = *stats.ACLRevision
	v.ACLEnabled = *stats.ACLAuthEnabled
	v.Policies = stats.Policies
	v.QPS = stats.QPSLimit
	work := p.router.remainingWork()
	v.ReplyBytes, v.Blocked = work.ReplyBytes, work.Blocked
	v.InFlight, v.PendingBytes, v.Dedicated, v.Waiting = work.InFlight, work.PendingBytes, work.Dedicated, work.Waiting
	a.writeJSON(w, v)
}

func (c *ApiClient) Rollout(d *Drain) (*RolloutStatus, error) {
	return c.RolloutContext(context.Background(), d)
}

func (c *ApiClient) RolloutContext(ctx context.Context, d *Drain) (*RolloutStatus, error) {
	if c.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.timeout)
		defer cancel()
	}
	url := c.encodeURL("/api/proxy/rollout/%s", c.xauth)
	v := new(RolloutStatus)
	if d != nil {
		return v, c.ApiPutJsonWithContext(ctx, url, d, v)
	}
	return v, c.ApiGetJsonWithContext(ctx, url, v)
}

// ObserveRoutes 使用调用方的总时限。旧版不返回 slot 列表，单独回读时不能假定进程未换代。
func (c *ApiClient) ObserveRoutes(ctx context.Context) (*RolloutStatus, bool, error) {
	v := new(RolloutStatus)
	url := c.encodeURL("/api/proxy/rollout/%s", c.xauth) + "?slots=1"
	if err := c.ApiGetJsonWithContext(ctx, url, v); err != nil {
		return nil, false, err
	}
	if v.Slots != nil {
		return v, false, nil
	}
	if err := c.ApiGetJsonWithContext(ctx, c.encodeURL("/api/proxy/slots/%s", c.xauth), &v.Slots); err != nil {
		return nil, true, err
	}
	// 旧版的两次 HTTP 读取可能落在同一 token 的不同进程，或者正好跨过一次下发。
	// 使用同一截止时间再读标识和摘要，不把新 slot 表归到旧启动实例。
	var after RolloutStatus
	if err := c.ApiGetJsonWithContext(ctx, url, &after); err != nil {
		return nil, true, err
	}
	if after.Slots != nil || v.Token != after.Token || v.Boot != after.Boot || v.Start != after.Start ||
		v.PrimaryOnly != after.PrimaryOnly || v.Routes != after.Routes || v.Routes != RouteDigest(v.Slots, v.PrimaryOnly) ||
		v.Ready != after.Ready || v.Draining != after.Draining {
		return nil, true, errors.New("legacy proxy changed during route inspection")
	}
	return v, true, nil
}
