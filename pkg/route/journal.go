package route

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/realli07kkk/kibikv/pkg/models"
)

// Journal 只保留未收敛的 slot 和最近一次完成的批次。按 slot 覆盖，同一 slot 只占一个未完成记录。
// Intent 和 Requested 始终指原始批次。Slots 是其中尚未被后续批次接管的范围。
type Journal struct {
	Revision int64       `json:"revision"`
	Version  int         `json:"version"`
	Pending  []*Dispatch `json:"pending,omitempty"`
	Last     *Dispatch   `json:"last,omitempty"`
}

type Dispatch struct {
	ID        string   `json:"operation_id"`
	Epoch     int64    `json:"epoch"`
	Seq       int64    `json:"seq"`
	Started   int64    `json:"started_unix"`
	Intent    string   `json:"intent_sha256"`
	Requested int      `json:"requested"`
	Slots     []int    `json:"slots"`
	Groups    []int    `json:"groups"`
	Targets   []Target `json:"targets"`
}

type Target struct {
	Token       string `json:"token"`
	Started     string `json:"start_time,omitempty"`
	State       string `json:"state"`
	Digest      string `json:"effective_sha256,omitempty"`
	PrimaryOnly bool   `json:"primary_only,omitempty"`
	Conflicts   []int  `json:"conflicting_groups,omitempty"`
}

const (
	NotSent   = "not_sent"
	Unknown   = "unknown"
	Confirmed = "confirmed"
	Legacy    = "legacy"
	Conflict  = "master_conflict"
)

// 目标指纹与回执摘要分开。这里含选举证据，不含各入口本地的副本分层及发送序号。
func NewDispatch(epoch, seq, started int64, slots []*models.Slot, groups []int, targets []Target) *Dispatch {
	h := sha256.New()
	enc := json.NewEncoder(h)
	d := &Dispatch{ID: fmt.Sprintf("%d-%d", epoch, seq), Epoch: epoch, Seq: seq, Started: started, Requested: len(slots), Groups: groups, Targets: targets}
	for _, m := range slots {
		d.Slots = append(d.Slots, m.Id)
		_ = enc.Encode(m)
	}
	d.Intent = hex.EncodeToString(h.Sum(nil))
	slices.Sort(d.Slots)
	return d
}

func (d *Dispatch) Complete() bool {
	for _, t := range d.Targets {
		if len(t.Conflicts) != 0 || t.State != Confirmed && t.State != Legacy {
			return false
		}
	}
	return true
}

// InheritConflicts 在意图落盘前保留同一入口和交叠范围内的组级冲突。
// 最新派发状态与尚未解除的冲突是两件事。未知、未发送和旧版 OK 均不能证明主库已一致。
// 只修改未发布的新批次，不引用旧回执的可变切片。
func (d *Dispatch) InheritConflicts(j *Journal) {
	if j.PendingCount() == 0 {
		return
	}
	var covered [models.MaxSlotNum]bool
	for _, id := range d.Slots {
		covered[id] = true
	}
	guards := make(map[string][]int)
	for _, prior := range j.Pending {
		if !slices.ContainsFunc(prior.Slots, func(id int) bool { return covered[id] }) {
			continue
		}
		for _, t := range prior.Targets {
			for _, gid := range t.Conflicts {
				if _, ok := slices.BinarySearch(d.Groups, gid); ok {
					guards[t.Token] = append(guards[t.Token], gid)
				}
			}
		}
	}
	for i, t := range d.Targets {
		if gids := guards[t.Token]; len(gids) > 0 {
			slices.Sort(gids)
			d.Targets[i].Conflicts = slices.Compact(gids)
		}
	}
}

