package topom

import (
	stdcontext "context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"slices"
	"sort"
	"sync/atomic"
	"time"

	"github.com/realli07kkk/kibikv/pkg/backup"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/ops"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/utils/redis"
)

// LeaseView 只能读取当前 Master 持锁期间的固定版本快照。它没有抢锁、持久修改或运行旧控制器的能力。
type LeaseSnapshot interface {
	models.Client
	models.PrefixReader
	Bound(models.Resource, string) bool
	BindingCount() int
}
type leaseReader struct {
	current atomic.Pointer[LeaseSnapshot]
}

func (l *leaseReader) Read(k string, m bool) ([]byte, error) { return (*l.current.Load()).Read(k, m) }
func (l *leaseReader) ReadPrefix(k string) (map[string][]byte, error) {
	return (*l.current.Load()).ReadPrefix(k)
}
func (l *leaseReader) List(k string, m bool) ([]string, error) { return (*l.current.Load()).List(k, m) }
func (l *leaseReader) Update(string, []byte) error             { return ErrNotOnline }
func (l *leaseReader) Create(string, []byte) error             { return ErrNotOnline }
func (l *leaseReader) Delete(string) error                     { return ErrNotOnline }
func (l *leaseReader) Close() error                            { return nil }

type LeaseView struct {
	probeBudget time.Duration
	topom       *Topom
	reader      *leaseReader
	handler     http.Handler
}

func NewLeaseView(config *Config, opts ManagedOptions, model models.Topom, snap LeaseSnapshot) (*LeaseView, error) {
	if opts.Validate() != nil || opts.Name != config.ProductName || config.ConsoleGatewayKeyFile == "" || model.Leadership == nil {
		return nil, fmt.Errorf("invalid lease identity")
	}
	m := &managedRuntime{lease: true, ManagedOptions: opts, resources: make(map[string]models.Resource)}
	for _, r := range opts.Resources {
		m.resources[r.Address] = r
	}
	l := &leaseReader{}
	l.current.Store(&snap)
	s, err := newTopom(l, config, m)
	if err != nil {
		return nil, err
	}
	s.model.OwnerID = model.OwnerID
	s.model.Token = model.Token
	s.model.StartTime = model.StartTime
	s.online = true
	s.onlineFlag.Store(true)
	return &LeaseView{topom: s, reader: l, handler: s.otel.HTTP(newApiServer(s))}, nil
}
func (v *LeaseView) Close()                                           { v.topom.Close() }
func (v *LeaseView) ServeHTTP(w http.ResponseWriter, r *http.Request) { v.handler.ServeHTTP(w, r) }

// LeaseScopes 仅用于描述经完整拓扑和归属校验的局部冲突。普通错误仍阻塞整个集群。
type LeaseScopes struct {
	Groups  map[int]string `json:"groups"`
	Slots   []int          `json:"slots"`
	Proxies []string       `json:"proxies"`
}

func (x *LeaseScopes) Error() string { return "restricted_resources" }
func (x *LeaseScopes) AllowsEmptyGroup(gid int) bool {
	return x != nil && gid > 0 && gid <= models.MaxGroupId && x.Groups[gid] == ""
}

