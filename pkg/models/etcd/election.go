package etcd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/ops"
	"github.com/realli07kkk/kibikv/pkg/utils/httpx"
	v3 "go.etcd.io/etcd/client/v3"
)

var (
	ErrControlChanged = errors.New("cluster protocol, control record or authority changed")
	ErrNotLeader      = errors.New("not current leader")
	ErrNoProgress     = errors.New("coordinator history regressed")
	ErrOccupied       = errors.New("election lost")
)

func controlKey(name string) string { return models.ProductDir(name) + "/core-ha/config" }

// ChangeLeaseMode 是唯一改变锁协议的入口。排空先阻止原 Master 继续写入，
// 已有锁由旧持有者撤销或自然过期。完成和中止都须检查同一排空操作 ID 和目录版本。
func (c *Client) ChangeLeaseMode(action string, p models.ControlPlan, authority string, expected int64, drain string) error {
	return c.changeLeaseMode(action, p, authority, expected, drain, nil, nil)
}

func (c *Client) changeLeaseMode(action string, p models.ControlPlan, authority string, expected int64, drain string, source *ops.TaskImport, admission *CatalogAdmission) error {
	m, err := c.lookupCluster(p.ClusterIdentity)
	if err != nil {
		return err
	}
	if expected <= 0 || expected != m.revision || m.Authority != authority || p.EtcdID != c.clusterID || p.ValidatePlan() != nil || p.DrainID != "" {
		return ErrControlChanged
	}
	key := controlKey(m.Name)
	cond := append(m.stopped(), absent(models.FailoverPath(m.Name)), absent(transferPath(m.Name)))
	var configOp v3.Op
	var extra []v3.Op
	next := m.clusterRecord
	if action == "enable-lease" {
		if m.Mode != models.ManagedPersistent || m.State != "Active" {
			return ErrControlChanged
		}
		bindings, err := c.ReadPrefix(resourceRefs(m.ID))
		if err != nil {
			return err
		}
		for _, raw := range bindings {
			var b ResourceOwner
			if json.Unmarshal(raw, &b) != nil || b.ClusterIdentity != p.ClusterIdentity || b.State != "Bound" {
				return fmt.Errorf("unresolved resource before lease conversion")
			}
		}
		cond = append(cond, absent(key))
		if admission != nil {
			if !admission.Placement.valid() || admission.Revision < expected {
				return ErrControlChanged
			}
			// 预算快照之后任何目录登记或变更都要求重新计算，避免并发扩容超卖。
			cond = append(cond, v3.Compare(v3.ModRevision(directoryKey("")), "<", admission.Revision+1).WithPrefix())
			next.Placement = &admission.Placement
		}
		next.Mode = models.ManagedLease
	} else {
		if m.Mode != models.ManagedLease || !validUUID(drain) {
			return ErrControlChanged
		}
		data, _, rev, lease, err := c.ReadWithRevision(key)
		if err != nil {
			return err
		}
		var current models.ControlPlan
		if rev != expected || lease != 0 || !trustedPlan(data, &current) || !samePlan(current, p) {
			return ErrControlChanged
		}
		cond = append(cond, sameRevision(key, expected))
		switch action {
		case "drain-lease":
			if m.State != "Active" || current.DrainID != "" {
				return ErrControlChanged
			}
			cond = append(m.fence(), absent(movePath(m.Name)), absent(relocationKey(m.Name)), absent(transferPath(m.Name)), absent(restorePath(m.Name)), absent(models.FailoverPath(m.Name)), sameRevision(key, expected))
			for node := range p.Nodes {
				cond = append(cond, absent(maintenanceKey(m.Name, node)))
			}
			next.State = "Draining"
			p.DrainID = drain
		case "disable-lease", "abort-drain":
			if m.State != "Draining" || current.DrainID != drain {
				return ErrControlChanged
			}
			next.State = "Active"
			if action == "disable-lease" {
				next.Mode = models.ManagedPersistent
				next.Placement = nil
			}
		default:
			return ErrControlChanged
		}
	}
	if action != "abort-drain" {
		wkey := workKey(p.ClusterIdentity)
		raw, _, rev, lease, err := c.ReadWithRevision(wkey)
		if err != nil {
			return err
		}
		if lease != 0 || rev == 0 && p.Work.Enabled && action != "enable-lease" {
			return ErrUnsafe
		}
		cond = append(cond, sameRevision(wkey, rev))
		w := ops.NewShared(p.ClusterIdentity)
		if rev != 0 {
			w, err = decodeWork(p.ClusterIdentity, raw)
			if err != nil || w.Busy() {
				return ErrUnsafe
			}
		}
		if action == "enable-lease" && p.Work.Enabled {
			if err := w.Initialize(p, source, time.Now().Unix()); err != nil {
				return err
			}
			data, err := w.Encode(p.ClusterIdentity)
			if err != nil {
				return err
			}
			if len(data) > ops.AdmissionBytes {
				return ops.ErrWorkFull
			}
			extra = append(extra, v3.OpPut(wkey, string(data)))
		}
	}
	if next.Mode == models.ManagedPersistent {
		configOp = v3.OpDelete(key)
	} else {
		data, err := json.Marshal(p)
		if err != nil {
			return err
		}
		configOp = v3.OpPut(key, string(data))
	}
	data, err := json.Marshal(next)
	if err != nil {
		return err
	}
	return c.writeTxn(cond, append(extra, configOp, v3.OpPut(directoryKey(m.ID), string(data)), v3.OpPut(managementKey(m.Name), string(data)))...)
}

