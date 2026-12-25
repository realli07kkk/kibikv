package topom

import (
	stdcontext "context"
	"maps"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/realli07kkk/kibikv/pkg/failover"
	"github.com/realli07kkk/kibikv/pkg/models"
)

type FailoverDecision struct {
	Group     int    `json:"group"`
	Reason    string `json:"reason"`
	Candidate string `json:"candidate,omitempty"`
}
type FailoverStatus struct {
	Mode            string             `json:"mode"`
	Epoch           int64              `json:"epoch"`
	Sampled         time.Time          `json:"sampled_at"`
	Decisions       []FailoverDecision `json:"groups,omitempty"`
	Operation       string             `json:"operation_id,omitempty"`
	Phase           string             `json:"phase,omitempty"`
	Blocked         string             `json:"blocked,omitempty"`
	FenceGeneration int64              `json:"fence_generation,omitempty"`
	Times           map[string]int64   `json:"times_ms,omitempty"`
}

// 每次选出 Master 后单独构造，在该节点串行执行。重新选主后不得沿用先前的巡检结果授权。
type FailoverController struct {
	sample   atomic.Pointer[failoverSample]
	metrics  *FailoverMetrics
	suspect  map[int]string
	mode     string
	timing   models.FailoverTimings
	platform failover.Platform
	last     time.Time
	status   atomic.Pointer[FailoverStatus]
}

func NewFailoverController(policy models.FailoverPolicy, p failover.Platform, metrics *FailoverMetrics) *FailoverController {
	timing, err := policy.Timings()
	if err != nil {
		policy.Mode = models.FailoverOff
	}
	if metrics == nil {
		metrics = &FailoverMetrics{}
	}
	return &FailoverController{metrics: metrics, suspect: map[int]string{}, mode: policy.EffectiveMode(), timing: timing, platform: p}
}
func (c *FailoverController) Status() *FailoverStatus { return c.status.Load() }

func (c *FailoverController) publish(t models.Term, f *models.Failover, list []FailoverDecision, reason string) {
	v := &FailoverStatus{Mode: c.mode, Epoch: t.Epoch, Sampled: time.Now().UTC(), Decisions: list, Blocked: reason}
	if f != nil {
		v.Operation, v.Phase, v.FenceGeneration = f.OperationID, f.Phase, f.FenceGeneration
		v.Times = maps.Clone(f.Times)
	}
	if reason != "" && reason != "promotion_pending" && reason != "fence_reclaimed" {
		c.metrics.blocked.Add(1)
	}
	c.status.Store(v)
}

// 再次探测异常节点不占拓扑锁，同时最多八条新连接。使用单独的 INFO 连接，重新选主后丢弃旧请求的迟到结果。
type groupProbe struct {
	servers []string
	health  map[string]*ServerHealth
	stats   map[string]*RedisStats
}

func (c *FailoverController) probe(ctx stdcontext.Context, s *Topom, g *models.Group) groupProbe {
	b := groupProbe{health: map[string]*ServerHealth{}, stats: map[string]*RedisStats{}}
	for _, srv := range g.Servers {
		b.servers = append(b.servers, srv.Addr)
	}
	values := make([]*RedisStats, len(b.servers))
	var wg sync.WaitGroup
	work := make(chan int, len(values))
	for i := range values {
		work <- i
	}
	close(work)
	for range min(8, len(values)) {
		wg.Go(func() {
			for i := range work {
				if ctx.Err() != nil {
					return
				}
				values[i] = s.newRedisStats(ctx, b.servers[i], c.timing.Probe, s.probeRedisStats)
			}
		})
	}
	wg.Wait()
	for i, addr := range b.servers {
		b.stats[addr] = values[i]
		h := newServerHealth(values[i])
		h.Probe = values[i] != nil
		b.health[addr] = h
	}
	return b
}

