package etcd

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/ops"
	v3 "go.etcd.io/etcd/client/v3"
)

func transferPath(name string) string { return models.ProductDir(name) + "/core-ha/handoff" }
func maintenanceKey(name, node string) string {
	return models.ProductDir(name) + "/core-ha/maintenance/" + node
}

// 回执保存原操作身份。后继者只能在自己的锁下核对，不能再次释放刚取得的锁。
type handoff struct {
	ID    string `json:"operation_id"`
	Node  string `json:"node"`
	Epoch int64  `json:"epoch"`
	Until int64  `json:"deadline_ms"`
}

func running(w *ops.Shared) bool {
	if w != nil {
		for _, r := range w.Runs {
			if r.State == ops.Submitted || r.Notification != nil && r.Notification.State == ops.Submitted {
				return true
			}
		}
	}
	return false
}

func (s *Snapshot) Quiescing(node string) bool {
	return s.versions[transferPath(s.term.Name)] != 0 || s.versions[maintenanceKey(s.term.Name, node)] != 0
}

// 按集群维护一个候选。暂停时其他候选仍可竞选，恢复必须携带原排空 ID。
// 不改控制计划及拓扑，只允许在当前目录版本的已知节点上操作。
func (e *Election) SetMaintenance(ctx context.Context, node, id string, resume bool) error {
	if e.plan.Nodes[node] == "" || !validUUID(id) || len(e.plan.Nodes) < 2 {
		return ErrUnsafe
	}
	key := maintenanceKey(e.plan.Name, node)
	// 排空操作 ID 是 UUIDv4，无法按签发时间拒绝迟到请求。将完成标记留在目录外，
	// 既不随 resume 删除，也不占用每次接管的拓扑快照。
	record := controlRoot + "maintenance/" + e.plan.ID + "/" + id
	cond := e.base()
	mark := "active/" + node
	var op v3.Op
	if resume {
		cond = append(cond, v3.Compare(v3.Value(key), "=", id), v3.Compare(v3.Value(record), "=", mark))
		mark = "closed/" + node
		op = v3.OpDelete(key)
	} else {
		cond = append(cond, absent(record), absent(movePath(e.plan.Name)), absent(models.FailoverPath(e.plan.Name)), absent(transferPath(e.plan.Name)), absent(relocationKey(e.plan.Name)))
		for candidate := range e.plan.Nodes {
			cond = append(cond, absent(maintenanceKey(e.plan.Name, candidate)))
		}
		op = v3.OpPut(key, id)
	}
	r, err := e.c.client.Txn(ctx).If(cond...).Then(op, v3.OpPut(record, mark)).Commit()
	if err != nil {
		return models.ErrResultUnknown
	}
	if !r.Succeeded && resume {
		// 旧版本只保存了活动维护键。原键与请求完全匹配时允许一次性恢复并封存该号。
		legacy := append(e.base(), v3.Compare(v3.Value(key), "=", id), absent(record))
		r, err = e.c.client.Txn(ctx).If(legacy...).Then(op, v3.OpPut(record, mark)).Commit()
		if err != nil {
			return models.ErrResultUnknown
		}
	}
	if !r.Succeeded {
		// 仅当前同一动作可确认成功，恢复后的旧暂停请求不得重建维护标记。
		repeat := append(e.base(), v3.Compare(v3.Value(record), "=", mark))
		if !resume {
			repeat = append(repeat, v3.Compare(v3.Value(key), "=", id))
		}
		check, err := e.c.client.Txn(ctx).If(repeat...).Then(v3.OpGet(record)).Commit()
		if err != nil {
			return err
		}
		if !check.Succeeded {
			return ErrConflict
		}
	}
	return nil
}

// 收尾与中止共用原记录版本和当前锁。超时不假定外部动作完成，保留原任务与投递证据。
func (e *Election) FinishHandoff(ctx context.Context, t models.Term, s *Snapshot, valid func() bool) (string, error) {
	if s == nil || s.term != t || e.plan.ClusterIdentity != t.ClusterIdentity || valid == nil {
		return "", ErrUnsafe
	}
	if !s.Quiescing(t.NodeID) {
		return "", nil
	}
	if f, err := s.Failover(); err != nil || f != nil {
		return "", ErrUnsafe
	}
	key := transferPath(t.Name)
	mk := maintenanceKey(t.Name, t.NodeID)
	cond := append(e.fence(t), absent(models.FailoverPath(t.Name)), sameRevision(key, s.versions[key]), sameRevision(mk, s.versions[mk]))
	var work *ops.Shared
	if e.plan.Work.Enabled {
		var err error
		if work, err = s.Work(); err != nil {
			return "", err
		}
		wk := workKey(t.ClusterIdentity)
		cond = append(cond, sameRevision(wk, s.versions[wk]))
	}
	release := true
	reason := "step_down"
	var changes []v3.Op
	if s.versions[key] > 0 {
		var x handoff
		if json.Unmarshal(s.data[key], &x) != nil || x.Epoch <= 0 || x.Epoch > t.Epoch || x.Until <= 0 || !validUUID(x.ID) || e.plan.Nodes[x.Node] == "" || x.Epoch == t.Epoch && x.Node != t.NodeID {
			return "", ErrUnsafe
		}
		recKey := e.receiptRoot() + x.ID
		r, err := e.c.client.Get(ctx, recKey)
		if err != nil {
			return "", err
		}
		var rec models.OperationReceipt
		if len(r.Kvs) != 1 || r.Kvs[0].ModRevision != s.versions[key] || json.Unmarshal(r.Kvs[0].Value, &rec) != nil || rec.ClusterIdentity != t.ClusterIdentity || rec.ID != x.ID || rec.Epoch != x.Epoch || rec.State != "waiting" || rec.Action != "step-down" {
			return "", ErrUnsafe
		}
		cond = append(cond, sameRevision(recKey, s.versions[key]))
		rec.State = "committed"
		if x.Epoch < t.Epoch {
			// 原锁已经消失，无需再退位。未回报的任务由 RecoverWork 转人工核对。
			release, reason = false, "handoff_recovered"
		} else if time.Now().UnixMilli() >= x.Until {
			reason = "handoff_timeout"
			rec.State = "aborted"
		} else if running(work) {
			return "waiting", nil
		}
		b, err := json.Marshal(rec)
		if err != nil {
			return "", err
		}
		changes = append(changes, v3.OpDelete(key), v3.OpPut(recKey, string(b)))
	} else {
		if !validUUID(string(s.data[mk])) {
			return "", ErrUnsafe
		}
		if running(work) {
			return "waiting", nil
		}
		reason = "maintenance"
	}
	if release {
		changes = append(changes, v3.OpDelete(models.LockPath(t.Name)), exitRecord(t, reason))
	}
	if !valid() {
		return "", ErrNotLeader
	}
	r, err := e.c.client.Txn(ctx).If(cond...).Then(changes...).Commit()
	if err != nil {
		return "", errors.Join(models.ErrResultUnknown, err)
	}
	if !r.Succeeded {
		return "", ErrConflict
	}
	return reason, nil
}