func validUUID(s string) bool {
	v, e := uuid.Parse(s)
	return e == nil && v != uuid.Nil && v.String() == s
}

// 读者不能证明理解所有限制时，禁止候选接管及读改写。保留只读状态入口供核对。
func trustedPlan(data []byte, p *models.ControlPlan) bool {
	return httpx.DecodeStrictJSONWithMap(data, p, "nodes") == nil && p.ValidatePlan() == nil
}

func samePlan(a, b models.ControlPlan) bool {
	return a.ClusterIdentity == b.ClusterIdentity && a.Protocol == b.Protocol && a.EtcdID == b.EtcdID &&
		a.Work == b.Work && a.Failover == b.Failover && a.Fingerprint == b.Fingerprint && a.MetadataWrites == b.MetadataWrites && a.OnlineSlotMoves == b.OnlineSlotMoves && a.TTL == b.TTL && a.Deadline == b.Deadline &&
		a.Retry == b.Retry && a.DrainTimeout == b.DrainTimeout && maps.Equal(a.Nodes, b.Nodes)
}

type Election struct {
	c             *Client
	plan          models.ControlPlan
	m             *management
	high          atomic.Int64
	receiptCursor atomic.Pointer[string]
}

func (c *Client) Election(p models.ControlPlan, authority string) (*Election, error) {
	if p.ValidatePlan() != nil || p.EtcdID != c.clusterID || p.DrainID != "" {
		return nil, ErrControlChanged
	}
	m, err := c.lookupCluster(p.ClusterIdentity)
	if err != nil {
		return nil, err
	}
	if m.Authority != authority || m.Mode != models.ManagedLease || m.State != "Active" {
		return nil, ErrControlChanged
	}
	data, _, rev, lease, err := c.ReadWithRevision(controlKey(p.Name))
	if err != nil {
		return nil, err
	}
	var actual models.ControlPlan
	if lease != 0 || rev != m.revision || !trustedPlan(data, &actual) || actual.DrainID != "" || !samePlan(actual, p) {
		return nil, ErrControlChanged
	}
	p.Nodes = maps.Clone(p.Nodes)
	return &Election{c: c, m: m, plan: p}, nil
}

func (e *Election) DirectoryRevision() int64 { return e.m.revision }

