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

func workKey(id models.ClusterIdentity) string {
	return fmt.Sprintf("%swork/%s/%d", controlRoot, id.ID, id.Generation)
}

func decodeWork(id models.ClusterIdentity, raw []byte) (*ops.Shared, error) {
	if len(raw) == 0 || len(raw) > ops.SharedBytes {
		return nil, ErrUnsafe
	}
	var w ops.Shared
	if json.Unmarshal(raw, &w) != nil || w.Validate(id) != nil {
		return nil, ErrUnsafe
	}
	return &w, nil
}

func (s *Snapshot) Work() (*ops.Shared, error) {
	return decodeWork(s.term.ClusterIdentity, s.data[workKey(s.term.ClusterIdentity)])
}

func (s *Snapshot) Operations() (*ops.Ledger, error) {
	l := &ops.Ledger{Entries: map[string]ops.Operation{}}
	if b := s.data[models.OperationsPath(s.term.Name)]; b != nil {
		if json.Unmarshal(b, l) != nil || l.Validate() != nil {
			return nil, ErrUnsafe
		}
	}
	return l, nil
}

func (e *Election) ChangeTask(ctx context.Context, t models.Term, s *Snapshot, op models.OperationReceipt, x ops.SharedChange, valid func() bool) (models.OperationReceipt, error) {
	if !e.plan.Work.Enabled || op.Action != "tasks/"+x.Action || x.Notify && !e.plan.Work.Notifications || x.Spec != nil && x.Spec.Kind == ops.Archive && !e.plan.Work.Archive {
		return models.OperationReceipt{}, ErrUnsafe
	}
	op.Object = x.ID
	return e.submit(ctx, t, s, op, 0, valid, func(w *ops.Shared) (v3.Op, error) {
		if x.Spec != nil {
			for _, target := range x.Spec.Targets {
				if s.versions[models.ProxyPath(t.Name, target)] == 0 {
					return v3.Op{}, ErrUnsafe
				}
			}
		}
		return v3.Op{}, w.Apply(t, op.Actor, op.ID, x, time.Now().Unix())
	})
}

// 仅归档重新选主前的操作记录。PITR 维护标记、执行进程、未知结果及业务数据都不随归档改变。
func (e *Election) ReviewOperation(ctx context.Context, t models.Term, s *Snapshot, op models.OperationReceipt, id string, epoch, version int64, valid func() bool) (models.OperationReceipt, error) {
	if !e.plan.Work.Enabled || op.Action != "recovery/ack" || epoch <= 0 || epoch >= t.Epoch || version <= 0 {
		return models.OperationReceipt{}, ErrUnsafe
	}
	op.Object = id
	return e.submit(ctx, t, s, op, 0, valid, func(w *ops.Shared) (v3.Op, error) {
		l, err := s.Operations()
		if err != nil {
			return v3.Op{}, err
		}
		r, ok := l.Entries[id]
		if !ok || r.Epoch != epoch || r.Version != version || !r.NeedsReview(t.Epoch) {
			return v3.Op{}, ErrConflict
		}
		if r.Kind == ops.PITR {
			var g models.Group
			if r.Group < 1 || json.Unmarshal(s.data[models.GroupPath(t.Name, r.Group)], &g) != nil || g.Id != r.Group || g.PitrJobID != "" {
				return v3.Op{}, ErrUnsafe
			}
		}
		now := time.Now().Unix()
		r.State, r.ReviewedEpoch, r.Updated = ops.Closed, t.Epoch, now
		r.Version++
		next, err := l.With(r)
		if err != nil {
			return v3.Op{}, ErrUnsafe
		}
		b, err := json.Marshal(next)
		if err != nil {
			return v3.Op{}, err
		}
		w.Record(t, now, op.Actor, op.Action, id, op.ID)
		return v3.OpPut(models.OperationsPath(t.Name), string(b)), nil
	})
}

