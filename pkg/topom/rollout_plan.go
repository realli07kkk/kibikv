package topom

import (
	stdcontext "context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/ops"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/route"
)

type rolloutNode struct {
	Token        string `json:"token"`
	Address      string `json:"address"`
	Status       string `json:"status"`
	Version      string `json:"version,omitempty"`
	Artifact     string `json:"artifact,omitempty"`
	Clients      int    `json:"clients"`
	InFlight     int64  `json:"in_flight"`
	PendingBytes int64  `json:"pending_bytes,omitempty"`
	Dedicated    int    `json:"dedicated,omitempty"`
	Waiting      int    `json:"waiting,omitempty"`
	ReplyBytes   int64  `json:"reply_bytes,omitempty"`
	Blocked      int    `json:"blocked,omitempty"`
	drainProof   string
	expires      int64
	boot         string
	start        string
	primaryOnly  bool
	registered   bool
}
type rolloutPlan struct {
	Plan      string        `json:"plan_digest"`
	Digest    string        `json:"digest"`
	MinOnline int           `json:"min_online"`
	Available int           `json:"available"`
	Drain     int           `json:"drain_seconds"`
	Verify    int           `json:"verify_seconds"`
	Soak      int           `json:"soak_seconds"`
	Nodes     []rolloutNode `json:"nodes"`
	manifest  rolloutManifest
	shape     string
}

