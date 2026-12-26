package etcd

import (
	"context"
	"encoding/json"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	v3 "go.etcd.io/etcd/client/v3"
)

// Relocation 只预留一次选主机会。预留本身不授予读写权限，也不能续租旧锁。
type Relocation struct {
	models.ClusterIdentity
	SourceMod int64  `json:"source_mod"`
	Source    string `json:"source"`
	Epoch     int64  `json:"epoch"`
	Target    string `json:"target"`
	Boot      string `json:"boot"`
	Version   string `json:"version"`
	Lease     int64  `json:"lease,string"`
	Accepted  bool   `json:"accepted"`
}

func relocationKey(name string) string { return models.ProductDir(name) + "/core-ha/relocation" }
func (r Relocation) encode() string    { b, _ := json.Marshal(r); return string(b) }
func (r Relocation) valid(p models.ControlPlan) bool {
	return r.ClusterIdentity == p.ClusterIdentity && r.Source != r.Target && p.Nodes[r.Source] != "" && p.Nodes[r.Target] != "" && r.Epoch > 0 && r.SourceMod >= r.Epoch && validUUID(r.Boot) && len(r.Version) == 64 && r.Lease != 0
}

func (s *Snapshot) Relocation() (*Relocation, error) {
	b := s.data[relocationKey(s.term.Name)]
	if len(b) == 0 {
		return nil, nil
	}
	var r Relocation
	if json.Unmarshal(b, &r) != nil || r.ClusterIdentity != s.term.ClusterIdentity || r.Epoch != s.term.Epoch || r.SourceMod != s.term.Mod || r.Source != s.term.NodeID || r.Accepted {
		return nil, ErrConflict
	}
	return &r, nil
}

func (e *Election) noTransfer(t models.Term) []v3.Cmp {
	cond := append(e.fence(t), absent(transferPath(t.Name)), absent(models.FailoverPath(t.Name)))
	for id := range e.plan.Nodes {
		cond = append(cond, absent(maintenanceKey(t.Name, id)))
	}
	return cond
}

// reserveRelocation 在目标已占本地预算后调用。任何未知结果都撤销专用临时租约。
func (e *Election) reserveRelocation(ctx context.Context, t models.Term, target, boot, version string) (Relocation, error) {
	var empty Relocation
	if t.Phase != models.Ready || t.ClusterIdentity != e.plan.ClusterIdentity {
		return empty, ErrUnsafe
	}
	grant, err := e.c.client.Grant(ctx, max(5, 3*e.plan.Retry))
	if err != nil {
		return empty, err
	}
	r := Relocation{ClusterIdentity: t.ClusterIdentity, Source: t.NodeID, Epoch: t.Epoch, SourceMod: t.Mod, Target: target, Boot: boot, Version: version, Lease: int64(grant.ID)}
	if grant.ResponseHeader == nil || grant.ClusterId != e.plan.EtcdID || !r.valid(e.plan) {
		e.revoke(grant.ID)
		return empty, ErrUnsafe
	}
	key := relocationKey(t.Name)
	res, err := e.c.client.Txn(ctx).If(append(e.noTransfer(t), absent(key), absent(movePath(t.Name)))...).Then(v3.OpPut(key, r.encode(), v3.WithLease(grant.ID))).Commit()
	if err != nil || !res.Succeeded {
		e.revoke(grant.ID)
		if err != nil {
			return empty, models.ErrResultUnknown
		}
		return empty, ErrConflict
	}
	return r, nil
}

// 受让方持续占用预算，见到交回后再按原预留抢锁。与管理租约使用不同的租约 ID。
func (e *Election) acceptRelocation(ctx context.Context, r Relocation, source models.Term, started func()) (LeadershipView, error) {
	if !r.valid(e.plan) || source.Epoch != r.Epoch || source.Mod != r.SourceMod || source.NodeID != r.Source || source.ClusterIdentity != r.ClusterIdentity || r.Accepted {
		return LeadershipView{}, ErrUnsafe
	}
	defer e.revoke(v3.LeaseID(r.Lease))
	wait, cancel := context.WithTimeout(ctx, max(5*time.Second, 3*e.plan.Interval()))
	defer cancel()
	for wait.Err() == nil {
		v, err := e.Observe(wait)
		if err != nil {
			return LeadershipView{}, err
		}
		if v.Term.Epoch == 0 {
			r.Accepted = true
			if started != nil {
				started()
			}
			return e.campaign(wait, r.Target, r.Boot, &r)
		}
		if v.Term != source || v.Maintenance != "" {
			return LeadershipView{}, ErrConflict
		}
		e.WaitChange(wait, v.Revision)
	}
	return LeadershipView{}, wait.Err()
}

// PlacementGuard 由各集群自己的连接生成。最终事务只比较版本，不读取其他集群的业务数据。
type PlacementGuard struct {
	conditions   []v3.Cmp
	name         string
	etcdID       uint64
	Busy         bool
	WorkRevision int64
}