func (b groupProbe) decide(s *Topom, g *models.Group, maxDown int) FailoverDecision {
	d := FailoverDecision{Group: g.Id, Reason: "no_candidate"}
	if len(b.servers) == 0 {
		d.Reason = "empty_group"
		return d
	}
	primary := b.health[b.servers[0]]
	if !primary.Probe || primary.Missing || primary.CommandError {
		d.Reason = "probe_inconclusive"
		return d
	}
	if !primary.Timeout && primary.Error == "" {
		d.Reason = "healthy"
		if primary.Role != "master" || primary.Loading || primary.RunID != s.managed.resources[b.servers[0]].BootID {
			d.Reason = "primary_changed"
		}
		return d
	}
	var history string
	for _, addr := range b.servers[1:] {
		h := b.health[addr]
		if !h.Probe || h.CommandError || h.Timeout || h.Error != "" || h.Missing {
			d.Reason = "replica_unconfirmed"
			return d
		}
		if h.RunID != s.managed.resources[addr].BootID || h.MasterAddr != b.servers[0] || h.Role != "slave" && h.Role != "replica" {
			d.Reason = "replica_changed"
			return d
		}
		if h.MasterLinkStatus == "up" {
			d.Reason = "primary_still_linked"
			return d
		}
		if history != "" && h.ReplID != history {
			d.Reason = "history_conflict"
			return d
		}
		history = h.ReplID
		if h.MasterLinkDownSinceSeconds > int64(maxDown) {
			d.Reason = "replica_too_old"
		}
	}
	if addr := PromotionCandidate(b.servers, b.health, maxDown); addr != "" {
		d.Candidate = addr
		d.Reason = "candidate"
	}
	return d
}

func (c *FailoverController) preflight(ctx stdcontext.Context, t models.Term, s *Topom, snap *topoSnapshot, g *models.Group, b groupProbe, d FailoverDecision) (*models.Group, string) {
	if c.platform == nil || len(snap.sentinel.Servers) > 0 || g.Failover != nil || g.Election != nil || g.Promoting.State != "" || g.Promoting.Planned != nil || g.PitrJobID != "" || g.MasterPending || g.OutOfSync {
		return nil, "authority_conflict"
	}
	candidate := b.health[d.Candidate]
	if candidate == nil || b.stats[d.Candidate].Stats["kibikv_control_protocol"] != "1" {
		return nil, "server_unprotected"
	}
	// 自动切换仅对经独立核验的组开放。其他副本也必须具备管理保护。
	for _, a := range b.servers[1:] {
		if b.stats[a] == nil || b.stats[a].Stats["kibikv_control_protocol"] != "1" {
			return nil, "server_unprotected"
		}
	}
	f := &models.Failover{ClusterIdentity: t.ClusterIdentity, Group: g.Id, OperationID: uuid.NewString(), Epoch: t.Epoch, Phase: models.Preparing, Master: g.Master,
		Source: s.managed.resources[b.servers[0]], Candidate: s.managed.resources[d.Candidate], History: candidate.ReplID, Offset: candidate.Offset, MaxDown: c.timing.DownSeconds,
		Times: map[string]int64{models.Preparing: time.Now().UnixMilli()}}
	for _, m := range snap.slots {
		if m.Action.State != "" || m.Action.TargetId != 0 || m.Action.Blocked != "" {
			return nil, "migration_pending"
		}
		if m.GroupId == g.Id {
			f.Slots = append(f.Slots, m.Id)
		}
	}
	if len(f.Slots) == 0 || len(snap.proxy) == 0 || len(snap.proxy) > 96 {
		return nil, "entry_unconfirmed"
	}
	live := 0
	for _, token := range slices.Sorted(maps.Keys(snap.proxy)) {
		p := snap.proxy[token]
		if p.ReinitRequired || p.AdmissionEpoch <= 0 || p.AdmissionDigest == "" || p.FailoverProtocol != 1 {
			return nil, "entry_unconfirmed"
		}
		if p.Stopped != nil {
			if !p.StoppedFor(t.ClusterIdentity) {
				return nil, "entry_unconfirmed"
			}
			f.Entries = append(f.Entries, models.FailoverEntry{Token: p.Token, Boot: p.StartTime, Epoch: p.AdmissionEpoch, Digest: p.AdmissionDigest, Stopped: p.Stopped.Receipt})
			continue
		}
		live++
		api := s.newProxyClient(p)
		api.SetTimeout(c.timing.Probe)
		actual, err := api.Model()
		if err != nil || actual.FailoverProtocol != 1 || !s.managed.resources[p.AdminAddr].MatchesProxy(actual, t.Name) {
			return nil, "entry_unconfirmed"
		}
		f.Entries = append(f.Entries, models.FailoverEntry{Token: p.Token, Boot: p.StartTime, Epoch: p.AdmissionEpoch, Digest: p.AdmissionDigest})
	}
	if live == 0 {
		return nil, "entry_unconfirmed"
	}
	if c.platform.PreFenceCheck(ctx, t, f) != nil {
		return nil, "fence_unavailable"
	}
	guard := promotionGuard{master: f.Source.Address, runID: f.Candidate.BootID, replID: f.History, maxDown: f.MaxDown}
	next := cloneGroup(g)
	next.Failover = f
	next.Promoting.Index = slices.Index(b.servers, d.Candidate)
	next.Promoting.State = models.ActionPreparing
	next.Promoting.RunID, next.Promoting.ReplID, next.Promoting.MaxDown = guard.runID, guard.replID, guard.maxDown
	next.Promoting.HAUnsubmitted = true
	return next, ""
}

