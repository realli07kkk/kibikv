package topom

import (
	stdcontext "context"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/ops"
	"github.com/realli07kkk/kibikv/pkg/route"
	"github.com/realli07kkk/kibikv/pkg/utils/httpx"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

// RecoveryView 是一次只读核对。它不解锁、不触发重试，也不将缺失的样本解释为成功。
// 只返回核对所需的字段，不转发原始 INFO、凭据、本地路径或任意后端错误正文。
type RecoveryView struct {
	EvidenceOnly        bool              `json:"evidence_only,omitempty"`
	Shared              *ops.SharedReport `json:"shared_tasks,omitempty"`
	Restrictions        []ops.Restriction `json:"restrictions,omitempty"`
	Placement           *ClusterPlacement `json:"placement,omitempty"`
	Operations          *ops.Ledger       `json:"operations"`
	OperationsUncertain bool              `json:"operations_uncertain"`
	Review              []string          `json:"review_operations,omitempty"`
	Epoch               int64             `json:"local_epoch"`
	Owner               bool              `json:"owner_confirmed"`
	Changed             bool              `json:"snapshot_changed"`
	Sampled             int64             `json:"sampled_unix"`
	Journal             *route.Journal    `json:"dispatches"`
	Uncertain           bool              `json:"journal_uncertain"`
	PendingSlots        int64             `json:"pending_assignments"`
	Slots               []RecoverySlot    `json:"slot_actions,omitempty"`
	Proxies             []RecoveryProxy   `json:"proxies"`
	Groups              []RecoveryGroup   `json:"groups"`
}

// ClusterPlacement 只在集群清单核对时按需返回。保持与本次 Recovery 同一份拓扑，
// 避免分两次请求混用主库切换或迁移 slot 前后的映射。
type ClusterPlacement struct {
	Product         string               `json:"product"`
	Dashboard       string               `json:"dashboard"`
	Owners          []int                `json:"owners"`
	Proxies         map[string][2]string `json:"proxies"`
	Sentinels       []string             `json:"sentinels"`
	SentinelPending bool                 `json:"sentinel_pending"`
	Secure          bool                 `json:"dashboard_protected"`
	Metrics         bool                 `json:"metrics"`
	Restore         bool                 `json:"restore"`
}

type RecoverySlot struct {
	ID      int    `json:"id"`
	Index   int    `json:"index"`
	State   string `json:"state"`
	From    int    `json:"source"`
	To      int    `json:"target"`
	Blocked bool   `json:"blocked"`
}

type RecoveryProxy struct {
	Token          string           `json:"token"`
	State          string           `json:"state"`
	ExpectedStart  string           `json:"expected_start"`
	Start          string           `json:"start,omitempty"`
	Boot           string           `json:"boot,omitempty"`
	Legacy         bool             `json:"legacy,omitempty"`
	PrimaryOnly    bool             `json:"primary_only"`
	Draining       bool             `json:"draining"`
	Accepting      bool             `json:"accepting"`
	Serving        bool             `json:"serving"`
	ReinitRequired bool             `json:"reinit_required"`
	Comparison     route.Comparison `json:"routes"`
}

type RecoveryGroup struct {
	ID               int                     `json:"id"`
	Master           models.MasterEvidence   `json:"evidence,omitzero"`
	Election         *models.MasterCandidate `json:"pending_election,omitempty"`
	OutOfSync        bool                    `json:"out_of_sync"`
	Promotion        string                  `json:"promotion,omitempty"`
	Plan             string                  `json:"plan,omitempty"`
	Submitted        bool                    `json:"submitted,omitempty"`
	Maintenance      string                  `json:"pitr_job_id,omitempty"`
	MaintenanceSlots []int                   `json:"maintenance_slots,omitempty"`
	Servers          []RecoveryServer        `json:"servers"`
}

type RecoveryServer struct {
	Loading        string `json:"loading,omitempty"`
	Syncing        string `json:"master_sync_in_progress,omitempty"`
	Address        string `json:"address"`
	Action         string `json:"replication_action,omitempty"`
	State          string `json:"state"`
	Role           string `json:"role,omitempty"`
	RunID          string `json:"run_id,omitempty"`
	Upstream       string `json:"upstream,omitempty"`
	Link           string `json:"link,omitempty"`
	ReplID         string `json:"master_replid,omitempty"`
	Previous       string `json:"master_replid2,omitempty"`
	Offset         string `json:"master_repl_offset,omitempty"`
	PreviousOffset string `json:"second_repl_offset,omitempty"`
	ReplicaOffset  string `json:"slave_repl_offset,omitempty"`
}

func (s *Topom) sampleRecoveryProxy(ctx stdcontext.Context, snap *topoSnapshot, p *models.Proxy, dst *RecoveryProxy) {
	got, legacy, err := s.newProxyClient(p).ObserveRoutes(ctx)
	if err != nil {
		return
	}
	dst.Start, dst.Boot, dst.PrimaryOnly, dst.Legacy = got.Start, got.Boot, got.PrimaryOnly, legacy
	dst.Draining, dst.Accepting, dst.Serving = got.Draining, got.Accepting, got.Serving
	if got.Token != p.Token || got.Start == "" || got.Start != p.StartTime || got.Boot == "" {
		dst.State = "identity_changed"
		return
	}
	want, err := snap.newContext().toSlotSliceWithin(ctx, snap.slots, p)
	if err != nil {
		return
	}
	cmp, err := route.Compare(want, got.Slots, got.PrimaryOnly)
	if err != nil {
		return
	}
	dst.Comparison = cmp
	switch {
	case cmp.MaxEpoch > s.lockRevision.Load():
		dst.State = "newer_owner"
	case p.ReinitRequired:
		dst.State = "reinit_required"
	case len(cmp.Different) > 0:
		dst.State = "route_drift"
	case len(cmp.Evidence) > 0:
		dst.State = "master_evidence"
	case legacy:
		dst.State = "legacy"
	case got.NeedsReconcile:
		dst.State = "check_routes"
	case !got.Ready:
		dst.State = "offline"
	case got.Draining:
		dst.State = "draining"
	default:
		dst.State = "matched"
	}
}

func (s *Topom) sampleRecoveryServer(ctx stdcontext.Context, dst *RecoveryServer) {
	st := s.newRedisStats(ctx, dst.Address, 500*time.Millisecond, s.probeRedisStats)
	if st == nil || st.Error != nil || st.Timeout {
		return
	}
	info := st.Stats
	dst.Loading, dst.Syncing = info["loading"], info["master_sync_in_progress"]
	dst.Role, dst.RunID = info["role"], info["run_id"]
	dst.Upstream, dst.Link = info["master_addr"], info["master_link_status"]
	dst.ReplID, dst.Previous = info["master_replid"], info["master_replid2"]
	dst.Offset, dst.PreviousOffset, dst.ReplicaOffset = info["master_repl_offset"], info["second_repl_offset"], info["slave_repl_offset"]
}

func (g *RecoveryGroup) classify() {
	for i := range g.Servers {
		x := &g.Servers[i]
		switch {
		case x.Role == "" || x.RunID == "":
			continue
		case i == 0 && x.Role != "master", i > 0 && x.Role != "slave" && x.Role != "replica":
			x.State = "role_mismatch"
		case i > 0 && x.Upstream != g.Servers[0].Address:
			x.State = "upstream_mismatch"
		case i > 0 && x.Link != "up":
			x.State = "link_unconfirmed"
		case x.ReplID == "" || x.Offset == "" || i > 0 && g.Servers[0].State != "matched":
			x.State = "history_unknown"
		case i > 0 && x.ReplID != g.Servers[0].ReplID:
			x.State = "history_mismatch"
		default:
			x.State = "matched"
		}
	}
}

// 只允许一个并发核对，所有节点共享截止时间与八个执行器，单个失联入口不延长整轮。
func (s *Topom) Recovery(parent stdcontext.Context) (*RecoveryView, error) {
	return s.recovery(parent, false)
}

func (s *Topom) recovery(parent stdcontext.Context, includePlacement bool) (*RecoveryView, error) {
	if !s.recoveryBusy.CompareAndSwap(false, true) {
		return nil, fmt.Errorf("recovery inspection in progress")
	}
	defer s.recoveryBusy.Store(false)
	if err := parent.Err(); err != nil {
		return nil, err
	}
	snap, err := s.readTopoSnapshot()
	if err != nil {
		return nil, err
	}
	ctx, cancel := stdcontext.WithTimeout(parent, 4*time.Second)
	defer cancel()
	v := &RecoveryView{Epoch: s.lockRevision.Load(), Sampled: time.Now().Unix(), Journal: s.routeJournal.Load(), Uncertain: s.journalUncertain.Load(), PendingSlots: s.pendingSlotCount.Load()}
	v.Operations = s.operations.Load()
	if includePlacement {
		cfg := s.config
		p := &ClusterPlacement{Product: cfg.ProductName, Dashboard: s.model.AdminAddr, Owners: make([]int, models.MaxSlotNum),
			Proxies: make(map[string][2]string, len(snap.proxy)), Metrics: s.otel.MetricsEnabled(),
			Secure:  cfg.Files.Enabled() && cfg.ConsoleGatewayKeyFile != "" && cfg.AuditEnabled,
			Restore: cfg.BackupEnabled && cfg.BackupRestoreEnabled}
		for _, slot := range snap.slots {
			p.Owners[slot.Id] = slot.GroupId
		}
		for token, node := range snap.proxy {
			p.Proxies[token] = [2]string{node.ProxyAddr, node.AdminAddr}
		}
		if snap.sentinel != nil {
			p.Sentinels = slices.Clone(snap.sentinel.Servers)
			p.SentinelPending = snap.sentinel.OutOfSync
		}
		v.Placement = p
	}
	v.OperationsUncertain = s.operationsUncertain.Load()
	if v.Operations != nil {
		for id, r := range v.Operations.Entries {
			if r.NeedsReview(v.Epoch) {
				v.Review = append(v.Review, id)
			}
		}
		slices.Sort(v.Review)
	}
	for _, m := range snap.slots {
		if a := m.Action; a.State != models.ActionNothing || a.Blocked != "" {
			v.Slots = append(v.Slots, RecoverySlot{ID: m.Id, Index: a.Index, State: a.State, From: m.GroupId, To: a.TargetId, Blocked: a.Blocked != ""})
		}
	}
	var work []func(stdcontext.Context)
	proxies := models.SortProxy(snap.proxy)
	v.Proxies = make([]RecoveryProxy, len(proxies))
	for i, p := range proxies {
		x := &v.Proxies[i]
		*x = RecoveryProxy{Token: p.Token, ExpectedStart: p.StartTime, State: route.Unknown, ReinitRequired: p.ReinitRequired}
		work = append(work, func(ctx stdcontext.Context) { s.sampleRecoveryProxy(ctx, snap, p, x) })
	}
	groups := models.SortGroup(snap.group)
	v.Groups = make([]RecoveryGroup, len(groups))
	for i, g := range groups {
		r := &v.Groups[i]
		*r = RecoveryGroup{ID: g.Id, Master: g.Master, Election: g.Election, OutOfSync: g.OutOfSync || g.MasterPending, Promotion: g.Promoting.State, Maintenance: g.PitrJobID, Servers: make([]RecoveryServer, len(g.Servers))}
		if p := g.Promoting.Planned; p != nil {
			r.Plan, r.Submitted = p.ID, p.Submitted
		}
		for j, m := range g.Servers {
			x := &r.Servers[j]
			*x = RecoveryServer{Address: m.Addr, Action: m.Action.State, State: route.Unknown}
			work = append(work, func(ctx stdcontext.Context) { s.sampleRecoveryServer(ctx, x) })
		}
	}
	jobs := make(chan func(stdcontext.Context), len(work))
	for _, fn := range work {
		jobs <- fn
	}
	close(jobs)
	var wg sync.WaitGroup
	for range min(8, len(work)) {
		wg.Go(func() {
			for job := range jobs {
				if ctx.Err() != nil {
					return
				}
				req, stop := stdcontext.WithTimeout(ctx, 900*time.Millisecond)
				job(req)
				stop()
			}
		})
	}
	wg.Wait()
	for i := range v.Groups {
		v.Groups[i].classify()
	}
	v.Owner = s.confirmOwnershipContext(ctx) == nil
	v.Changed = v.Operations != s.operations.Load() || s.topo.Load() != snap || v.Journal != s.routeJournal.Load() || v.Epoch != s.lockRevision.Load()
	if err := parent.Err(); err != nil {
		return nil, err
	}
	return v, nil
}

func (a *apiServer) Recovery(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if err := a.verifyXAuth(r); err != nil {
		a.writeError(w, err)
		return
	}
	v, err := a.topom.recovery(r.Context(), r.URL.Query().Get("placement") == "1")
	if err != nil {
		a.writeError(w, err)
		return
	}
	a.writeJSON(w, v)
}

func (c *ApiClient) Recovery() (*RecoveryView, error) {
	return c.recovery("")
}

func (c *ApiClient) InspectPlacement() (*RecoveryView, error) {
	return c.recovery("?placement=1")
}

func (c *ApiClient) recovery(query string) (*RecoveryView, error) {
	v := new(RecoveryView)
	if err := rpc.ApiGetJsonWithTimeout(c.encodeURL("/api/topom/recovery/%s", c.xauth)+query, v, 5*time.Second); err != nil {
		return nil, err
	}
	return v, nil
}

type RecoveryAck struct {
	ID      string `json:"operation_id"`
	Epoch   int64  `json:"epoch"`
	Version int64  `json:"version"`
}

// 仅归档上次接管前的操作记录，保留原锁版本和 outcome。它不影响路由、实际进程、队列执行和组维护锁。
func (s *Topom) acknowledgeOperation(ctx stdcontext.Context, ack RecoveryAck) error {
	if err := s.confirmOwnershipContext(ctx); err != nil {
		return err
	}
	if ack.Epoch <= 0 || ack.Version <= 0 || ack.Epoch >= s.lockRevision.Load() {
		return fmt.Errorf("expected previous epoch and record version")
	}
	l := s.operations.Load()
	op, ok := l.Entries[ack.ID]
	if !ok {
		return fmt.Errorf("operation not found")
	}
	if op.Kind == ops.PITR {
		snap, err := s.readTopoSnapshot()
		if err != nil {
			return err
		}
		if g := snap.group[op.Group]; g != nil && g.PitrJobID == ack.ID {
			return fmt.Errorf("PITR maintenance still active")
		}
	}
	return s.updateOperation(ack.ID, op.Kind, func(r *ops.Operation) error {
		if r.Epoch != ack.Epoch || r.Version != ack.Version || !r.NeedsReview(s.lockRevision.Load()) {
			return fmt.Errorf("operation changed or already reviewed")
		}
		r.State = ops.Closed
		return nil
	})
}

func (a *apiServer) AckRecovery(w http.ResponseWriter, r *http.Request) {
	if err := a.verifyXAuth(r); err != nil {
		a.writeError(w, err)
		return
	}
	var ack RecoveryAck
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1024))
	if err != nil || httpx.DecodeStrictJSON(b, &ack) != nil {
		a.writeError(w, fmt.Errorf("invalid recovery acknowledgement"))
		return
	}
	if err := a.topom.acknowledgeOperation(r.Context(), ack); err != nil {
		a.writeError(w, err)
		return
	}
	a.writeJSON(w, "OK")
}

