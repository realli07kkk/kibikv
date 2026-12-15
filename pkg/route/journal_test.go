package route

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/realli07kkk/kibikv/pkg/models"
)

func TestJournalSupersedesOnlyCoveredSlots(t *testing.T) {
	makeDispatch := func(seq int64, state string, ids ...int) *Dispatch {
		var slots []*models.Slot
		for _, id := range ids {
			slots = append(slots, &models.Slot{Id: id, BackendAddrGroupId: 1, BackendAddr: "a"})
		}
		return NewDispatch(5, seq, 100, slots, []int{1}, []Target{{Token: "a", State: state}})
	}
	var j *Journal
	prior := j.With(makeDispatch(1, Unknown, 3, 1))
	after := prior.With(makeDispatch(2, NotSent, 2, 3))
	j = after.With(makeDispatch(3, Legacy, 1, 3))
	if err := j.Validate(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(prior.Pending[0].Slots, []int{1, 3}) || len(after.Pending) != 2 || !slices.Equal(after.Pending[1].Slots, []int{2, 3}) ||
		len(j.Pending) != 1 || !slices.Equal(j.Pending[0].Slots, []int{2}) || j.Last.ID != "5-3" || j.Revision != 3 || j.Pending[0].Requested != 2 {
		t.Fatalf("unexpected journal %+v", j)
	}
	for _, mutate := range []func(*Journal){
		func(x *Journal) { x.Pending[0].Slots[0] = models.MaxSlotNum },
		func(x *Journal) { x.Pending[0].Targets[0].State = "other" },
		func(x *Journal) { x.Pending = append(x.Pending, x.Pending[0]) },
		func(x *Journal) { x.Pending[0].ID = "bad" },
		func(x *Journal) { x.Pending[0].Targets = nil },
		func(x *Journal) { x.Pending[0].Groups = []int{1, 1} },
		func(x *Journal) { x.Pending[0] = nil },
		func(x *Journal) { x.Version = 2 },
	} {
		b, err := json.Marshal(j)
		if err != nil {
			t.Fatal(err)
		}
		var x Journal
		if err := json.Unmarshal(b, &x); err != nil {
			t.Fatal(err)
		}
		mutate(&x)
		if x.Validate() == nil {
			t.Fatal("accepted corrupt journal")
		}
	}
}

func TestReceiptCompatibility(t *testing.T) {
	slots := []*models.Slot{{Id: 1, BackendAddr: "a", BackendAddrGroupId: 1, ReplicaGroups: [][]string{{"b"}}, DispatchEpoch: 4, DispatchSeq: 9}}
	var r Receipt
	if err := json.Unmarshal([]byte(`"OK"`), &r); err != nil || !r.Legacy || r.Check(slots) != nil {
		t.Fatal(err, r)
	}
	r = Receipt{Epoch: 4, Seq: 9, Digest: Digest(slots, true), PrimaryOnly: true}
	if err := r.Check(slots); err != nil {
		t.Fatal(err)
	}
	r.PrimaryOnly = false
	if err := r.Check(slots); err == nil {
		t.Fatal("unverified replicas")
	}
	r.Digest = Digest(slots, false)
	slots[0].BackendMaster = models.MasterEvidence{Source: models.MasterSentinel, Epoch: 3}
	if err := r.Check(slots); err != nil {
		t.Fatal(err)
	}
	slots[0].DispatchEpoch++
	if err := r.Check(slots); err == nil {
		t.Fatal("accepted old tenure")
	}
	r.Epoch++
	r.Digest = strings.Repeat("0", 64)
	if err := r.Check(slots); err == nil {
		t.Fatal("accepted wrong digest")
	}
}

func TestReceiptPartiallyConfirmed(t *testing.T) {
	a := models.Slot{Id: 1, DispatchEpoch: 1, DispatchSeq: 2, BackendAddr: "a", BackendAddrGroupId: 1}
	b := models.Slot{Id: 2, DispatchEpoch: 1, DispatchSeq: 2, BackendAddr: "b", BackendAddrGroupId: 2}
	want := []*models.Slot{&a, &b}
	moved := a
	moved.BackendAddr = "c"
	got := []*models.Slot{&moved, &b}
	v := Receipt{Epoch: 1, Seq: 2, Pending: []int{1}, Digest: Digest(got, false)}
	if v.Check(want) == nil {
		t.Fatal("无法证明组二，却标记已确认")
	}
	v.SetUnaffected(got)
	if err := v.Check(want); err != nil {
		t.Fatal(err)
	}
	b.BackendAddr = "d"
	if v.Check(want) == nil {
		t.Fatal("未校验其他组")
	}
	for _, invalid := range [][]int{{1, 1}, {3}, {2, 1}, {0}} {
		v.Pending = invalid
		v.Digest = Digest(want, false)
		if v.Check(want) == nil {
			t.Fatal("接受无效组", invalid)
		}
	}
	j := NewDispatch(1, 2, 42, want, []int{1, 2}, []Target{{Token: "A", State: Unknown}, {Token: "B", State: Unknown}})
	early := new(Journal).With(j)
	final := *j
	final.Targets = slices.Clone(j.Targets)
	final.Targets[0] = Target{Token: "A", State: Conflict, Conflicts: []int{1}, Digest: v.Digest}
	mappings := []*models.SlotMapping{{Id: 1, GroupId: 1}, {Id: 2, GroupId: 2}}
	final.RetainConflicts(mappings)
	if len(final.Slots) != 2 {
		t.Fatal("未应答的入口需要核对全量")
	}
	final.Targets[1].State = Legacy
	final.RetainConflicts(mappings)
	after := early.With(&final)
	if err := after.Validate(); err != nil || len(after.Pending) != 1 || !slices.Equal(after.Pending[0].Slots, []int{1}) || len(early.Pending[0].Slots) != 2 || len(early.Pending[0].Groups) != 2 {
		t.Fatal(after, err)
	}
}