type AdvancePromotion func(*models.Group) (int64, error)

// Step 只接受已核对的快照。一次最多开启一个组动作，其余组保留本轮判定。
// Master 仍处于 recovering 时只取证，普通巡检即使外部连接异常也不能直接提升。
func (c *FailoverController) Step(ctx stdcontext.Context, v *LeaseView, t models.Term, f *models.Failover, valid func() bool, advance AdvancePromotion) string {
	if c.mode == models.FailoverOff && f == nil {
		return ""
	}
	s := v.topom
	v.probeBudget = c.timing.Probe
	snap, err := s.readTopoSnapshot()
	if err != nil {
		return "snapshot_invalid"
	}
	if f != nil {
		if f.Phase == models.Completed {
			if h, err := s.health(ctx, nil, false); err == nil {
				c.sampleHealth(h, time.Now())
			}
		}
		if f.Hold != "" {
			reason := f.Hold
			if f.Hold == "old_writer_unknown" && t.Phase == models.RecoveryOnly {
				reason = c.freezeConflict(ctx, t, s, snap, f, valid, advance)
			}
			c.publish(t, f, nil, reason)
			return reason
		}
		if c.platform == nil || c.mode != models.FailoverAuto || snap.group[f.Group] == nil {
			return "authority_conflict"
		}
		if f.Phase == models.Completed || (t.Epoch > f.Epoch && (f.Phase == models.PromotionPossiblySubmitted || f.Phase == models.RoleConfirmed || f.Phase == models.RouteConfirmed)) {
			reason := c.checkFence(ctx, t, s, snap, f, valid, advance)
			c.publish(t, f, nil, reason)
			return reason
		}
		if t.Phase != models.RecoveryOnly {
			return "promotion_pending"
		}
		reason := c.continuePromotion(ctx, t, s, snap, f, valid, advance)
		c.publish(t, f, nil, reason)
		return reason
	}
	if v := c.status.Load(); v != nil && v.Operation != "" {
		c.last = time.Time{}
	}
	if time.Since(c.last) < c.timing.Interval {
		return ""
	}
	c.last = time.Now()
	// Ready 的正常核对已收集所有成员样本。只有可疑、缺测或过期的组需要额外连接。
	health, err := s.health(ctx, nil, false)
	if err != nil {
		return "snapshot_invalid"
	}
	var decisions []FailoverDecision
	var proposal *models.Group
	for _, gid := range slices.Sorted(maps.Keys(snap.group)) {
		if !valid() || ctx.Err() != nil {
			return "leadership_uncertain"
		}
		g := snap.group[gid]
		if t.Phase == models.Ready && len(g.Servers) > 0 {
			a := g.Servers[0].Addr
			h := health.Servers[a]
			if h != nil && !h.Loading && h.Error == "" && !h.Timeout && h.Role == "master" && h.RunID == s.managed.resources[a].BootID && time.Since(time.Unix(0, h.SampledAt)) <= c.timing.Interval {
				delete(c.suspect, gid)
				decisions = append(decisions, FailoverDecision{Group: gid, Reason: "healthy"})
				continue
			}
		}
		started := time.Now()
		b := c.probe(ctx, s, g)
		if ctx.Err() != nil || !valid() {
			return "leadership_uncertain"
		}
		for addr, h := range b.health {
			health.Servers[addr] = h
		}
		selected := time.Now()
		d := b.decide(s, g, c.timing.DownSeconds)
		if len(b.servers) > 0 {
			master := b.servers[0]
			h := b.health[master]
			if h.Probe && !h.Missing && !h.CommandError && (h.Timeout || h.Error != "") {
				if c.suspect[gid] != master {
					c.metrics.detection.Observe(selected.Sub(started))
					c.suspect[gid] = master
				}
				index := 0
				if d.Candidate == "" {
					index = 1
				}
				c.metrics.election[index].Observe(time.Since(selected))
			} else {
				delete(c.suspect, gid)
			}
		}
		if c.mode == models.FailoverAuto && t.Phase == models.RecoveryOnly && d.Candidate != "" && proposal == nil && valid() && ctx.Err() == nil {
			var reason string
			proposal, reason = c.preflight(ctx, t, s, snap, g, b, d)
			if reason != "" {
				d.Reason = reason
			}
		}
		decisions = append(decisions, d)
	}
	if !valid() || ctx.Err() != nil {
		return "leadership_uncertain"
	}
	c.sampleHealth(health, time.Now())
	c.metrics.observed.Add(int64(len(decisions)))
	for _, d := range decisions {
		if d.Reason != "healthy" && d.Reason != "candidate" && d.Reason != "empty_group" {
			c.metrics.blocked.Add(1)
		}
	}
	if proposal != nil {
		if _, err := advance(proposal); err != nil {
			return "promotion_conflict"
		}
		c.publish(t, proposal.Failover, decisions, "promotion_pending")
		return "promotion_pending"
	}
	c.publish(t, nil, decisions, "")
	return ""
}

