package etcd

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"

	"github.com/realli07kkk/kibikv/pkg/failover"
	"github.com/realli07kkk/kibikv/pkg/models"
	v3 "go.etcd.io/etcd/client/v3"
)

// 操作与 Group.Promoting 同版。读不到任何一侧都不能按普通稳定拓扑接管。
func (s *Snapshot) Failover() (*models.Failover, error) {
	k := models.FailoverPath(s.term.Name)
	if s.versions[k] == 0 {
		return nil, nil
	}
	var f models.Failover
	if json.Unmarshal(s.data[k], &f) != nil || f.ClusterIdentity != s.term.ClusterIdentity || !validUUID(f.OperationID) || f.Group < 1 || f.Group > models.MaxGroupId {
		return nil, ErrUnsafe
	}
	gkey := models.GroupPath(f.Name, f.Group)
	var g models.Group
	if s.versions[k] != s.versions[gkey] || json.Unmarshal(s.data[gkey], &g) != nil || !reflect.DeepEqual(g.Failover, &f) || !matchesPromotion(&g, &f) {
		return nil, ErrUnsafe
	}
	f.Revision = s.versions[k]
	return &f, nil
}

// 入口与独立执行者都从当前锁和原动作读许可，不接受 Core 自报的目标或新版本。
func (c *Client) ReadFailover(ctx context.Context, t models.Term, q models.RoutePermit) (*models.Failover, error) {
	if q.Revision <= 0 || !validUUID(q.Operation) {
		return nil, ErrUnsafe
	}
	if err := c.CheckTerm(ctx, t); err != nil {
		return nil, err
	}
	e := &Election{c: c, m: &management{clusterRecord: clusterRecord{ClusterIdentity: t.ClusterIdentity}, revision: t.PlanRevision}, plan: models.ControlPlan{ClusterIdentity: t.ClusterIdentity}}
	key := models.FailoverPath(t.Name)
	cond := append(e.fence(t), sameRevision(key, q.Revision))
	r, err := c.client.Txn(ctx).If(cond...).Then(v3.OpGet(key), v3.OpGet(controlKey(t.Name))).Commit()
	if err != nil {
		return nil, err
	}
	if !r.Succeeded || r.Header.ClusterId != t.EtcdID {
		return nil, ErrNotLeader
	}
	var f models.Failover
	var p models.ControlPlan
	if json.Unmarshal(r.Responses[0].GetResponseRange().Kvs[0].Value, &f) != nil || f.ClusterIdentity != t.ClusterIdentity || f.OperationID != q.Operation ||
		!trustedPlan(r.Responses[1].GetResponseRange().Kvs[0].Value, &p) || p.ClusterIdentity != t.ClusterIdentity || p.DrainID != "" || p.EtcdID != t.EtcdID || p.Failover.Mode != models.FailoverAuto {
		return nil, ErrUnsafe
	}
	if f.Group < 1 || f.Group > models.MaxGroupId {
		return nil, ErrUnsafe
	}
	group := models.GroupPath(t.Name, f.Group)
	checked, err := c.client.Txn(ctx).If(append(cond, sameRevision(group, q.Revision))...).Then(v3.OpGet(group)).Commit()
	if err != nil {
		return nil, err
	}
	var g models.Group
	if !checked.Succeeded || checked.Header.ClusterId != t.EtcdID || json.Unmarshal(checked.Responses[0].GetResponseRange().Kvs[0].Value, &g) != nil || !reflect.DeepEqual(g.Failover, &f) || !matchesPromotion(&g, &f) {
		return nil, ErrUnsafe
	}
	f.Revision = q.Revision
	return &f, nil
}