func (c *ApiClient) AckRecovery(ack RecoveryAck) error {
	return rpc.ApiPutJsonWithTimeout(c.encodeURL("/api/topom/recovery/ack/%s", c.xauth), ack, nil, 5*time.Second)
}

// LoadLeaseInventory 从同一份已验权快照读取核对范围。受限接管时可能尚未完成资源归属核验，
// 不对记录中的地址发请求，也不把存量记录当作在线角色或路由确认。
func (v *RecoveryView) LoadLeaseInventory(snap LeaseSnapshot, name string) error {
	s := &Topom{store: models.NewStore(snap, name), config: &Config{ProductName: name}}
	if err := s.loadPendingSlots(); err != nil {
		return err
	}
	if err := s.loadRouteJournal(); err != nil {
		return err
	}
	v.EvidenceOnly = true
	v.PendingSlots = s.pendingSlotCount.Load()
	v.Journal = s.routeJournal.Load()
	groups, err := s.store.ListGroup()
	if err != nil {
		return err
	}
	proxies, err := s.store.ListProxy()
	if err != nil {
		return err
	}
	slots, err := s.store.SlotMappings()
	if err != nil {
		return err
	}
	maintenance := map[int][]int{}
	for _, m := range slots {
		if m == nil {
			continue
		}
		if a := m.Action; a.State != models.ActionNothing || a.Blocked != "" || a.TargetId != 0 {
			v.Slots = append(v.Slots, RecoverySlot{ID: m.Id, Index: a.Index, State: a.State, From: m.GroupId, To: a.TargetId, Blocked: a.Blocked != ""})
		}
		if g := groups[m.GroupId]; g != nil && g.PitrJobID != "" {
			maintenance[m.GroupId] = append(maintenance[m.GroupId], m.Id)
		}
	}
	for _, p := range models.SortProxy(proxies) {
		v.Proxies = append(v.Proxies, RecoveryProxy{Token: p.Token, ExpectedStart: p.StartTime, State: route.Unknown, ReinitRequired: p.ReinitRequired})
	}
	for _, g := range models.SortGroup(groups) {
		r := RecoveryGroup{ID: g.Id, Master: g.Master, Election: g.Election, OutOfSync: g.OutOfSync || g.MasterPending, Promotion: g.Promoting.State, Maintenance: g.PitrJobID, MaintenanceSlots: maintenance[g.Id]}
		if p := g.Promoting.Planned; p != nil {
			r.Plan, r.Submitted = p.ID, p.Submitted
		}
		for _, member := range g.Servers {
			if member == nil {
				return fmt.Errorf("invalid group member")
			}
			r.Servers = append(r.Servers, RecoveryServer{Address: member.Addr, Action: member.Action.State, State: route.Unknown})
		}
		v.Groups = append(v.Groups, r)
	}
	return nil
}