func rolloutHash(values ...any) string {
	b, _ := json.Marshal(values)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func rolloutShape(snap *topoSnapshot) string { return rolloutShapeDuringInit(snap, "") }
func rolloutShapeDuringInit(snap *topoSnapshot, initializing string) string {
	if len(snap.slots) != models.MaxSlotNum || snap.acl == nil || snap.aclPending || snap.sentinel == nil || snap.sentinel.OutOfSync || len(snap.proxy) < 2 || len(snap.proxy) > 128 {
		return ""
	}
	for _, s := range snap.slots {
		if s == nil || s.Action.State != "" || s.Action.Blocked != "" || s.GroupId <= 0 || snap.group[s.GroupId] == nil || len(snap.group[s.GroupId].Servers) == 0 {
			return ""
		}
	}
	for _, g := range snap.group {
		if g.OutOfSync || g.MasterPending || g.Election != nil || g.PitrJobID != "" || g.Promoting.State != "" {
			return ""
		}
		for _, server := range g.Servers {
			if server.Action.State != "" {
				return ""
			}
		}
	}
	nodes := map[string][]string{}
	for token, p := range snap.proxy {
		if p.ReinitRequired && token != initializing || p.Token != token || len(token) != 32 {
			return ""
		}
		if _, e := hex.DecodeString(token); e != nil {
			return ""
		}
		nodes[token] = []string{p.AdminAddr, p.ProxyAddr, p.DataCenter, p.ProtoType, rolloutHash(p.TLS, p.AdminTLS)}
	}
	versions := map[string]string{}
	for k, p := range snap.policies {
		if p != nil {
			versions[k] = p.Digest()
		}
	}
	return rolloutHash(nodes, snap.slots, snap.group, snap.sentinel, snap.forwardMethod, snap.acl.Revision, snap.acl.Enabled, snap.proxyQPSLimit, versions)
}

func rolloutStatus(ctx stdcontext.Context, snap *topoSnapshot, p *models.Proxy, v *proxy.RolloutStatus) string {
	if v == nil || v.Boot == "" || v.Start == "" || v.Token != p.Token || v.Start != p.StartTime {
		return "unknown"
	}
	now := time.Now().UnixMilli()
	if p.TLS != nil && p.TLS.ExpiresAt <= now || p.AdminTLS != nil && p.AdminTLS.ExpiresAt <= now {
		return "tls"
	}
	if v.Artifact == "" {
		return "disabled"
	}
	if b, err := hex.DecodeString(v.Artifact); err != nil || len(b) != sha256.Size || !v.Ready {
		return "offline"
	}
	if v.ReplyBytes < 0 || v.Blocked < 0 || v.Clients < 0 || v.InFlight < 0 || v.PendingBytes < 0 || v.Dedicated < 0 || v.Waiting < 0 || v.Waiting > v.Dedicated {
		return "unknown"
	}
	slots, err := snap.newContext().toSlotSliceWithin(ctx, snap.slots, p)
	if err != nil {
		return "unknown"
	}
	if v.NeedsReconcile || v.Routes == "" || v.Routes != route.StableDigest(slots, v.PrimaryOnly) {
		return "routes"
	}
	if v.ACLRevision != snap.acl.Revision || v.ACLEnabled != snap.acl.Enabled {
		return "acl"
	}
	if q := snap.proxyQPSLimit; shouldSyncProxyQPSLimit(q) && (v.QPS == nil || v.QPS.Revision != q.Revision || v.QPS.Limit != q.Limit) {
		return "qps"
	}
	for k, p := range snap.policies {
		if p != nil && p.Revision != 0 && (v.Policies[k].Revision != p.Revision || v.Policies[k].Digest != p.Digest()) {
			return "policy"
		}
	}
	if v.Draining {
		return "draining"
	}
	return "ready"
}

func (s *Topom) rolloutProbe(parent stdcontext.Context, snap *topoSnapshot, token string, change *proxy.Drain) rolloutNode {
	p := snap.proxy[token]
	n := rolloutNode{Token: token, Status: "unknown"}
	if p == nil || !s.IsOnline() {
		return n
	}
	n.Address = p.ProxyAddr
	c := s.newProxyClient(p)
	ctx, cancel := stdcontext.WithTimeout(parent, 2*time.Second)
	defer cancel()
	v, err := c.RolloutContext(ctx, change)
	if err != nil {
		return n
	}
	n.Status = rolloutStatus(ctx, snap, p, v)
	n.PendingBytes, n.Dedicated, n.Waiting = v.PendingBytes, v.Dedicated, v.Waiting
	n.drainProof, n.expires = v.DrainProof, v.Expires
	n.ReplyBytes, n.Blocked = v.ReplyBytes, v.Blocked
	n.boot, n.start, n.primaryOnly, n.registered = v.Boot, v.Start, v.PrimaryOnly, v.Registered
	n.Artifact, n.Version, n.Clients, n.InFlight = v.Artifact, v.Version, v.Clients, v.InFlight
	return n
}

func (s *Topom) rolloutPreview(ctx stdcontext.Context) (*rolloutPlan, error) {
	if s.verifier == nil || !s.config.TasksEnabled || !s.IsOnline() {
		return nil, fmt.Errorf("rollout unavailable")
	}
	m, e := loadRollout(s.config.ProxyRolloutFile)
	if e != nil {
		return nil, e
	}
	snap, e := s.readTopoSnapshot()
	if e != nil {
		return nil, e
	}
	shape := rolloutShape(snap)
	if shape == "" {
		return nil, fmt.Errorf("rollout requires stable slots, groups and 2..128 proxies")
	}
	keys := slices.Sorted(maps.Keys(snap.proxy))
	x := &rolloutPlan{Digest: m.SHA256, MinOnline: m.MinOnline, Drain: m.Drain, Verify: m.Verify, Soak: m.Soak,
		manifest: m, shape: shape, Nodes: make([]rolloutNode, len(keys))}
	// 不占用拓扑写锁等待网络。仅统计本次主动探测已证实的在线节点。
	var wg sync.WaitGroup
	sema := make(chan struct{}, 8)
	for i, key := range keys {
		if ctx.Err() != nil {
			break
		}
		sema <- struct{}{}
		wg.Go(func() {
			defer func() { <-sema }()
			x.Nodes[i] = s.rolloutProbe(ctx, snap, key, nil)
		})
	}
	wg.Wait()
	after, e := s.readTopoSnapshot()
	if e != nil || ctx.Err() != nil || rolloutShape(after) != shape {
		return nil, fmt.Errorf("rollout topology changed")
	}
	boots := make([]string, len(keys))
	for i, n := range x.Nodes {
		if n.Status == "ready" {
			x.Available++
		}
		boots[i] = rolloutHash(n.Token, n.boot, n.start, n.Artifact, n.primaryOnly, n.registered, n.Status)
	}
	x.Plan = rolloutHash(s.config.ProductName, m.fingerprint, shape, boots)
	return x, nil
}

func (x *rolloutPlan) node(token string) rolloutNode {
	for _, n := range x.Nodes {
		if n.Token == token {
			return n
		}
	}
	return rolloutNode{}
}

func (x *rolloutPlan) accepts(spec ops.Spec) bool {
	if x.Available <= x.MinOnline || spec.Digest != x.Digest || spec.Plan != x.Plan || len(spec.Targets) == 0 || len(spec.Targets) > 8 {
		return false
	}
	for _, token := range spec.Targets {
		n := x.node(token)
		if n.Status != "ready" || n.Artifact == spec.Digest {
			return false
		}
	}
	return true
}

func (a *apiServer) RolloutPreview(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if e := a.verifyXAuth(r); e != nil {
		a.writeError(w, e)
		return
	}
	v, e := a.topom.rolloutPreview(r.Context())
	if e != nil {
		a.writeError(w, e)
		return
	}
	a.writeJSON(w, v)
}