// Refresh 还充当空闲集群的真实写路径自检。调用者须持有提交串行许可。
func (v *LeaseView) Refresh(snap LeaseSnapshot, term models.Term) error {
	s := v.topom
	s.topoWriteMu.Lock()
	defer s.topoWriteMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	v.reader.current.Store(&snap)
	s.lockRevision.Store(term.Epoch)
	s.observations.lockConfirmed.Store(1)
	s.dirtyCacheAll()
	for _, load := range []func() error{s.loadPendingSlots, s.loadRouteJournal, s.loadOperations, s.loadPendingACL, s.loadPace} {
		if err := load(); err != nil {
			return fmt.Errorf("recovery_record_invalid")
		}
	}
	ctx, err := s.newContext()
	if err != nil {
		return fmt.Errorf("snapshot_invalid")
	}
	if len(ctx.sentinel.Servers) > 0 {
		return fmt.Errorf("sentinel_authority")
	}
	if len(s.pendingSlots) > 0 || s.routeJournal.Load().PendingCount() != 0 || len(s.aclSync.pending) != 0 {
		return fmt.Errorf("pending_control_operation")
	}
	if raw, err := snap.Read(models.SlotSelectionPath(term.Name), false); err != nil || raw != nil {
		return fmt.Errorf("pending_slot_selection")
	}
	for _, op := range s.operations.Load().Entries {
		if op.NeedsReview(term.Epoch) {
			return fmt.Errorf("unresolved_operation")
		}
	}
	scopes := &LeaseScopes{Groups: map[int]string{}}
	assigned := false
	for i, slot := range ctx.slots {
		if slot == nil || slot.Id != i {
			return fmt.Errorf("invalid_slot")
		}
		if len(ctx.proxy) > 0 {
			if raw, err := snap.Read(models.SlotPath(term.Name, i), true); err != nil || len(raw) == 0 {
				return fmt.Errorf("incomplete_slot_table")
			}
		}
		assigned = assigned || slot.GroupId != 0
		if slot.Action.State != models.ActionNothing || slot.Action.Blocked != "" || slot.Action.TargetId != 0 {
			if slot.GroupId <= 0 || slot.Action.TargetId <= 0 || slot.Action.TargetId == slot.GroupId || ctx.group[slot.Action.TargetId] == nil || len(ctx.group[slot.Action.TargetId].Servers) == 0 ||
				!slices.Contains([]string{models.ActionPending, models.ActionPreparing, models.ActionPrepared, models.ActionMigrating, models.ActionFinished}, slot.Action.State) {
				return fmt.Errorf("migration_review_required")
			}
			scopes.Groups[slot.GroupId] = "migration_review_required"
			scopes.Groups[slot.Action.TargetId] = "migration_review_required"
			scopes.Slots = append(scopes.Slots, i)
		}
		if slot.GroupId != 0 && (ctx.group[slot.GroupId] == nil || len(ctx.group[slot.GroupId].Servers) == 0) {
			return fmt.Errorf("unstable_slot")
		}
	}
	if len(ctx.proxy) > 0 && !assigned {
		return fmt.Errorf("empty_slot_table")
	}
	members := 0
	for id, g := range ctx.group {
		if g == nil || g.Id != id || !g.ValidMasterState() || g.Id < 1 || g.Id > models.MaxGroupId {
			return fmt.Errorf("unstable_group")
		}
		if g.OutOfSync || g.Promoting.State != "" && g.Failover == nil || g.MasterPending || g.PitrJobID != "" || g.Election != nil || g.Promoting.Planned != nil {
			scopes.Groups[g.Id] = "unstable_group"
		}
		if g.Failover != nil {
			raw, err := snap.Read(models.FailoverPath(term.Name), true)
			var active models.Failover
			if err != nil || json.Unmarshal(raw, &active) != nil || active.Group != g.Id || active.OperationID != g.Failover.OperationID || active.ClusterIdentity != term.ClusterIdentity {
				return fmt.Errorf("failover_record_invalid")
			}
		}
		for _, srv := range g.Servers {
			if srv == nil {
				return fmt.Errorf("server_ownership_mismatch")
			}
			if srv.Action.State != models.ActionNothing && srv.Action.State != "synced" {
				scopes.Groups[g.Id] = "pending_replication"
			}
			resource := s.managed.resources[srv.Addr]
			if resource.Kind != "server" || !snap.Bound(resource, models.GroupPath(term.Name, g.Id)) {
				return fmt.Errorf("server_ownership_mismatch")
			}
			members++
		}
	}
	for token, p := range ctx.proxy {
		if p == nil || token != p.Token {
			return fmt.Errorf("proxy_ownership_mismatch")
		}
		r := s.managed.resources[p.AdminAddr]
		if !r.MatchesProxy(p, term.Name) || !snap.Bound(r, models.ProxyPath(term.Name, p.Token)) {
			return fmt.Errorf("proxy_ownership_mismatch")
		}
		members++
	}
	if members != snap.BindingCount() {
		return fmt.Errorf("binding_mismatch")
	}
	if len(scopes.Groups) > 0 {
		if raw, err := snap.Read(models.FailoverPath(term.Name), false); err != nil || raw != nil {
			return fmt.Errorf("authority_conflict")
		}
		for token := range ctx.proxy {
			scopes.Proxies = append(scopes.Proxies, token)
		}
		slices.Sort(scopes.Proxies)
		return scopes
	}
	return nil
}

// RouteProgress 只描述本轮已核对的入口，不授予在线、解锁或清源许可。
type RouteProgress struct {
	Required, Confirmed, Stopped int
	Conflict, Checked            bool
}