// 在所有入口使用同一短截止。逐台确认进程启动标识，禁止跳过失联地址。
func (c *FailoverController) routes(ctx stdcontext.Context, t models.Term, s *Topom, snap *topoSnapshot, f *models.Failover, action string, valid func() bool) bool {
	if len(f.Entries) == 0 || len(f.Entries) != len(snap.proxy) {
		return false
	}
	ctx, stop := stdcontext.WithTimeout(ctx, c.timing.Drain)
	defer stop()
	key := s.verifier.Root.Derive("proxy-control")
	var wg sync.WaitGroup
	var failed atomic.Bool
	for _, entry := range f.Entries {
		p := snap.proxy[entry.Token]
		if p == nil || !f.HasEntry(p) {
			return false
		}
	}
	live := 0
	for _, entry := range f.Entries {
		if entry.Stopped != "" {
			continue
		}
		live++
		p := snap.proxy[entry.Token]
		wg.Go(func() {
			api := s.newProxyClient(p)
			a := models.Admission{Term: t, Token: p.Token, StartTime: p.StartTime}
			if !valid() || api.Admit(ctx, a, nil, key) != nil || !valid() || api.ApplyRoutePermit(ctx, a, f.Permit(action), key) != nil {
				failed.Store(true)
			}
		})
	}
	wg.Wait()
	return live > 0 && !failed.Load() && ctx.Err() == nil && valid()
}
func (c *FailoverController) eligible(ctx stdcontext.Context, s *Topom, g *models.Group, f *models.Failover) bool {
	b := c.probe(ctx, s, g)
	d := b.decide(s, g, f.MaxDown)
	if ctx.Err() != nil || d.Candidate == "" || d.Candidate != f.Candidate.Address {
		return false
	}
	h := b.health[d.Candidate]
	if f.Phase == models.EntryFrozen && time.Duration(int64(f.MaxDown)-h.MasterLinkDownSinceSeconds)*time.Second <= c.timing.Drain+2*c.timing.Probe {
		return false
	}
	return h.RunID == f.Candidate.BootID && h.ReplID == f.History && h.Offset >= f.Offset && b.stats[d.Candidate].Stats["kibikv_control_protocol"] == "1"
}
func (c *FailoverController) confirmed(ctx stdcontext.Context, s *Topom, f *models.Failover) bool {
	sample := s.newRedisStats(ctx, f.Candidate.Address, c.timing.Probe, s.probeRedisStats)
	h := newServerHealth(sample)
	if ctx.Err() != nil || h.Timeout || h.Error != "" || h.Loading || h.Role != "master" || h.RunID != f.Candidate.BootID || sample.Stats["kibikv_control_protocol"] != "1" || sample.Stats["master_replid2"] != f.History {
		return false
	}
	n, err := strconv.ParseInt(sample.Stats["master_repl_offset"], 10, 64)
	return err == nil && n >= f.Offset
}

