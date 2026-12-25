package etcd

import (
	"context"
	"encoding/json"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	v3 "go.etcd.io/etcd/client/v3"
)

func historyPath(name string) string { return models.ProductDir(name) + "/core-ha/tenures" }
func exitPath(name string) string    { return models.ProductDir(name) + "/core-ha/last-exit" }

type TenureEvent struct {
	Node    string `json:"node_id"`
	Epoch   int64  `json:"epoch"`
	Started int64  `json:"started_ms"`
	Reason  string `json:"reason,omitempty"`
}
type TenureHistory struct {
	models.ClusterIdentity
	Previous  []TenureEvent `json:"previous"`
	Truncated bool          `json:"truncated"`
	Current   TenureEvent   `json:"current"`
}

// 锁创建与历史推进同事务，当前选主版本取记录的 mod_revision。
// 只有随释放一起写入的退出原因才可信。缺记录时不猜测是进程故障还是网络分区。
func (e *Election) nextHistory(ctx context.Context, node string) (int64, string, error) {
	p := e.plan
	key := historyPath(p.Name)
	r, err := e.c.client.Get(ctx, key)
	if err != nil {
		return 0, "", err
	}
	h := TenureHistory{ClusterIdentity: p.ClusterIdentity}
	var rev int64
	if len(r.Kvs) > 0 {
		kv := r.Kvs[0]
		rev = kv.ModRevision
		if kv.Lease != 0 || json.Unmarshal(kv.Value, &h) != nil || h.ClusterIdentity != p.ClusterIdentity || len(h.Previous) > 16 || h.Current.Node == "" || h.Current.Epoch != 0 {
			return 0, "", ErrUnsafe
		}
		previous := h.Current
		previous.Epoch = rev
		previous.Reason = "unconfirmed"
		raw, _, _, _, err := e.c.ReadWithRevisionContext(ctx, exitPath(p.Name))
		if err != nil {
			return 0, "", err
		}
		var exit TenureEvent
		if json.Unmarshal(raw, &exit) == nil && exit.Epoch == rev && exit.Node == previous.Node {
			switch exit.Reason {
			case "capacity_relocation", "step_down", "maintenance", "handoff_timeout", "released":
				previous.Reason = exit.Reason
			}
		}
		h.Previous = append([]TenureEvent{previous}, h.Previous...)
		if len(h.Previous) > 16 {
			h.Previous = h.Previous[:16]
			h.Truncated = true
		}
	}
	h.Current = TenureEvent{Node: node, Started: time.Now().UnixMilli()}
	data, err := json.Marshal(h)
	return rev, string(data), err
}

func exitRecord(t models.Term, reason string) v3.Op {
	data, _ := json.Marshal(TenureEvent{Node: t.NodeID, Epoch: t.Epoch, Reason: reason})
	return v3.OpPut(exitPath(t.Name), string(data))
}

func (e *Election) History(ctx context.Context, t models.Term) (*TenureHistory, error) {
	raw, _, rev, lease, err := e.c.ReadWithRevisionContext(ctx, historyPath(t.Name))
	if err != nil {
		return nil, err
	}
	var h TenureHistory
	if t.Epoch <= 0 || t.ClusterIdentity != e.plan.ClusterIdentity || rev != t.Epoch || lease != 0 || json.Unmarshal(raw, &h) != nil || h.ClusterIdentity != t.ClusterIdentity || h.Current.Node != t.NodeID || len(h.Previous) > 16 {
		return nil, ErrUnsafe
	}
	h.Current.Epoch = rev
	return &h, nil
}