// 仅再次探测运行身份、复制和稳定拓扑，绝不执行 REPLICAOF 或迁移。每个入口必须先
// 设置选主版本再签收完整配置。入口无响应、旧进程或旧停服证明一律不能替代回执。
func (v *LeaseView) Reconcile(parent stdcontext.Context, t models.Term, valid func() bool, progress func(), beforeApply func() (models.Term, bool), record func(*models.Proxy, string) error) error {
	return v.ReconcileRoutes(parent, t, valid, progress, beforeApply, record, &RouteProgress{})
}

// ReconcileRoutes 将计数返回给当前选主版本。调用方不能把部分统计用作所有目标的凭据。
func (v *LeaseView) ReconcileRoutes(parent stdcontext.Context, t models.Term, valid func() bool, progress func(), beforeApply func() (models.Term, bool), record func(*models.Proxy, string) error, result *RouteProgress) error {
	*result = RouteProgress{}
	s := v.topom
	snap, err := s.readTopoSnapshot()
	if err != nil {
		return err
	}
	for _, p := range snap.proxy {
		if p.Stopped != nil && p.StoppedFor(t.ClusterIdentity) {
			result.Stopped++
		} else {
			result.Required++
		}
	}
	servers := make(map[string]*RedisStats)
	proxies := make(map[string]*ProxyStats)
	for _, g := range snap.group {
		var replicationID string
		for i, srv := range g.Servers {
			// 尚未通过重新加入检查的原主库及其他原副本均不参与新路由。
			if g.Failover != nil && g.Failover.Phase == models.Completed && i > 0 {
				continue
			}
			if !valid() {
				return ErrNotOnline
			}
			budget := 2 * time.Second
			if v.probeBudget > 0 {
				budget = min(budget, v.probeBudget)
			}
			probe, cancel := stdcontext.WithTimeout(parent, budget)
			c, err := redis.NewClientWithContext(probe, srv.Addr, s.config.BackendAuthIdentity(), budget)
			if err != nil {
				cancel()
				return fmt.Errorf("server_unreachable")
			}
			started := time.Now()
			info, err := c.Info()
			c.Close()
			cancel()
			if err != nil || info["run_id"] != s.managed.resources[srv.Addr].BootID || info["server_name"] != valkeyServerName || info["master_replid"] == "" {
				return fmt.Errorf("server_identity_changed")
			}
			if i == 0 {
				replicationID = info["master_replid"]
				if info["role"] != "master" {
					return fmt.Errorf("primary_changed")
				}
			} else if (info["role"] != "slave" && info["role"] != "replica") || net.JoinHostPort(info["master_host"], info["master_port"]) != g.Servers[0].Addr || info["master_link_status"] != "up" || info["master_replid"] != replicationID || info["master_sync_in_progress"] != "0" {
				return fmt.Errorf("replication_changed")
			}
			sample := newRedisStatsFromInfo(info)
			sample.sampled, sample.UnixTime = started, started.Unix()
			servers[srv.Addr] = sample
			progress()
		}
	}
	key := s.verifier.Root.Derive("proxy-control")
	type target struct {
		model     *models.Proxy
		api       *proxy.ApiClient
		admission models.Admission
		config    *proxy.StableConfig
	}
	var targets []target
	for _, p := range snap.proxy {
		if !valid() {
			return ErrNotOnline
		}
		if p.Stopped != nil {
			if !p.StoppedFor(t.ClusterIdentity) {
				result.Conflict = true
				return fmt.Errorf("proxy_stop_invalid")
			}
			continue
		}
		c := s.newProxyClient(p)
		c.SetTimeout(2 * time.Second)
		actual, err := c.Model()
		if err != nil || actual.ControlProtocol != models.LeaseProtocol || !s.managed.resources[p.AdminAddr].MatchesProxy(actual, t.Name) {
			result.Conflict = err == nil
			return fmt.Errorf("proxy_unverified")
		}
		a := models.Admission{Term: t, Token: p.Token, StartTime: p.StartTime}
		if !valid() || c.Admit(parent, a, nil, key) != nil {
			return fmt.Errorf("proxy_fence_pending")
		}
		progress()
		cfg, err := snap.admissionConfig(parent, t, p, snap.slots)
		if err != nil {
			return err
		}
		targets = append(targets, target{actual, c, a, cfg})
	}
	if len(targets) == 0 && len(snap.proxy) > 0 {
		return fmt.Errorf("all_proxies_stopped")
	}
	if len(targets) > 0 {
		current, ok := beforeApply()
		if !ok || !current.SameOwner(t) {
			return ErrNotOnline
		}
		t = current
	}
	// 只有全部目标的身份及路由都核实并进入逐项确认后，差额才是可采集样本。
	result.Checked = true
	for _, target := range targets {
		if !valid() {
			return ErrNotOnline
		}
		target.admission.Term = t
		digest, err := target.api.AdmitWithReceipt(parent, target.admission, target.config, key)
		if err != nil || !valid() || record(target.model, digest) != nil {
			return fmt.Errorf("proxy_receipt_pending")
		}
		sampled := time.Now()
		stats, err := target.api.StatsSimple()
		if err != nil || !stats.Online || stats.Closed {
			result.Conflict = err == nil
			return fmt.Errorf("proxy_not_online")
		}
		result.Confirmed++
		proxies[target.model.Token] = &ProxyStats{Stats: stats, sampled: sampled, UnixTime: sampled.Unix()}
		progress()
	}
	if !valid() {
		return ErrNotOnline
	}
	// 复用刚刚核实的只读样本，避免老的周期刷新器自动上线或修改 Proxy。
	s.mu.Lock()
	s.stats.servers, s.stats.proxies = servers, proxies
	s.publishStatsView()
	s.mu.Unlock()
	return nil
}