func (e *Election) base() []v3.Cmp {
	return append(e.m.fence(), absent(restorePath(e.plan.Name)), sameRevision(controlKey(e.plan.Name), e.m.revision))
}

func (e *Election) fence(t models.Term) []v3.Cmp {
	k := models.LockPath(e.plan.Name)
	return append(e.base(), v3.Compare(v3.CreateRevision(k), "=", t.Epoch), sameRevision(k, t.Mod), v3.Compare(v3.LeaseValue(k), "=", t.Lease))
}

// 只有已观察到的前序读可以构成下界。并发 RPC 的乱序返回不能误判回退。
func (e *Election) checkHistory(start, rev int64, id uint64) error {
	if id != e.c.clusterID || rev < start || rev < e.m.revision {
		return ErrNoProgress
	}
	for n := e.high.Load(); rev > n; n = e.high.Load() {
		if e.high.CompareAndSwap(n, rev) {
			break
		}
	}
	return nil
}

type LeadershipView struct {
	Maintenance string
	Term        models.Term
	Model       models.Topom
	Revision    int64
}

// Observe 以线性一致读确认 Master 和选主版本。Watch 仅唤醒下一次 Observe。
func (e *Election) Observe(ctx context.Context) (LeadershipView, error) {
	var view LeadershipView
	start := e.high.Load()
	r, err := e.c.client.Txn(ctx).If(e.base()...).Then(v3.OpGet(models.LockPath(e.plan.Name)), v3.OpGet(maintenanceKey(e.plan.Name, ""), v3.WithPrefix(), v3.WithLimit(2))).Commit()
	if err != nil {
		return view, err
	}
	if err = e.checkHistory(start, r.Header.Revision, r.Header.ClusterId); err != nil {
		return view, err
	}
	if !r.Succeeded {
		return view, ErrControlChanged
	}
	view.Revision = r.Header.Revision
	paused := r.Responses[1].GetResponseRange().Kvs
	if len(paused) > 1 {
		return view, ErrControlChanged
	}
	if len(paused) == 1 {
		node := strings.TrimPrefix(string(paused[0].Key), maintenanceKey(e.plan.Name, ""))
		if e.plan.Nodes[node] == "" || !validUUID(string(paused[0].Value)) {
			return view, ErrControlChanged
		}
		view.Maintenance = node
	}
	kvs := r.Responses[0].GetResponseRange().Kvs
	if len(kvs) == 0 {
		return view, nil
	}
	kv := kvs[0]
	t := &view.Model
	if kv.Lease == 0 || json.Unmarshal(kv.Value, t) != nil || t.Leadership == nil || t.ProductName != e.plan.Name || t.ClusterID != e.plan.ID || t.Generation != e.plan.Generation || !validUUID(t.OwnerID) {
		return view, ErrControlChanged
	}
	l := t.Leadership
	if l.Phase != models.Ready && l.Phase != models.Degraded && l.Phase != models.RecoveryOnly && l.Phase != models.Recovering {
		return view, ErrControlChanged
	}
	addr, ok := e.plan.Nodes[l.NodeID]
	if !ok || t.AdminAddr != addr+"/clusters/"+e.plan.Name || !validUUID(l.BootID) || l.EtcdID != e.plan.EtcdID || l.Protocol != models.LeaseProtocol || l.PlanRevision != e.m.revision {
		return view, ErrControlChanged
	}
	view.Term = models.Term{ClusterIdentity: e.plan.ClusterIdentity, Leadership: *l, Owner: t.OwnerID, Epoch: kv.CreateRevision, Mod: kv.ModRevision, Lease: kv.Lease}
	return view, nil
}

func (e *Election) WaitChange(ctx context.Context, revision int64) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	watch := e.c.client.Watch(ctx, models.LockPath(e.plan.Name), v3.WithRev(revision+1))
	select {
	case <-ctx.Done():
	case <-watch:
	}
}

