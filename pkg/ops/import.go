package ops

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/models"
)

type TaskImport struct {
	ImportRecord
	Cluster  models.ClusterIdentity `json:"cluster"`
	Excluded int                    `json:"excluded"`
	Tasks    []Task                 `json:"-"`
}

// 仅读取可信来源的原始快照。绝不调用会改写本地任务状态的 Queue.Open。
// 运行过、带日志或通知的正文不复制，候选只保留未领取只读任务的结构化定义。
func PreviewImport(owner OwnerKey, node string, raw []byte) (*TaskImport, error) {
	id := owner.ID
	var src state
	if id.Validate() != nil || models.ValidateProduct(node) != nil || len(raw) == 0 || len(raw) > 12<<20 || json.Unmarshal(raw, &src) != nil || src.Tasks == nil || len(src.Tasks) > maxJobs || !src.belongs(&owner) {
		return nil, ErrInvalidWork
	}
	out := &TaskImport{Cluster: id, ImportRecord: ImportRecord{Source: node, Digest: fmt.Sprintf("%x", sha256.Sum256(raw))}}
	for _, observation := range src.Observed {
		if !observation.Terminal {
			return nil, ErrWorkConflict
		}
	}
	for _, key := range slices.Sorted(maps.Keys(src.Tasks)) {
		d := src.Tasks[key]
		if d.ID != key || !idRE.MatchString(key) || d.Version < 1 || !d.Spec.valid() {
			return nil, ErrInvalidWork
		}
		if !slices.Contains([]string{Queued, Succeeded, Failed, Closed, Canceled}, d.State) || d.State == Queued && (d.Recorded || d.Attempt != 0 || !validSharedSpec(d.Spec)) {
			return nil, ErrWorkConflict
		}
		if d.State != Queued {
			out.Excluded++
			continue
		}
		out.Tasks = append(out.Tasks, Task{ID: key, Spec: d.Spec, Due: d.Due})
	}
	out.Count = len(out.Tasks)
	return out, nil
}

const ScheduleID = "scheduled-backup"

func (w *Shared) Initialize(p models.ControlPlan, src *TaskImport, now int64) error {
	if !p.Work.Enabled || w.ClusterIdentity != p.ClusterIdentity || w.Busy() {
		return ErrWorkConflict
	}
	actor := "operator"
	t := models.Term{ClusterIdentity: p.ClusterIdentity, Leadership: models.Leadership{NodeID: "offline"}}
	if src != nil {
		if w.Imported != nil || src.Cluster != p.ClusterIdentity || src.Count != len(src.Tasks) || p.Nodes[src.Source] == "" || !digestRE.MatchString(src.Digest) {
			return ErrWorkConflict
		}
		t.NodeID = src.Source
		for _, old := range src.Tasks {
			if old.Spec.Kind == Archive || old.ID == ScheduleID {
				return ErrWorkConflict
			}
			spec := old.Spec
			spec.At = max(now, old.Due, spec.At)
			if err := w.Apply(t, actor, "", SharedChange{Change: Change{Action: "create", ID: old.ID, Spec: &spec}}, now); err != nil {
				return err
			}
		}
		record := src.ImportRecord
		w.Imported = &record
		w.Record(t, now, actor, "queue/import", src.Digest, "")
	}
	if p.Work.Interval > 0 {
		at := now
		if old := w.Definitions[ScheduleID]; old != nil {
			if old.Kind != Archive || old.State != Canceled && old.State != Closed {
				return ErrWorkConflict
			}
			// 重新启用只创建未来修订，不改变旧窗口、归档号和未知结果。
			at = max(now, old.Last) + p.Work.Interval
			old.Spec = Spec{Kind: Archive, At: at}
			old.Until, old.Notify, old.Attempt, old.Progress = 0, false, 0, 0
			old.Due, old.State, old.User, old.Interval, old.Missed = at, Queued, actor, p.Work.Interval, Skip
			old.Revision++
			old.note(now, "已重新启用备份计划")
		} else {
			x := SharedChange{Change: Change{ID: ScheduleID, Action: "create", Spec: &Spec{Kind: Archive, At: at}}, Interval: p.Work.Interval, Missed: Skip}
			if err := w.Apply(t, actor, "", x, now); err != nil {
				return err
			}
		}
	}
	w.Record(t, now, actor, "enable", p.ID, "")
	return nil
}

type OwnerKey struct {
	ID  models.ClusterIdentity
	Key consoleauth.Key
}
type queueBinding struct {
	models.ClusterIdentity
	Proof string `json:"proof"`
}

func OpenOwned(dir string, limit int, runner Runner, notify Notify, owner OwnerKey) (*Queue, error) {
	if owner.ID.Validate() != nil || owner.Key == (consoleauth.Key{}) {
		return nil, ErrInvalidWork
	}
	return openQueue(dir, owner.ID.Name, limit, runner, notify, &owner)
}
func (data state) proofData() string {
	data.Binding = nil
	b, _ := json.Marshal(data)
	return fmt.Sprintf("%x", sha256.Sum256(b))
}
func (data state) belongs(o *OwnerKey) bool {
	if o == nil {
		return data.Binding == nil
	}
	return o.Key != (consoleauth.Key{}) && data.Binding != nil && data.Binding.ClusterIdentity == o.ID && o.Key.ValidAttestation(data.Binding.Proof, "local-queue-v1", o.ID.Name, data.proofData())
}
func (q *Queue) write(data state) error {
	if q.owner != nil {
		data.Binding = &queueBinding{ClusterIdentity: q.owner.ID, Proof: q.owner.Key.Attest("local-queue-v1", q.owner.ID.Name, data.proofData())}
	}
	return q.file.Write(data)
}