func validTransition(old *models.Failover, f *models.Failover, t models.Term) bool {
	if f == nil || f.Epoch <= 0 || f.Group < 1 || f.Group > models.MaxGroupId || f.History == "" || f.Offset < 0 || f.MaxDown <= 0 || f.ClusterIdentity != t.ClusterIdentity || !validUUID(f.OperationID) || f.Epoch > t.Epoch || len(f.Entries) == 0 || len(f.Slots) == 0 {
		return false
	}
	if old == nil {
		return f.Hold == "" && f.Phase == models.Preparing && f.Epoch == t.Epoch && f.FenceGeneration == 0 && f.ProofRevision == 0
	}
	if f.OperationID != old.OperationID || old.Group != f.Group || old.History != f.History || old.Offset != f.Offset || old.Master != f.Master || old.MaxDown != f.MaxDown ||
		!sameResource(old.Source, f.Source) || !sameResource(old.Candidate, f.Candidate) || !slices.Equal(old.Entries, f.Entries) || !slices.Equal(old.Slots, f.Slots) {
		return false
	}
	for phase, at := range old.Times {
		if f.Times[phase] != at {
			return false
		}
	}
	if old.Hold != "" {
		return false
	}
	if f.Hold != "" {
		if f.Epoch != old.Epoch || f.Phase != old.Phase || old.FenceGeneration != f.FenceGeneration || old.ProofRevision != f.ProofRevision {
			return false
		}
		switch f.Hold {
		case "fenced_but_not_promoted":
			return old.Phase == models.OldPrimaryFenced || old.Phase == models.PromotionPermitted
		case "old_writer_unknown":
			return old.Phase == models.RoleConfirmed || old.Phase == models.RouteConfirmed || old.Phase == models.Completed
		}
		return false
	}
	if f.Epoch != old.Epoch {
		return f.Epoch == t.Epoch && old.Epoch < t.Epoch && old.Phase == f.Phase &&
			(f.Phase == models.PromotionPossiblySubmitted || f.Phase == models.RoleConfirmed || f.Phase == models.RouteConfirmed || f.Phase == models.Completed) &&
			f.FenceGeneration > old.FenceGeneration && f.ProofRevision > old.ProofRevision
	}
	if f.Epoch != t.Epoch {
		return false
	}
	next := map[string]string{
		models.Preparing:                  models.EntryFrozen,
		models.EntryFrozen:                models.OldPrimaryFenced,
		models.OldPrimaryFenced:           models.PromotionPermitted,
		models.PromotionPermitted:         models.PromotionPossiblySubmitted,
		models.PromotionPossiblySubmitted: models.RoleConfirmed,
		models.RoleConfirmed:              models.RouteConfirmed,
		models.RouteConfirmed:             models.Completed,
	}
	if f.Phase == "" || next[old.Phase] != f.Phase {
		return false
	}
	if f.Phase == models.OldPrimaryFenced {
		return f.FenceGeneration > 0 && f.ProofRevision > 0
	}
	return f.ProofRevision == old.ProofRevision && f.FenceGeneration == old.FenceGeneration
}

// 仅授权受限状态的控制器推进原动作。目录、恢复、组、准入、业务版本和租约一起比较。
// 结果未知时上层重新读账本，不在这里重试外部动作。
func (e *Election) AdvanceFailover(ctx context.Context, t models.Term, s *Snapshot, g *models.Group, valid func() bool) (int64, error) {
	if t.Phase != models.RecoveryOnly || e.plan.Failover.Mode != models.FailoverAuto || t.ClusterIdentity != e.plan.ClusterIdentity || s == nil || t != s.term || g == nil || g.Failover == nil || g.Failover.Group != g.Id {
		return 0, ErrUnsafe
	}
	if valid == nil {
		return 0, ErrUnsafe
	}
	old, err := s.Failover()
	if err != nil || !validTransition(old, g.Failover, t) {
		return 0, ErrConflict
	}
	f := g.Failover
	group := models.GroupPath(t.Name, g.Id)
	var previous models.Group
	if json.Unmarshal(s.data[group], &previous) != nil || previous.Id != g.Id || previous.Promoting.Planned != nil || previous.Election != nil || previous.PitrJobID != "" || previous.OutOfSync || len(previous.Servers) < 2 || len(previous.Servers) != len(g.Servers) ||
		!s.Bound(f.Source, group) || !s.Bound(f.Candidate, group) || f.Source.ID == f.Candidate.ID || f.Source.Kind != "server" || f.Candidate.Kind != "server" {
		return 0, ErrConflict
	}
	if !matchesPromotion(g, f) || previous.Servers[0] == nil || !s.matchesScope(f) {
		return 0, ErrConflict
	}
	if old == nil && (previous.Promoting.State != "" || previous.Failover != nil || previous.Servers[0].Addr != f.Source.Address) {
		return 0, ErrConflict
	}
	members := map[string]bool{}
	for _, v := range previous.Servers {
		if v == nil || members[v.Addr] {
			return 0, ErrConflict
		}
		members[v.Addr] = true
	}
	for _, v := range g.Servers {
		if v == nil || !members[v.Addr] {
			return 0, ErrConflict
		}
		delete(members, v.Addr)
	}
	key := models.FailoverPath(t.Name)
	cond := append(e.fence(t), absent(movePath(t.Name)), sameRevision(group, s.versions[group]), sameRevision(key, s.versions[key]))
	cond = append(cond, v3.Compare(v3.ModRevision(models.ProductDir(t.Name)+"/"), "<", s.revision+1).WithPrefix())
	if e.plan.Work.Enabled {
		w, err := s.Work()
		if err != nil || w.ActiveArchive() {
			return 0, ErrUnsafe
		}
		k := workKey(t.ClusterIdentity)
		cond = append(cond, sameRevision(k, s.versions[k]))
	}
	entries, live := 0, 0
	for k, b := range s.data {
		if strings.HasPrefix(k, models.ProxyDir(t.Name)+"/") {
			var p models.Proxy
			if json.Unmarshal(b, &p) != nil || !f.HasEntry(&p) || p.ReinitRequired {
				return 0, ErrConflict
			}
			cond = append(cond, sameRevision(k, s.versions[k]))
			entries++
			if p.Stopped == nil {
				live++
			}
		}
	}
	if live == 0 || entries != len(f.Entries) || entries > 96 {
		return 0, ErrUnsafe
	}
	data, err := json.Marshal(f)
	if err != nil {
		return 0, err
	}
	if !valid() {
		return 0, ErrNotLeader
	}
	r, err := e.c.client.Txn(ctx).If(cond...).Then(v3.OpPut(key, string(data)), v3.OpPut(group, string(g.Encode()))).Commit()
	if err != nil {
		return 0, models.ErrResultUnknown
	}
	if !r.Succeeded {
		return 0, ErrConflict
	}
	return r.Header.Revision, nil
}