func (e *Election) updateWork(ctx context.Context, t models.Term, s *Snapshot, valid func() bool, fn func(*ops.Shared, int64) (*ops.Ticket, error)) (*ops.Ticket, error) {
	if !e.plan.Work.Enabled || s == nil || s.term != t || t.Phase != models.Ready || t.ClusterIdentity != e.plan.ClusterIdentity || valid == nil || s.versions[models.FailoverPath(t.Name)] != 0 {
		return nil, ErrUnsafe
	}
	w, err := s.Work()
	if err != nil {
		return nil, err
	}
	seq := w.Sequence
	ticket, err := fn(w, time.Now().Unix())
	if err != nil || w.Sequence == seq {
		return nil, err
	}
	data, err := w.Encode(t.ClusterIdentity)
	if err != nil {
		return nil, err
	}
	k := workKey(t.ClusterIdentity)
	// 预留最终结果与核对空间。提交与旧任务、拓扑和切换的任何并发变化都必须重读。
	if ticket != nil && !ticket.Delivery && ticket.State == ops.Claimed && len(data) > ops.AdmissionBytes {
		return nil, ops.ErrWorkFull
	}
	cond := append(e.fence(t), absent(movePath(t.Name)), sameRevision(k, s.versions[k]), absent(models.FailoverPath(t.Name)), sameRevision(models.OperationsPath(t.Name), s.versions[models.OperationsPath(t.Name)]))
	cond = append(cond, v3.Compare(v3.ModRevision(models.ProductDir(t.Name)+"/"), "<", s.revision+1).WithPrefix())
	if !valid() {
		return nil, ErrNotLeader
	}
	r, err := e.c.client.Txn(ctx).If(cond...).Then(v3.OpPut(k, string(data))).Commit()
	if err != nil {
		return nil, models.ErrResultUnknown
	}
	if e.checkHistory(s.revision, r.Header.Revision, r.Header.ClusterId) != nil {
		return nil, models.ErrResultUnknown
	}
	if !r.Succeeded {
		return nil, ErrConflict
	}
	return ticket, nil
}

func (e *Election) ClaimTask(ctx context.Context, t models.Term, s *Snapshot, valid func() bool) (*ops.Ticket, error) {
	if s == nil || s.Quiescing(t.NodeID) {
		return nil, ErrUnsafe
	}
	return e.updateWork(ctx, t, s, valid, func(w *ops.Shared, now int64) (*ops.Ticket, error) {
		ledger, err := s.Operations()
		if err != nil || len(ledger.Restrictions(t.Epoch)) > 0 {
			return nil, ErrUnsafe
		}
		if w.Recover(t, now) {
			return nil, nil
		}
		ticket, err := w.Claim(t, now)
		if err != nil || ticket == nil {
			return nil, err
		}
		if ticket.Delivery && !e.plan.Work.Notifications || ticket.Kind == ops.Archive && !e.plan.Work.Archive {
			return nil, ErrUnsafe
		}
		return ticket, nil
	})
}
func (e *Election) SubmitTask(ctx context.Context, t models.Term, s *Snapshot, x ops.Ticket, valid func() bool) (*ops.Ticket, error) {
	if s == nil || s.Quiescing(t.NodeID) {
		return nil, ErrUnsafe
	}
	return e.updateWork(ctx, t, s, valid, func(w *ops.Shared, now int64) (*ops.Ticket, error) { return w.Submit(t, x, now) })
}
func (e *Election) FinishTask(ctx context.Context, t models.Term, s *Snapshot, x ops.Ticket, r ops.Completion, valid func() bool) error {
	_, err := e.updateWork(ctx, t, s, valid, func(w *ops.Shared, now int64) (*ops.Ticket, error) { return nil, w.Finish(t, x, r, now) })
	return err
}

