package etcd

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/ops"
	v3 "go.etcd.io/etcd/client/v3"
)

// SlotTransfer 的单个执行者持有管理串行许可。阶段号取实际提交版本，
// 回执、slot 锁和参与者索引同事务写入，管理租约消失不清理未决记录。
type SlotTransfer struct {
	slotRevision int64
	e            *Election
	plan         models.SlotMove
	receipt      models.OperationReceipt
	guards       []v3.Cmp
	entries      []*models.Proxy
	valid        func() bool
}

func (l *SlotTransfer) Permit() models.SlotMovePermit {
	return models.SlotMovePermit{ID: l.plan.ID, Phase: l.plan.Phase, Revision: l.receipt.Revision}
}

func (l *SlotTransfer) Receipt() models.OperationReceipt { return l.receipt }

func (e *Election) StartSlotTransfer(ctx context.Context, s *Snapshot, m models.SlotMove, op models.OperationReceipt, valid func() bool) (*SlotTransfer, error) {
	t := m.Term
	if !e.plan.OnlineSlotMoves || !e.plan.MetadataWrites || s == nil || s.term != t || t.ClusterIdentity != e.plan.ClusterIdentity || t.Phase != models.Ready ||
		op.ClusterIdentity != t.ClusterIdentity || m.ID != op.ID || op.Action != "slot-move" || op.Actor == "" || op.Role == "" || len(op.Digest) != 64 || valid == nil ||
		m.Slot < 0 || m.Slot >= models.MaxSlotNum || m.From <= 0 || m.To <= 0 || m.From == m.To || m.Databases < 1 || m.Method != models.ForwardSync && m.Method != models.ForwardSemiAsync ||
		len(m.Entries) == 0 || len(m.Entries) > 96 || m.Source.BootID == m.Target.BootID || m.Source.ID == m.Target.ID || m.Phase != "" || m.Keys != 0 || m.Digest != "" || m.ConfirmedPhase != "" || len(m.Confirmed) != 0 {
		return nil, ErrUnsafe
	}
	if err := validOperationID(m.ID, time.Now()); err != nil {
		return nil, err
	}
	store := models.NewStore(s, t.Name)
	current, err := store.LoadSlotMapping(m.Slot, true)
	if err != nil || current == nil || *current != (models.SlotMapping{Id: m.Slot, GroupId: m.From}) {
		return nil, ErrUnsafe
	}
	sentinel, err := store.LoadSentinel(false)
	if err != nil || sentinel != nil && len(sentinel.Servers) != 0 {
		return nil, ErrUnsafe
	}
	// 先验证两个分组和每个入口的真实资源绑定，再把输入版本带入所有后续事务。
	guards := []v3.Cmp{absent(models.FailoverPath(t.Name)), absent(transferPath(t.Name)), absent(relocationKey(t.Name)), absent(maintenanceKey(t.Name, "")).WithPrefix()}
	for _, side := range []struct {
		group  int
		server models.Resource
		master models.MasterEvidence
	}{{m.From, m.Source, m.SourceMaster}, {m.To, m.Target, m.TargetMaster}} {
		key := models.GroupPath(t.Name, side.group)
		g, err := store.LoadGroup(side.group, true)
		if err != nil || g == nil || g.Id != side.group || g.Master != side.master || !g.Master.Valid() || g.MasterPending || g.OutOfSync || g.Failover != nil || g.Promoting.State != "" || g.Promoting.Planned != nil || g.Election != nil || g.PitrJobID != "" ||
			len(g.Servers) == 0 || g.Servers[0] == nil || g.Servers[0].Addr != side.server.Address || side.server.Kind != "server" || side.server.BootID == "" || !s.Bound(side.server, key) {
			return nil, ErrUnsafe
		}
		guards = append(guards, sameRevision(key, s.versions[key]))
	}
	proxies, err := store.ListProxy()
	if err != nil || len(proxies) != len(m.Entries) {
		return nil, ErrUnsafe
	}
	l := &SlotTransfer{e: e, valid: valid}
	for _, entry := range m.Entries {
		p := proxies[entry.Token]
		key := models.ProxyPath(t.Name, entry.Token)
		if p == nil || p.Token != entry.Token || p.StartTime != entry.Boot || p.AdminAddr != entry.Address || p.AdmissionDigest != entry.Before || len(entry.Before) != 64 || len(entry.After) != 64 ||
			p.SlotMoveProtocol != models.SlotMoveProtocol || p.ReinitRequired || p.Stopped != nil || p.AdmissionEpoch != t.Epoch || p.ControlProtocol != models.LeaseProtocol ||
			s.Bindings[p.AdminAddr].Target != key || !s.Bindings[p.AdminAddr].Resource.MatchesProxy(p, t.Name) ||
			entry.Route.Id != m.Slot || entry.Route.BackendAddr != m.Target.Address || entry.Route.BackendAddrGroupId != m.To || entry.Route.BackendMaster != m.TargetMaster ||
			entry.Route.MigrateFrom != "" || entry.Route.MigrateFromGroupId != 0 || entry.Route.Locked || entry.Route.ForwardMethod != m.Method {
			return nil, ErrUnsafe
		}
		delete(proxies, entry.Token)
		l.entries = append(l.entries, p)
		guards = append(guards, sameRevision(key, s.versions[key]))
	}
	var work *ops.Shared
	if e.plan.Work.Enabled {
		work, err = s.Work()
		if err != nil || work.Busy() {
			return nil, ErrUnsafe
		}
		key := workKey(t.ClusterIdentity)
		guards = append(guards, sameRevision(key, s.versions[key]))
	}
	l.guards = guards
	cond := append(e.fence(t), guards...)
	cond = append(cond, absent(movePath(t.Name)), sameRevision(models.SlotPath(t.Name, m.Slot), s.versions[models.SlotPath(t.Name, m.Slot)]),
		v3.Compare(v3.ModRevision(models.ProductDir(t.Name)+"/"), "<", s.revision+1).WithPrefix())
	m.Phase = models.MoveCopy
	data, err := json.Marshal(m)
	if err != nil || len(data) > 512<<10 {
		return nil, ErrUnsafe
	}
	// 独占副本，不接受调用方后续修改切片或路由。
	if json.Unmarshal(data, &l.plan) != nil {
		return nil, ErrUnsafe
	}
	op.Object = fmt.Sprintf("%d/%d/%d", m.Slot, m.From, m.To)
	op.State = m.Phase
	current.Action.State, current.Action.TargetId, current.Action.Blocked = models.ActionMigrating, m.To, "migration_review_required"
	updates := []v3.Op{v3.OpPut(movePath(t.Name), string(data)), v3.OpPut(models.SlotPath(t.Name, m.Slot), string(current.Encode()))}
	l.receipt, err = e.commitReceipt(ctx, t, s, op, valid, work, false, cond, updates)
	if err != nil {
		return nil, err
	}
	l.slotRevision = l.receipt.Revision
	return l, nil
}