// 发布后不可修改，未被覆盖的历史范围沿用原始回执，不扩大它的确认范围。
func (j *Journal) With(d *Dispatch) *Journal {
	next := &Journal{Version: 1, Revision: 1}
	if j != nil {
		next.Revision = j.Revision + 1
		next.Last = j.Last
		for _, prev := range j.Pending {
			// 初始意图覆盖全批次，回执可能已经证明只有部分 slot 需要核对。
			if prev.ID == d.ID && prev.Intent == d.Intent {
				continue
			}
			c := *prev
			c.Slots = slices.DeleteFunc(slices.Clone(prev.Slots), func(sid int) bool {
				_, found := slices.BinarySearch(d.Slots, sid)
				return found
			})
			if len(c.Slots) != 0 {
				next.Pending = append(next.Pending, &c)
			}
		}
	}
	if d.Complete() {
		next.Last = d
	} else {
		next.Pending = append(next.Pending, d)
	}
	return next
}

func (j *Journal) PendingCount() int {
	if j == nil {
		return 0
	}
	return len(j.Pending)
}

func validIDs(ids []int, lo, hi int) bool {
	for i, id := range ids {
		if id < lo || id > hi || i > 0 && ids[i-1] >= id {
			return false
		}
	}
	return true
}

func validDigest(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func (d *Dispatch) valid() bool {
	if d == nil || d.Epoch <= 0 || d.Seq <= 0 || d.Started <= 0 || d.ID != fmt.Sprintf("%d-%d", d.Epoch, d.Seq) ||
		len(d.Slots) == 0 || len(d.Slots) > d.Requested || d.Requested > models.MaxSlotNum ||
		!validIDs(d.Slots, 0, models.MaxSlotNum-1) || !validIDs(d.Groups, 1, models.MaxGroupId) ||
		!validDigest(d.Intent) || len(d.Targets) == 0 {
		return false
	}
	for i, t := range d.Targets {
		if t.Token == "" || i > 0 && d.Targets[i-1].Token >= t.Token {
			return false
		}
		if !validIDs(t.Conflicts, 1, models.MaxGroupId) {
			return false
		}
		for _, gid := range t.Conflicts {
			if _, ok := slices.BinarySearch(d.Groups, gid); !ok {
				return false
			}
		}
		switch t.State {
		case Unknown, NotSent, Legacy:
			if t.Digest != "" {
				return false
			}
		case Confirmed, Conflict:
			if !validDigest(t.Digest) || (t.State == Conflict) != (len(t.Conflicts) != 0) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func (j *Journal) Validate() error {
	if j == nil || j.Version != 1 || j.Revision < 0 || j.Last != nil && (!j.Last.valid() || !j.Last.Complete()) {
		return errors.New("invalid route journal")
	}
	var seen [models.MaxSlotNum]bool
	ids := make(map[string]bool)
	if j.Last != nil {
		ids[j.Last.ID] = true
	}
	for _, op := range j.Pending {
		if !op.valid() || op.Complete() || ids[op.ID] {
			return errors.New("invalid pending route operation")
		}
		ids[op.ID] = true
		for _, sid := range op.Slots {
			if seen[sid] {
				return fmt.Errorf("duplicate pending slot %d", sid)
			}
			seen[sid] = true
		}
	}
	return nil
}

// RetainConflicts 只在所有入口都已应答时缩小待核对范围。任一入口缺失回执，
// 就需要按原范围重读。一次 slot 迁移同时依赖源组和目标组。
func (d *Dispatch) RetainConflicts(slots []*models.SlotMapping) {
	var blocked map[int]bool
	for _, t := range d.Targets {
		switch t.State {
		case Unknown, NotSent:
			return
		case Conflict, Legacy:
			if len(t.Conflicts) == 0 {
				continue
			}
			if blocked == nil {
				blocked = make(map[int]bool)
			}
			for _, gid := range t.Conflicts {
				blocked[gid] = true
			}
		}
	}
	if len(blocked) == 0 {
		return
	}
	var ids []int
	affected := make(map[int]bool)
	for _, m := range slots {
		if blocked[m.GroupId] || blocked[m.Action.TargetId] {
			ids = append(ids, m.Id)
			affected[m.GroupId] = true
			affected[m.Action.TargetId] = true
		}
	}
	if len(ids) == 0 {
		return
	}
	slices.Sort(ids)
	d.Slots = ids
	d.Groups = slices.DeleteFunc(slices.Clone(d.Groups), func(gid int) bool { return !affected[gid] })
}