// 在派发点再次从协调器核验许可，不能用旧快照或本地的 claimed 作执行许可。
func (e *Election) CheckTask(ctx context.Context, t models.Term, x ops.Ticket) error {
	if !e.plan.Work.Enabled || t.ClusterIdentity != e.plan.ClusterIdentity || t.Phase != models.Ready {
		return ErrUnsafe
	}
	k := workKey(t.ClusterIdentity)
	r, err := e.c.client.Txn(ctx).If(append(e.fence(t), absent(movePath(t.Name)), absent(models.FailoverPath(t.Name)), absent(transferPath(t.Name)), absent(maintenanceKey(t.Name, t.NodeID)))...).Then(v3.OpGet(k)).Commit()
	if err != nil {
		return err
	}
	if !r.Succeeded || r.Header.ClusterId != t.EtcdID || len(r.Responses[0].GetResponseRange().Kvs) != 1 {
		return ErrNotLeader
	}
	w, err := decodeWork(t.ClusterIdentity, r.Responses[0].GetResponseRange().Kvs[0].Value)
	if err != nil || !w.Permit(t, x) {
		return ErrUnsafe
	}
	if !x.Delivery {
		d := w.Definitions[x.ID]
		if d.Kind != x.Spec.Kind || !slices.Equal(d.Targets, x.Spec.Targets) {
			return ErrUnsafe
		}
	}
	return nil
}

// 同一事务封存来源并切换管理协议。源节点本地只保留只读原件，回退持久模式也不再启动旧队列。
func (c *Client) EnableWithTasks(p models.ControlPlan, authority string, expected int64, source *ops.TaskImport) error {
	if !p.Work.Enabled || source == nil {
		return ErrUnsafe
	}
	return c.changeLeaseMode("enable-lease", p, authority, expected, "", source, nil)
}

func (c *Client) WorkSealed(id models.ClusterIdentity) (bool, error) {
	if id.Validate() != nil {
		return false, ErrUnsafe
	}
	_, _, rev, lease, err := c.ReadWithRevision(workKey(id))
	if err != nil {
		return false, err
	}
	if lease != 0 {
		return false, ErrUnsafe
	}
	return rev != 0, nil
}

// 只读预览必须属于同一身份和部署授权。预览不改变目录与队列，真正导入再比较目录版本。
func (c *Client) CheckWorkSource(id models.ClusterIdentity, authority string, expected int64) error {
	m, err := c.lookupCluster(id)
	if err != nil {
		return err
	}
	if m.revision != expected || expected <= 0 || m.Authority != authority || m.Mode != models.ManagedPersistent || m.State != "Active" {
		return ErrControlChanged
	}
	sealed, err := c.WorkSealed(id)
	if err != nil {
		return err
	}
	if sealed {
		return ErrConflict
	}
	return nil
}

// 重新选主后，即使拓扑尚未恢复，也要标出原 Master 未确认的操作。
// 此路径只收紧状态，不派发工作，也不改变任何拓扑、维护标记或业务数据。
func (e *Election) RecoverWork(ctx context.Context, t models.Term, s *Snapshot, valid func() bool) (bool, error) {
	if !e.plan.Work.Enabled || s == nil || t != s.term || t.ClusterIdentity != e.plan.ClusterIdentity || valid == nil {
		return false, ErrUnsafe
	}
	w, err := s.Work()
	if err != nil {
		return false, err
	}
	if w.LastOwner.Epoch > t.Epoch || w.LastOwner.Epoch == t.Epoch && w.LastOwner != ops.Owner(t) {
		return false, ErrUnsafe
	}
	now := time.Now().Unix()
	changed := w.Recover(t, now)
	if w.LastOwner != ops.Owner(t) {
		w.LastOwner = ops.Owner(t)
		w.Record(t, now, "core", "term/start", t.BootID, "")
		changed = true
	}
	if !changed {
		return false, nil
	}
	b, err := w.Encode(t.ClusterIdentity)
	if err != nil {
		return false, err
	}
	k := workKey(t.ClusterIdentity)
	if !valid() {
		return false, ErrNotLeader
	}
	resp, err := e.c.client.Txn(ctx).If(append(e.fence(t), sameRevision(k, s.versions[k]))...).Then(v3.OpPut(k, string(b))).Commit()
	if err != nil || e.checkHistory(s.revision, resp.Header.Revision, resp.Header.ClusterId) != nil {
		return false, models.ErrResultUnknown
	}
	if !resp.Succeeded {
		return false, ErrConflict
	}
	return true, nil
}