// 每次尝试独占一个租约。未知结果只按最初的 owner、lease 和计划核验，绝不盲写第二次。
func (e *Election) Campaign(ctx context.Context, node, boot string) (LeadershipView, error) {
	return e.campaign(ctx, node, boot, nil)
}
func (e *Election) campaign(ctx context.Context, node, boot string, reserved *Relocation) (LeadershipView, error) {
	var empty LeadershipView
	addr, ok := e.plan.Nodes[node]
	if !ok || !validUUID(boot) {
		return empty, ErrControlChanged
	}
	grant, err := e.c.client.Grant(ctx, e.plan.TTL)
	if err != nil {
		return empty, err
	}
	keep := false
	defer func() {
		if !keep {
			e.revoke(grant.ID)
		}
	}()
	if grant.ResponseHeader == nil || grant.ClusterId != e.plan.EtcdID || grant.ID == 0 || grant.TTL < e.plan.TTL {
		return empty, ErrControlChanged
	}
	l := models.Leadership{Protocol: models.LeaseProtocol, NodeID: node, BootID: boot, EtcdID: e.plan.EtcdID, Phase: models.Recovering, PlanRevision: e.m.revision}
	t := models.Topom{Leadership: &l, OwnerID: uuid.NewString(), ProductName: e.plan.Name, ClusterID: e.plan.ID, Generation: e.plan.Generation, AdminAddr: addr + "/clusters/" + e.plan.Name, StartTime: time.Now().String(), Token: uuid.NewString()}
	key := models.LockPath(e.plan.Name)
	rev, history, err := e.nextHistory(ctx, node)
	if err != nil {
		return empty, err
	}
	hk := historyPath(e.plan.Name)
	cond := append(e.base(), absent(key), absent(maintenanceKey(e.plan.Name, node)), sameRevision(hk, rev))
	updates := []v3.Op{v3.OpPut(key, string(t.Encode()), v3.WithLease(grant.ID)), v3.OpPut(hk, history)}
	rk := relocationKey(e.plan.Name)
	if reserved == nil {
		cond = append(cond, absent(rk))
	} else {
		if !reserved.Accepted || reserved.Target != node || reserved.Boot != boot || reserved.Epoch != rev || !reserved.valid(e.plan) {
			return empty, ErrUnsafe
		}
		cond = append(cond, v3.Compare(v3.Value(rk), "=", reserved.encode()), v3.Compare(v3.LeaseValue(rk), "=", reserved.Lease))
		updates = append(updates, v3.OpDelete(rk))
	}
	resp, putErr := e.c.client.Txn(ctx).If(cond...).Then(updates...).Commit()
	if putErr == nil && !resp.Succeeded {
		return empty, ErrOccupied
	}
	confirm, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	v, err := e.Observe(confirm)
	if err != nil {
		return empty, fmt.Errorf("%w: confirm election: %v", models.ErrResultUnknown, err)
	}
	if v.Term.Owner != t.OwnerID || v.Term.Lease != int64(grant.ID) || v.Term.Leadership != l || v.Term.Mod != v.Term.Epoch || (putErr == nil && resp.Header.Revision != v.Term.Epoch) {
		return empty, ErrNotLeader
	}
	keep = true
	return v, nil
}

func (e *Election) revoke(id v3.LeaseID) {
	e.revokeContext(context.Background(), id)
}

func (e *Election) revokeContext(parent context.Context, id v3.LeaseID) {
	if parent.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(parent, time.Second)
	defer cancel()
	_, _ = e.c.client.Revoke(ctx, id)
}

// 一次请求最多续一次，没有在监督器关闭后仍可能活跃的隐式续租循环。
func (e *Election) Renew(ctx context.Context, t models.Term) error {
	r, err := e.c.client.KeepAliveOnce(ctx, v3.LeaseID(t.Lease))
	if err != nil {
		return err
	}
	if r == nil || r.ResponseHeader == nil || r.ID != v3.LeaseID(t.Lease) || r.TTL <= e.plan.Deadline || r.ClusterId != e.plan.EtcdID {
		return ErrNotLeader
	}
	return nil
}