func (l *SlotTransfer) conditions() []v3.Cmp {
	t := l.plan.Term
	rev := l.receipt.Revision
	cond := append(l.e.fence(t), l.guards...)
	return append(cond, sameRevision(models.SlotPath(t.Name, l.plan.Slot), l.slotRevision), sameRevision(movePath(t.Name), rev), sameRevision(l.e.receiptRoot()+l.plan.ID, rev),
		v3.Compare(v3.ModRevision(models.ProductDir(t.Name)+"/"), "<", rev+1).WithPrefix())
}

func (l *SlotTransfer) Check(ctx context.Context) error {
	if !l.valid() {
		return ErrNotLeader
	}
	t := l.plan.Term
	res, err := l.e.c.client.Txn(ctx).If(l.conditions()...).Then(v3.OpGet(movePath(t.Name))).Commit()
	if err != nil {
		return err
	}
	if !res.Succeeded || res.Header.ClusterId != t.EtcdID || !l.valid() {
		return ErrConflict
	}
	return nil
}

// Advance 在发送 EXEC 和清理源数据前分别持久化可能执行的阶段。
// 只允许复制期间无副作用地退出。已开始排空的动作不能自动倒退。
func (l *SlotTransfer) Advance(ctx context.Context, next string, confirmed []string, digest string, keys int) error {
	m := l.plan
	t := m.Term
	want := map[string]string{models.MoveCopy: models.MoveFreeze, models.MoveFreeze: models.MoveRestore, models.MoveRestore: models.MoveStage, models.MoveStage: models.MoveClean, models.MoveClean: models.MovePublish, models.MovePublish: models.MoveDone}[m.Phase]
	if want == "" || next != want && next != models.MoveReview && !(next == models.MoveAbort && m.Phase == models.MoveCopy) {
		return ErrUnsafe
	}
	if next == want {
		if m.Phase != models.MoveRestore && m.Phase != models.MoveClean {
			if len(confirmed) != len(m.Entries) {
				return ErrUnsafe
			}
			for i, entry := range m.Entries {
				if confirmed[i] != entry.Token {
					return ErrUnsafe
				}
			}
		}
		switch m.Phase {
		case models.MoveFreeze:
			// 在第一条可能生效的 EXEC 之前，持久保存已排空的完整镜像摘要。
			if len(digest) != 64 || keys < 0 {
				return ErrUnsafe
			}
			m.Digest, m.Keys = digest, keys
		case models.MoveRestore, models.MoveClean:
			if len(digest) != 64 || digest != m.Digest || keys != m.Keys {
				return ErrConflict
			}
		}
	}
	if confirmed != nil {
		m.ConfirmedPhase = m.Phase
		m.Confirmed = slices.Clone(confirmed)
	}
	rec := l.receipt
	rec.State = next
	if next == models.MoveReview {
		rec.State = "review_" + m.Phase
	}
	m.Phase = rec.State
	marker, key := movePath(t.Name), models.SlotPath(t.Name, m.Slot)
	rec.Revision = 0
	raw, _ := json.Marshal(rec)
	updates := []v3.Op{v3.OpPut(l.e.receiptRoot()+m.ID, string(raw))}
	if next == models.MoveDone || next == models.MoveAbort {
		group := m.From
		if next == models.MoveDone {
			group = m.To
			for i, p := range l.entries {
				p.AdmissionDigest = m.Entries[i].After
				updates = append(updates, v3.OpPut(models.ProxyPath(t.Name, p.Token), string(p.Encode())))
			}
		}
		slot := models.SlotMapping{Id: m.Slot, GroupId: group}
		updates = append(updates, v3.OpPut(key, string(slot.Encode())), v3.OpDelete(marker))
	} else {
		data, err := json.Marshal(m)
		if err != nil {
			return ErrUnsafe
		}
		updates = append(updates, v3.OpPut(marker, string(data)))
		if next == models.MovePublish {
			slot := models.SlotMapping{Id: m.Slot, GroupId: m.From}
			slot.Action.State, slot.Action.TargetId, slot.Action.Blocked = models.ActionFinished, m.To, "migration_review_required"
			updates = append(updates, v3.OpPut(key, string(slot.Encode())))
		}
	}
	if !l.valid() {
		return ErrNotLeader
	}
	res, err := l.e.c.client.Txn(ctx).If(l.conditions()...).Then(updates...).Commit()
	if err != nil {
		return models.ErrResultUnknown
	}
	if !res.Succeeded || res.Header.ClusterId != t.EtcdID {
		return ErrConflict
	}
	rec.Revision = res.Header.Revision
	if next == models.MovePublish {
		l.slotRevision = rec.Revision
	}
	l.plan, l.receipt = m, rec
	return nil
}