// PlacementCatalog 对目录做同一版本的完整读取。交回事务需防止在这次读取
// 之后新增登记。已有集群的撤销由逐项目录版本比较保护。
func (c *Client) PlacementCatalog(ctx context.Context) ([]CatalogEntry, int64, PlacementGuard, error) {
	entries, rev, err := c.Catalog(ctx)
	if err != nil {
		return nil, 0, PlacementGuard{}, err
	}
	guard := PlacementGuard{etcdID: c.clusterID, conditions: []v3.Cmp{
		v3.Compare(v3.ModRevision(directoryKey("")), "<", rev+1).WithPrefix(),
	}}
	return entries, rev, guard, nil
}

// PlacementGuard 将重排用到的目录、锁、维护和任务观察绑定到最后一次交回。
// 有些部署只允许各自集群前缀的读取。无法跨集群比较时必须保留原锁。
func (e *Election) PlacementGuard(ctx context.Context, v LeadershipView) (PlacementGuard, error) {
	var guard PlacementGuard
	if v.Maintenance != "" || v.Revision < e.m.revision {
		return guard, ErrUnsafe
	}
	name := e.plan.Name
	cond := append(e.base(), sameRevision(models.LockPath(name), v.Term.Mod),
		absent(maintenanceKey(name, "")).WithPrefix(), absent(movePath(name)), absent(transferPath(name)), absent(models.FailoverPath(name)))
	guard.name = name
	guard.etcdID = e.plan.EtcdID
	if v.Term.Epoch != 0 {
		if v.Term.ClusterIdentity != e.plan.ClusterIdentity || v.Term.Phase != models.Ready || v.Term.Mod < v.Term.Epoch {
			return guard, ErrUnsafe
		}
		if e.plan.Work.Enabled {
			key := workKey(e.plan.ClusterIdentity)
			res, err := e.c.client.Get(ctx, key, v3.WithRev(v.Revision))
			if err != nil {
				return guard, err
			}
			if len(res.Kvs) != 1 || res.Header.ClusterId != e.plan.EtcdID {
				return guard, ErrUnsafe
			}
			work, err := decodeWork(e.plan.ClusterIdentity, res.Kvs[0].Value)
			if err != nil {
				return guard, err
			}
			guard.Busy = work.Busy()
			guard.WorkRevision = res.Kvs[0].ModRevision
			cond = append(cond, sameRevision(key, guard.WorkRevision))
		}
	}
	guard.conditions = cond
	return guard, nil
}

// ReleaseTo 需要同一版本的完整快照，任何维护、未确认工作、失权或预留过期均保留原锁。
func (e *Election) ReleaseTo(ctx context.Context, t models.Term, s *Snapshot, r Relocation, version string, valid func() bool, guards ...PlacementGuard) error {
	if s == nil || s.term != t || t.Phase != models.Ready || !r.valid(e.plan) || r.Version != version || r.Accepted || valid == nil {
		return ErrUnsafe
	}
	actual, err := s.Relocation()
	if err != nil || actual == nil || *actual != r {
		return ErrConflict
	}
	key := relocationKey(t.Name)
	cond := append(e.noTransfer(t), absent(movePath(t.Name)), sameRevision(key, s.versions[key]), v3.Compare(v3.LeaseValue(key), "=", r.Lease), v3.Compare(v3.Value(key), "=", r.encode()))
	if e.plan.Work.Enabled {
		w, err := s.Work()
		if err != nil || w.Busy() {
			return ErrUnsafe
		}
		wk := workKey(t.ClusterIdentity)
		cond = append(cond, sameRevision(wk, s.versions[wk]))
	}
	cond = append(cond, v3.Compare(v3.ModRevision(models.ProductDir(t.Name)+"/"), "<", s.revision+1).WithPrefix())
	for _, guard := range guards {
		if guard.etcdID != e.plan.EtcdID || len(guard.conditions) == 0 {
			return ErrUnsafe
		}
		if guard.name == "" {
			cond = append(cond, guard.conditions...)
		} else if guard.name != t.Name {
			cond = append(cond, guard.conditions...)
			cond = append(cond, absent(relocationKey(guard.name)))
		}
	}
	if len(cond) > 128 {
		return ErrUnsafe
	}
	if !valid() {
		return ErrNotLeader
	}
	r.Accepted = true
	res, err := e.c.client.Txn(ctx).If(cond...).Then(v3.OpDelete(models.LockPath(t.Name)), exitRecord(t, "capacity_relocation"), v3.OpPut(key, r.encode(), v3.WithLease(v3.LeaseID(r.Lease)))).Commit()
	if err != nil {
		return relocationWriteError(err)
	}
	if !res.Succeeded {
		return ErrConflict
	}
	return nil
}

// Relocate 只能用本调用创建的租约收尾，不能从外部指定待撤销的租约。
func (e *Election) Relocate(ctx context.Context, source models.Term, target, boot, version string, started func()) (LeadershipView, error) {
	reserve, cancel := context.WithTimeout(ctx, e.plan.Interval())
	r, err := e.reserveRelocation(reserve, source, target, boot, version)
	cancel()
	if err != nil {
		return LeadershipView{}, err
	}
	return e.acceptRelocation(ctx, r, source, started)
}

// 权限不足或请求超限会明确拒绝事务。只有提交结果未知才需要原 Master 停止发令。
func relocationWriteError(err error) error {
	if Classify(err) == KindRejected {
		return ErrUnsafe
	}
	return models.ErrResultUnknown
}