func (c *FailoverController) continuePromotion(ctx stdcontext.Context, t models.Term, s *Topom, snap *topoSnapshot, f *models.Failover, valid func() bool, advance AdvancePromotion) string {
	g := cloneGroup(snap.group[f.Group])
	g.Failover = f.Clone()
	if !valid() || ctx.Err() != nil {
		return "leadership_uncertain"
	}
	persist := func(phase string) bool {
		if !valid() || ctx.Err() != nil {
			return false
		}
		g.Failover.Phase = phase
		if g.Failover.Times == nil {
			return false
		}
		g.Failover.Times[phase] = time.Now().UnixMilli()
		rev, err := advance(g)
		if err != nil {
			return false
		}
		g.Failover.Revision = rev
		*f = *g.Failover.Clone()
		return true
	}
	held := func() bool {
		p, err := c.platform.Query(ctx, t, f)
		return err == nil && p.Held(f) && valid() && ctx.Err() == nil
	}
	switch f.Phase {
	case models.Preparing:
		if !c.routes(ctx, t, s, snap, f, models.RouteFreeze, valid) {
			return "drain_pending"
		}
		g.Promoting.State = models.ActionPrepared
		if !persist(models.EntryFrozen) {
			return "promotion_conflict"
		}
	case models.EntryFrozen:
		if f.Epoch != t.Epoch {
			return "fence_reclaim_required"
		}
		if !c.eligible(ctx, s, g, f) || !c.routes(ctx, t, s, snap, f, models.RouteFreeze, valid) || !valid() {
			return "pre_fence_unconfirmed"
		}
		proof, err := c.platform.ExecuteFence(ctx, t, f)
		if err != nil || !proof.Matches(f) || proof.State != failover.Fenced || proof.FenceGeneration <= 0 || proof.Revision <= 0 {
			return "fence_unavailable"
		}
		g.Failover.FenceGeneration, g.Failover.ProofRevision = proof.FenceGeneration, proof.Revision
		if !persist(models.OldPrimaryFenced) {
			return "fence_result_unknown"
		}
	case models.OldPrimaryFenced, models.PromotionPermitted:
		if f.Epoch != t.Epoch || !held() || !c.routes(ctx, t, s, snap, f, models.RouteFreeze, valid) || !c.eligible(ctx, s, g, f) || !held() {
			if t.Epoch == f.Epoch && valid() && ctx.Err() == nil {
				g.Failover.Hold = "fenced_but_not_promoted"
				if _, err := advance(g); err != nil {
					return "promotion_conflict"
				}
			}
			return "fenced_but_not_promoted"
		}
		if f.Phase == models.OldPrimaryFenced {
			if !persist(models.PromotionPermitted) {
				return "promotion_conflict"
			}
		} else {
			g.Promoting.HAUnsubmitted = false
			if !persist(models.PromotionPossiblySubmitted) {
				return "submission_unknown"
			}
			// 唯一一次外发。切换、网络失败或进程退出后只能通过角色与隔离证明核对。
			if !valid() {
				return "submission_unknown"
			}
			c.metrics.submitted.Add(1)
			if c.platform.Promote(ctx, t, f) != nil {
				return "submission_unknown"
			}
		}
	case models.PromotionPossiblySubmitted:
		proof, err := c.platform.Query(ctx, t, f)
		if err != nil || !proof.Held(f) || !proof.Submitted || !c.confirmed(ctx, s, f) {
			return "submission_unknown"
		}
		index := g.Promoting.Index
		if index <= 0 || index >= len(g.Servers) || g.Servers[index].Addr != f.Candidate.Address || g.Servers[0].Addr != f.Source.Address {
			return "promotion_conflict"
		}
		g.Servers = promotedMembers(g, 0, false)
		g.Master = g.Master.Promotion()
		g.Promoting.Index = 0
		g.Promoting.State = models.ActionFinished
		if !persist(models.RoleConfirmed) {
			return "promotion_conflict"
		}
	case models.RoleConfirmed, models.RouteConfirmed:
		if !held() {
			return c.freezeConflict(ctx, t, s, snap, f, valid, advance)
		}
		if !c.confirmed(ctx, s, f) {
			if f.Phase == models.RouteConfirmed {
				return c.freezeConflict(ctx, t, s, snap, f, valid, advance)
			}
			return "role_or_fence_unconfirmed"
		}
		if f.Phase == models.RoleConfirmed {
			started := time.Now()
			if !c.routes(ctx, t, s, snap, f, models.RouteStage, valid) {
				c.metrics.route[1].Observe(time.Since(started))
				return "route_unconfirmed"
			}
			c.metrics.route[0].Observe(time.Since(started))
			if !persist(models.RouteConfirmed) {
				return "promotion_conflict"
			}
		} else {
			released := c.routes(ctx, t, s, snap, f, models.RouteRelease, valid)
			if !held() {
				return c.freezeConflict(ctx, t, s, snap, f, valid, advance)
			}
			if !released {
				return "release_pending"
			}
			g.Promoting = models.Group{}.Promoting
			if !persist(models.Completed) {
				return "promotion_conflict"
			}
			c.metrics.completed.Add(1)
		}
	default:
		return "invalid_failover_phase"
	}
	return "promotion_pending"
}

