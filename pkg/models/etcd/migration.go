package etcd

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"

	"github.com/realli07kkk/kibikv/pkg/failover"
	"github.com/realli07kkk/kibikv/pkg/models"
	v3 "go.etcd.io/etcd/client/v3"
)

func movePath(name string) string { return models.ProductDir(name) + "/core-ha/slot-move" }

// MoveLease 的生效条件是 Core 原锁、同一份参与者信息和迁移记录同时存在。
// 授权随锁失效，未决记录和 slot 锁不能随租约删除。
type MoveLease struct {
	election   *Election
	term       models.Term
	permit     failover.MigrationPermit
	conditions []v3.Cmp
}

func (l *MoveLease) CheckTerm(ctx context.Context, t models.Term) error {
	if t != l.term {
		return ErrNotLeader
	}
	return l.election.c.CheckTerm(ctx, t)
}

func (l *MoveLease) CheckMove(ctx context.Context, t models.Term, p failover.MigrationPermit) error {
	if t != l.term || !reflect.DeepEqual(p, l.permit) {
		return ErrUnsafe
	}
	res, err := l.election.c.client.Txn(ctx).If(l.conditions...).Then(v3.OpGet(movePath(t.Name))).Commit()
	if err != nil {
		return err
	}
	if !res.Succeeded || res.Header.ClusterId != t.EtcdID {
		return ErrConflict
	}
	return nil
}