func (c *Client) ReadSlotMove(ctx context.Context, t models.Term, q models.SlotMovePermit) (*models.SlotMove, error) {
	if q.Revision <= 0 || !validUUID(q.ID) || t.Phase != models.Ready {
		return nil, ErrUnsafe
	}
	if err := c.CheckTerm(ctx, t); err != nil {
		return nil, err
	}
	e := &Election{c: c, m: &management{clusterRecord: clusterRecord{ClusterIdentity: t.ClusterIdentity}, revision: t.PlanRevision}, plan: models.ControlPlan{ClusterIdentity: t.ClusterIdentity}}
	key := movePath(t.Name)
	res, err := c.client.Txn(ctx).If(append(e.fence(t), sameRevision(key, q.Revision),
		v3.Compare(v3.ModRevision(models.ProductDir(t.Name)+"/"), "<", q.Revision+1).WithPrefix())...).Then(v3.OpGet(key), v3.OpGet(controlKey(t.Name))).Commit()
	if err != nil {
		return nil, err
	}
	if !res.Succeeded || res.Header.ClusterId != t.EtcdID {
		return nil, ErrConflict
	}
	var m models.SlotMove
	var p models.ControlPlan
	if json.Unmarshal(res.Responses[0].GetResponseRange().Kvs[0].Value, &m) != nil || m.ID != q.ID || m.Term != t || m.Phase != q.Phase ||
		!trustedPlan(res.Responses[1].GetResponseRange().Kvs[0].Value, &p) || p.ClusterIdentity != t.ClusterIdentity || p.DrainID != "" || p.EtcdID != t.EtcdID || !p.OnlineSlotMoves || !p.MetadataWrites {
		return nil, ErrUnsafe
	}
	// 前缀的版本上界无法发现删除。按不可变参与集合二次读取，防止丢失归属记录后仍然放行。
	if err = e.verifySlotPermit(ctx, m, q.Revision); err != nil {
		return nil, err
	}
	return &m, nil
}