func (c *FailoverController) checkFence(ctx stdcontext.Context, t models.Term, s *Topom, snap *topoSnapshot, f *models.Failover, valid func() bool, advance AdvancePromotion) string {
	p, err := c.platform.Query(ctx, t, f)
	g := cloneGroup(snap.group[f.Group])
	if err == nil && p.Matches(f) && p.Submitted && f.Phase == models.Completed && p.State == failover.Released && p.FenceGeneration == f.FenceGeneration && p.Epoch == f.Epoch {
		if t.Phase != models.RecoveryOnly {
			return "rejoin_pending"
		}
		g.Failover = nil
		if _, err := advance(g); err != nil {
			return "rejoin_conflict"
		}
		return "rejoin_verifying"
	}
	if err == nil && t.Epoch > f.Epoch && p.Matches(f) && p.Submitted {
		if t.Phase != models.RecoveryOnly {
			return "fence_reclaim_required"
		}
		proof, err := c.platform.Reclaim(ctx, t, f)
		if err == nil && proof.Matches(f) && proof.Epoch == t.Epoch && proof.FenceGeneration > f.FenceGeneration && proof.Revision > f.ProofRevision && valid() {
			g.Failover = f.Clone()
			g.Failover.Epoch, g.Failover.FenceGeneration, g.Failover.ProofRevision = t.Epoch, proof.FenceGeneration, proof.Revision
			if _, err := advance(g); err == nil {
				return "fence_reclaimed"
			}
		}
		return "fence_reclaim_required"
	}
	if err != nil || !p.Matches(f) || !p.Submitted || p.Epoch != t.Epoch || p.FenceGeneration != f.FenceGeneration || p.Revision < f.ProofRevision || (p.State != failover.Fenced && p.State != failover.Quarantine && p.State != failover.ReplicaVerified) {
		return c.freezeConflict(ctx, t, s, snap, f, valid, advance)
	}
	return ""
}

// 一部分入口可能已经解锁。先用更高版本撤销解锁许可，再冻结所有可达入口。
// 隔离证明稍后恢复也不能自动消除该冲突。
func (c *FailoverController) freezeConflict(ctx stdcontext.Context, t models.Term, s *Topom, snap *topoSnapshot, f *models.Failover, valid func() bool, advance AdvancePromotion) string {
	if !valid() || t.Phase != models.RecoveryOnly {
		return "old_writer_unknown"
	}
	if f.Hold == "" {
		g := cloneGroup(snap.group[f.Group])
		g.Failover = f.Clone()
		g.Failover.Hold = "old_writer_unknown"
		rev, err := advance(g)
		if err != nil {
			return "old_writer_unknown_freeze_pending"
		}
		f.Hold, f.Revision = g.Failover.Hold, rev
	}
	if !c.routes(ctx, t, s, snap, f, models.RouteFreeze, valid) {
		return "old_writer_unknown_freeze_pending"
	}
	return "old_writer_unknown"
}