// ReserveMove 当前只用于隔离验证。单入口、无其他控制者、完整稳定状态是前提。
// 不允许仅凭可连通的地址加入一个不属于当前组的进程。
func (e *Election) ReserveMove(ctx context.Context, t models.Term, s *Snapshot, p failover.MigrationPermit, source, target models.Resource) (*MoveLease, error) {
	if s == nil || s.term != t || t.Phase != models.Ready || t.ClusterIdentity != e.plan.ClusterIdentity || t.ClusterIdentity != p.ClusterIdentity ||
		p.Epoch != t.Epoch || p.Version <= 0 || !validUUID(p.MigrationID) || p.Slot < 0 || p.Slot >= models.MaxSlotNum || p.SourceGroup == p.TargetGroup || p.SourceGroup < 1 || p.TargetGroup < 1 ||
		p.SourceBoot == p.TargetBoot || source.BootID != p.SourceBoot || target.BootID != p.TargetBoot || source.Kind != "server" || target.Kind != "server" ||
		len(p.Entries) != 1 || p.Databases < 1 || len(p.RouteDigest) != 64 || !p.SourceMaster.Valid() || !p.TargetMaster.Valid() ||
		p.Method != models.ForwardSync && p.Method != models.ForwardSemiAsync || e.plan.Failover.EffectiveMode() == models.FailoverAuto || e.plan.Work.Enabled {
		return nil, ErrUnsafe
	}
	marker := movePath(t.Name)
	slotKey := models.SlotPath(t.Name, p.Slot)
	store := models.NewStore(s, t.Name)
	slot, err := store.LoadSlotMapping(p.Slot, true)
	if err != nil || slot == nil || *slot != (models.SlotMapping{Id: p.Slot, GroupId: p.SourceGroup}) {
		return nil, ErrUnsafe
	}
	sentinel, err := store.LoadSentinel(false)
	if err != nil || sentinel != nil && len(sentinel.Servers) != 0 {
		return nil, ErrUnsafe
	}
	conditions := append(e.noTransfer(t), absent(relocationKey(t.Name)), sameRevision(models.SentinelPath(t.Name), s.versions[models.SentinelPath(t.Name)]))
	for _, side := range []struct {
		group    int
		resource models.Resource
		master   models.MasterEvidence
	}{{p.SourceGroup, source, p.SourceMaster}, {p.TargetGroup, target, p.TargetMaster}} {
		key := models.GroupPath(t.Name, side.group)
		g, err := store.LoadGroup(side.group, true)
		if err != nil || g == nil || !s.Bound(side.resource, key) || g.Id != side.group || len(g.Servers) == 0 || g.Servers[0] == nil || g.Servers[0].Addr != side.resource.Address ||
			g.Promoting.State != "" || g.Promoting.Planned != nil || g.Failover != nil || g.Election != nil || g.MasterPending || g.Master != side.master || g.PitrJobID != "" || g.OutOfSync {
			return nil, ErrUnsafe
		}
		conditions = append(conditions, sameRevision(key, s.versions[key]))
	}
	count := 0
	for key, data := range s.data {
		if strings.HasPrefix(key, models.ProxyDir(t.Name)+"/") {
			var entry models.Proxy
			if json.Unmarshal(data, &entry) != nil || entry.AdmissionDigest != p.RouteDigest || entry.AdmissionEpoch != t.Epoch || entry.ReinitRequired || entry.Stopped != nil ||
				entry.StartTime != p.Entries[0] || !s.Bindings[entry.AdminAddr].Resource.MatchesProxy(&entry, t.Name) || s.Bindings[entry.AdminAddr].Target != key {
				return nil, ErrUnsafe
			}
			conditions = append(conditions, sameRevision(key, s.versions[key]))
			count++
		}
		if strings.HasPrefix(key, models.SlotDir(t.Name)+"/") {
			var other models.SlotMapping
			if json.Unmarshal(data, &other) != nil || other.Action.State != "" || other.Action.TargetId != 0 || other.Action.Blocked != "" {
				return nil, ErrUnsafe
			}
		}
	}
	if count != 1 {
		return nil, ErrUnsafe
	}
	slot.Action.State, slot.Action.TargetId, slot.Action.Blocked = models.ActionMigrating, p.TargetGroup, "migration_review_required"
	raw, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	cond := append(conditions, absent(marker), sameRevision(slotKey, s.versions[slotKey]), v3.Compare(v3.ModRevision(models.ProductDir(t.Name)+"/"), "<", s.revision+1).WithPrefix())
	res, err := e.c.client.Txn(ctx).If(cond...).Then(v3.OpPut(marker, string(raw)), v3.OpPut(slotKey, string(slot.Encode()))).Commit()
	if err != nil {
		return nil, models.ErrResultUnknown
	}
	if !res.Succeeded || res.Header.ClusterId != t.EtcdID {
		return nil, ErrConflict
	}
	p.Entries = []string{p.Entries[0]}
	rev := res.Header.Revision
	conditions = append(conditions, sameRevision(marker, rev), sameRevision(slotKey, rev),
		v3.Compare(v3.ModRevision(models.ProxyDir(t.Name)+"/"), "<", rev+1).WithPrefix())
	return &MoveLease{election: e, term: t, permit: p, conditions: conditions}, nil
}

// PublishMove 只接受执行者在全部确认后的持久记录。公开新路由前先原子更新归属。
// 若此后回执丢失，执行者保留入口锁，不重新搬运或重发写请求。
func (l *MoveLease) PublishMove(ctx context.Context, t models.Term, r failover.MigrationRecord) error {
	if l.term != t || r.Phase != failover.MoveCommitting || !reflect.DeepEqual(r.Permit, l.permit) || r.Change != nil || r.Pending != nil || r.SourceFence != nil ||
		!reflect.DeepEqual(r.Confirmed, []string{r.Permit.SourceBoot, r.Permit.TargetBoot, r.Permit.Entries[0]}) {
		return ErrUnsafe
	}
	p := l.permit
	slot := models.SlotMapping{Id: p.Slot, GroupId: p.TargetGroup}
	res, err := l.election.c.client.Txn(ctx).If(l.conditions...).Then(v3.OpPut(models.SlotPath(t.Name, p.Slot), string(slot.Encode())), v3.OpDelete(movePath(t.Name))).Commit()
	if err != nil {
		return models.ErrResultUnknown
	}
	if !res.Succeeded || res.Header.ClusterId != t.EtcdID {
		return ErrConflict
	}
	return nil
}