func (e *Election) verifySlotPermit(ctx context.Context, m models.SlotMove, revision int64) error {
	t := m.Term
	if m.Slot < 0 || m.Slot >= models.MaxSlotNum || len(m.Entries) == 0 || len(m.Entries) > 96 {
		return ErrUnsafe
	}
	key := models.SlotPath(t.Name, m.Slot)
	slot := models.SlotMapping{Id: m.Slot, GroupId: m.From}
	slot.Action.State, slot.Action.TargetId, slot.Action.Blocked = models.ActionMigrating, m.To, "migration_review_required"
	cond := append(e.fence(t), sameRevision(movePath(t.Name), revision), sameRevision(e.receiptRoot()+m.ID, revision),
		v3.Compare(v3.ModRevision(models.ProductDir(t.Name)+"/"), "<", revision+1).WithPrefix())
	if m.Phase == models.MovePublish {
		slot.Action.State = models.ActionFinished
		cond = append(cond, sameRevision(key, revision))
	}
	cond = append(cond, v3.Compare(v3.Value(key), "=", string(slot.Encode())))
	for _, gid := range []int{m.From, m.To} {
		cond = append(cond, v3.Compare(v3.CreateRevision(models.GroupPath(t.Name, gid)), ">", 0))
	}
	for _, p := range m.Entries {
		cond = append(cond, v3.Compare(v3.CreateRevision(models.ProxyPath(t.Name, p.Token)), ">", 0))
	}
	res, err := e.c.client.Txn(ctx).If(cond...).Then(v3.OpGet(key)).Commit()
	if err != nil {
		return err
	}
	if !res.Succeeded || res.Header.ClusterId != t.EtcdID {
		return ErrConflict
	}
	return nil
}

// 失去原执行权后，未决阶段只能由人核对。只读查询不修改回执，不转移授权。
// 若查询期间动作恰好推进，则返回先前一致读的阶段，不能误报为失权。
func (e *Election) slotReceipt(ctx context.Context, rec models.OperationReceipt) (models.OperationReceipt, error) {
	switch rec.State {
	case models.MoveCopy, models.MoveFreeze, models.MoveRestore, models.MoveStage, models.MoveClean, models.MovePublish:
	default:
		return rec, nil
	}
	key := e.receiptRoot() + rec.ID
	res, err := e.c.client.Txn(ctx).If(append(e.base(), sameRevision(key, rec.Revision))...).Then(v3.OpGet(movePath(rec.Name))).Commit()
	if err != nil {
		return models.OperationReceipt{}, err
	}
	if res.Header.ClusterId != e.c.clusterID {
		return models.OperationReceipt{}, ErrControlChanged
	}
	if !res.Succeeded {
		return rec, nil
	}
	kvs := res.Responses[0].GetResponseRange().Kvs
	var m models.SlotMove
	if len(kvs) == 1 && kvs[0].ModRevision == rec.Revision && json.Unmarshal(kvs[0].Value, &m) == nil && m.ID == rec.ID && m.Term.ClusterIdentity == rec.ClusterIdentity && m.Term.Epoch == rec.Epoch && rec.State == m.Phase {
		err = e.verifySlotPermit(ctx, m, rec.Revision)
		if err == nil {
			return rec, nil
		}
		if err != ErrConflict {
			return models.OperationReceipt{}, err
		}
		same, err := e.c.client.Txn(ctx).If(append(e.base(), sameRevision(key, rec.Revision))...).Then(v3.OpGet(key)).Commit()
		if err != nil {
			return models.OperationReceipt{}, err
		}
		if !same.Succeeded {
			return rec, nil
		}
	}
	rec.State = "review_" + rec.State
	return rec, nil
}