// 仅在 Master 通过恢复检查后运行只读采样，不启动自动收敛、任务或迁移后台逻辑。
func (v *LeaseView) Observe() {
	s := v.topom
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.otel.MetricsEnabled() {
		s.startPeriodic("leased metrics", s.monitorPeriod(), func() { s.captureHistory(time.Now()) })
	}
}

// 仅转接已有的无副作用执行器。逐台探测前重新确认 Master 身份，旧策略发布与部署脚本
// 不走此入口。归档读取固定的本机来源，写入独占目录，最后核对拓扑与每份文件。
func (v *LeaseView) RunShared(ctx stdcontext.Context, x ops.Ticket, permit func() bool) ops.Completion {
	s := v.topom
	failed := ops.Completion{State: ops.Failed}
	unknown := ops.Completion{State: ops.Review}
	if ctx.Err() != nil || !permit() {
		return unknown
	}
	switch x.Kind {
	case ops.Health, ops.Balance:
		result := s.runTask(ctx, x.Spec, func(int, string) {})
		if result.State == ops.Succeeded {
			return ops.Completion{State: ops.Succeeded, Detail: result.Message}
		}
	case ops.Probe:
		for i, token := range x.Spec.Targets {
			if !permit() || ctx.Err() != nil {
				unknown.ConfirmedTargets = i
				return unknown
			}
			if s.runTaskTarget(ctx, x.Spec, token).State != ops.Succeeded {
				failed.ConfirmedTargets = i
				failed.Detail = fmt.Sprintf("已确认 %d / %d 台，后续停止", i, len(x.Spec.Targets))
				return failed
			}
		}
		return ops.Completion{State: ops.Succeeded, ConfirmedTargets: len(x.Spec.Targets), Detail: fmt.Sprintf("探测正常 %d 台", len(x.Spec.Targets))}
	case ops.Archive:
		if !s.config.BackupEnabled {
			return failed
		}
		h := backup.Hooks{Topology: func() (backup.Topology, error) {
			if ctx.Err() != nil || !permit() {
				return backup.Topology{}, ErrNotOnline
			}
			return s.backupTopology()
		}, Slot: func(k string) int { return int(proxy.Hash([]byte(k)) % models.MaxSlotNum) }}
		result, digest, err := backup.CollectManaged(ctx, s.config.Options, s.config.ProductName, x.ArchiveID, h)
		if err != nil {
			return unknown
		}
		return ops.Completion{State: ops.Succeeded, Artifact: &ops.Artifact{ID: result.ID, Digest: digest, Bytes: result.Bytes, Groups: result.Groups}}
	}
	return failed
}