func (e *Election) Publish(ctx context.Context, v LeadershipView, phase string) (LeadershipView, error) {
	if phase != models.Ready && phase != models.Degraded && phase != models.RecoveryOnly && phase != models.Recovering {
		return v, ErrControlChanged
	}
	t := v.Term
	if t.ClusterIdentity != e.plan.ClusterIdentity || !matchesLock(t, &v.Model) {
		return v, ErrNotLeader
	}
	model := v.Model
	l := t.Leadership
	l.Phase = phase
	model.Leadership = &l
	resp, err := e.c.client.Txn(ctx).If(append(e.fence(t), v3.Compare(v3.Value(models.LockPath(e.plan.Name)), "=", string(v.Model.Encode())))...).Then(v3.OpPut(models.LockPath(e.plan.Name), string(model.Encode()), v3.WithLease(v3.LeaseID(t.Lease)))).Commit()
	if err == nil && !resp.Succeeded {
		return v, ErrNotLeader
	}
	next, err := e.Observe(ctx)
	if err != nil {
		return v, err
	}
	if !next.Term.SameOwner(t) || next.Term.Phase != phase {
		return v, ErrNotLeader
	}
	return next, nil
}

// Release 不接受通用删锁入口。只释放与最后确认阶段完全相同的锁。
func (e *Election) Release(ctx context.Context, t models.Term) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if t.ClusterIdentity != e.plan.ClusterIdentity {
		return ErrNotLeader
	}
	if err := e.c.CheckTerm(ctx, t); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	r, err := e.c.client.Txn(ctx).If(e.fence(t)...).Then(v3.OpDelete(models.LockPath(e.plan.Name)), exitRecord(t, "released")).Commit()
	if err != nil {
		return err
	}
	if !r.Succeeded {
		return ErrNotLeader
	}
	// 已提交的删锁与退出记录不因剩余时间不足而回退，撤租最多使用原请求余量。
	e.revokeContext(ctx, v3.LeaseID(t.Lease))
	return nil
}

func matchesLock(t models.Term, model *models.Topom) bool {
	return model.Leadership != nil && *model.Leadership == t.Leadership && model.OwnerID == t.Owner && model.ClusterID == t.ID && model.Generation == t.Generation && model.ProductName == t.Name
}

func (c *Client) CheckTerm(ctx context.Context, t models.Term) error {
	if t.Validate() != nil || t.EtcdID != c.clusterID || t.Protocol != models.LeaseProtocol || t.Epoch <= 0 || t.Lease == 0 || t.Mod <= 0 || t.PlanRevision <= 0 {
		return ErrNotLeader
	}
	m := &management{clusterRecord: clusterRecord{ClusterIdentity: t.ClusterIdentity}, revision: t.PlanRevision}
	e := &Election{m: m, c: c, plan: models.ControlPlan{ClusterIdentity: t.ClusterIdentity}}
	r, err := c.client.Txn(ctx).If(e.fence(t)...).Then(v3.OpGet(models.LockPath(t.Name)), v3.OpGet(controlKey(t.Name))).Commit()
	if err != nil {
		return err
	}
	if !r.Succeeded || r.Header.ClusterId != c.clusterID {
		return ErrNotLeader
	}
	var model models.Topom
	var p models.ControlPlan
	if json.Unmarshal(r.Responses[0].GetResponseRange().Kvs[0].Value, &model) != nil || !matchesLock(t, &model) ||
		!trustedPlan(r.Responses[1].GetResponseRange().Kvs[0].Value, &p) || p.ClusterIdentity != t.ClusterIdentity || p.DrainID != "" || p.EtcdID != t.EtcdID || model.AdminAddr != p.Nodes[t.NodeID]+"/clusters/"+t.Name {
		return ErrNotLeader
	}
	return nil
}