func matchesPromotion(g *models.Group, f *models.Failover) bool {
	if g.Id != f.Group || len(g.Servers) < 2 || g.Servers[0] == nil || f.Times[f.Phase] <= 0 || f.Epoch <= 0 || f.MaxDown <= 0 || f.History == "" || f.Offset < 0 || f.Source.ID == f.Candidate.ID || len(f.Entries) == 0 || len(f.Slots) == 0 {
		return false
	}
	p := g.Promoting
	switch f.Phase {
	case models.Preparing, models.EntryFrozen, models.OldPrimaryFenced, models.PromotionPermitted, models.PromotionPossiblySubmitted:
		if g.Master != f.Master || g.Servers[0].Addr != f.Source.Address || p.Index <= 0 || p.Index >= len(g.Servers) || g.Servers[p.Index] == nil || g.Servers[p.Index].Addr != f.Candidate.Address || p.RunID != f.Candidate.BootID || p.ReplID != f.History || p.MaxDown != f.MaxDown {
			return false
		}
		return p.HAUnsubmitted == (f.Phase != models.PromotionPossiblySubmitted) && (f.Phase == models.Preparing && p.State == models.ActionPreparing || f.Phase != models.Preparing && p.State == models.ActionPrepared)
	case models.RoleConfirmed, models.RouteConfirmed, models.Completed:
		return g.Master == f.Master.Promotion() && g.Servers[0].Addr == f.Candidate.Address && p.Index == 0 && (f.Phase == models.Completed && p.State == "" || f.Phase != models.Completed && p.State == models.ActionFinished)
	default:
		return false
	}
}

// 只在平台独立确认原主库重新加入前的限制检查已完成后归档。旧资源仍按登记的进程启动标识校验，
// 未更新 boot 的实例不能恢复业务或被自动认领。
func (e *Election) RetireFailover(ctx context.Context, t models.Term, s *Snapshot, platform failover.Platform, valid func() bool) (int64, error) {
	if platform == nil || s == nil || t != s.term || t.Phase != models.RecoveryOnly || e.plan.Failover.Mode != models.FailoverAuto || t.ClusterIdentity != e.plan.ClusterIdentity {
		return 0, ErrUnsafe
	}
	f, err := s.Failover()
	if err != nil || f == nil || f.Hold != "" || f.Phase != models.Completed {
		return 0, ErrUnsafe
	}
	p, err := platform.Query(ctx, t, f)
	if err != nil || !p.Matches(f) || !p.Submitted || p.State != failover.Released || p.FenceGeneration != f.FenceGeneration || p.Epoch != f.Epoch || p.Revision <= f.ProofRevision {
		return 0, ErrUnsafe
	}
	key := models.FailoverPath(t.Name)
	group := models.GroupPath(t.Name, f.Group)
	archive := models.ProductDir(t.Name) + "/core-ha/history/" + f.OperationID
	var g models.Group
	if json.Unmarshal(s.data[group], &g) != nil {
		return 0, ErrUnsafe
	}
	g.Failover = nil
	data, err := json.Marshal(struct {
		Record          *models.Failover
		ReleaseRevision int64
	}{f, p.Revision})
	if err != nil {
		return 0, err
	}
	cond := append(e.fence(t), sameRevision(group, f.Revision), sameRevision(key, f.Revision), absent(archive))
	if !valid() {
		return 0, ErrNotLeader
	}
	r, err := e.c.client.Txn(ctx).If(cond...).Then(v3.OpPut(archive, string(data)), v3.OpDelete(key), v3.OpPut(group, string(g.Encode()))).Commit()
	if err != nil {
		return 0, models.ErrResultUnknown
	}
	if !r.Succeeded {
		return 0, ErrConflict
	}
	return r.Header.Revision, nil
}

// 核对全部 slot 归属，避免把空列表、部分组或已经改址的迁移当作完整冻结范围。
func (s *Snapshot) matchesScope(f *models.Failover) bool {
	n := 0
	for i := 0; i < models.MaxSlotNum; i++ {
		var m models.SlotMapping
		if json.Unmarshal(s.data[models.SlotPath(f.Name, i)], &m) != nil || m.Id != i || m.Action.State != "" || m.Action.TargetId != 0 || m.Action.Blocked != "" {
			return false
		}
		if m.GroupId == f.Group {
			if n >= len(f.Slots) || f.Slots[n] != i {
				return false
			}
			n++
		}
	}
	return n > 0 && n == len(f.Slots)
}