// 路由摘要和副本优先级按入口生成，必须与完整准入使用相同的排序和派发初始版本。
func (snap *topoSnapshot) admissionConfig(parent stdcontext.Context, t models.Term, p *models.Proxy, mappings []*models.SlotMapping) (*proxy.StableConfig, error) {
	slots, err := snap.newContext().toSlotSliceWithin(parent, mappings, p)
	if err != nil {
		return nil, fmt.Errorf("unstable_route")
	}
	stampDispatchVersion(slots, t.Epoch, 1)
	cfg := &proxy.StableConfig{Slots: slots, ACL: snap.acl, QPS: snap.proxyQPSLimit}
	for _, h := range snap.policies {
		if h != nil && h.Revision > 0 {
			cfg.Policies = append(cfg.Policies, h.Policy)
		}
	}
	sort.Slice(cfg.Policies, func(i, j int) bool { return cfg.Policies[i].Kind < cfg.Policies[j].Kind })

	return cfg, nil
}

// 提交前只读核对所有登记入口，包括进程标识和控制协议。不能沿用上轮回执。
func (s *Topom) verifyMoveEntry(ctx stdcontext.Context, t models.Term, p *models.Proxy) error {
	if p == nil || p.Stopped != nil || p.SlotMoveProtocol != models.SlotMoveProtocol || p.AdmissionEpoch != t.Epoch || p.ReinitRequired {
		return fmt.Errorf("slot move requires all admitted entries")
	}
	probe, cancel := stdcontext.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	actual, err := s.newProxyClient(p).ModelContext(probe)
	if err != nil || actual.ControlProtocol != models.LeaseProtocol || actual.SlotMoveProtocol != models.SlotMoveProtocol ||
		actual.Token != p.Token || actual.StartTime != p.StartTime || !s.managed.resources[p.AdminAddr].MatchesProxy(actual, t.Name) {
		return fmt.Errorf("slot move requires current entry identity and protocol")
	}
	return nil
}

// PlanSlotMove 只从已核对的拓扑中取得进程、组地址和每个入口的目标路由。
func (v *LeaseView) PlanSlotMove(ctx stdcontext.Context, t models.Term, id string, slot, from, to int) (models.SlotMove, error) {
	m := models.SlotMove{Term: t, ID: id, Slot: slot, From: from, To: to}
	s := v.topom
	snap, err := s.readTopoSnapshot()
	if err != nil {
		return m, err
	}
	if slot < 0 || slot >= len(snap.slots) || from <= 0 || from == to || to <= 0 || len(snap.proxy) == 0 || snap.slots[slot].GroupId != from {
		return m, fmt.Errorf("invalid slot ownership")
	}
	for _, side := range []struct {
		gid    int
		server *models.Resource
		master *models.MasterEvidence
	}{{from, &m.Source, &m.SourceMaster}, {to, &m.Target, &m.TargetMaster}} {
		g := snap.group[side.gid]
		if g == nil || len(g.Servers) == 0 || g.Servers[0] == nil {
			return m, fmt.Errorf("missing group primary")
		}
		*side.server = s.managed.resources[g.Servers[0].Addr]
		*side.master = g.Master
	}
	m.Method = snap.forwardMethod
	mappings := slices.Clone(snap.slots)
	mappings[slot] = &models.SlotMapping{Id: slot, GroupId: to}
	for _, p := range snap.proxy {
		if err := s.verifyMoveEntry(ctx, t, p); err != nil {
			return m, err
		}
		cfg, err := snap.admissionConfig(ctx, t, p, mappings)
		if err != nil {
			return m, err
		}
		m.Entries = append(m.Entries, models.SlotMoveEntry{Token: p.Token, Address: p.AdminAddr, Boot: p.StartTime, Before: p.AdmissionDigest, After: cfg.Digest(), Route: *cfg.Slots[slot]})
	}
	sort.Slice(m.Entries, func(i, j int) bool { return m.Entries[i].Token < m.Entries[j].Token })
	return m, nil
}

// ApplySlotMove 不重试丢失回执的入口。阶段交接由 Core 独立判断全部结果。
func (v *LeaseView) ApplySlotMove(ctx stdcontext.Context, t models.Term, entry models.SlotMoveEntry, q models.SlotMovePermit) error {
	s := v.topom
	p := &models.Proxy{Token: entry.Token, AdminAddr: entry.Address}
	client := s.newProxyClient(p)
	return client.ApplySlotMove(ctx, models.Admission{Term: t, Token: entry.Token, StartTime: entry.Boot}, q, s.verifier.Root.Derive("proxy-control"))
}
