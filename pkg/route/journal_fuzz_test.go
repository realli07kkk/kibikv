package route

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/realli07kkk/kibikv/pkg/models"
)

// 两字节表示一次下发的 slot 集合和回执。用逐 slot 模型独立记录最后一次未确认的序号。
// 每次都重新解码，模拟 Dashboard 在写完意图或结果后重启。
func FuzzJournalTransitions(f *testing.F) {
	f.Add([]byte{7, 0, 6, 1, 2, 2, 1, 3})
	f.Add([]byte{255, 4, 3, 0, 255, 2, 1, 1})
	f.Add([]byte{1, 1, 3, 3, 7, 4, 255, 1, 255, 3})
	f.Fuzz(func(t *testing.T, steps []byte) {
		var j *Journal
		var wanted [8]int64
		var revision, last int64
		for i := 0; i+1 < min(len(steps), 64); i += 2 {
			mask := steps[i]
			if mask == 0 {
				continue
			}
			var slots []*models.Slot
			for id := range wanted {
				if mask&(1<<id) != 0 {
					slots = append(slots, &models.Slot{Id: id, BackendAddrGroupId: id + 1, BackendAddr: "m"})
				}
			}
			seq := int64(i/2 + 1)
			d := NewDispatch(1, seq, 1, slots, []int{1, 2, 3, 4, 5, 6, 7, 8}, []Target{{Token: "p", State: Unknown}})
			apply := func(op *Dispatch, complete bool) {
				t.Helper()
				before, _ := json.Marshal(j)
				next := j.With(op)
				after, _ := json.Marshal(j)
				if !slices.Equal(before, after) {
					t.Fatal("覆盖新批次时改写旧视图")
				}
				revision++
				if complete {
					last = seq
				}
				for _, slot := range slots {
					wanted[slot.Id] = seq
					if complete {
						wanted[slot.Id] = 0
					}
				}
				data, err := json.Marshal(next)
				if err != nil {
					t.Fatal(err)
				}
				j = nil
				if err = json.Unmarshal(data, &j); err != nil {
					t.Fatal(err)
				}
				if err = j.Validate(); err != nil {
					t.Fatal(err)
				}
				var got [8]int64
				for _, p := range j.Pending {
					for _, id := range p.Slots {
						got[id] = p.Seq
					}
				}
				if got != wanted || j.Revision != revision || (last == 0) != (j.Last == nil) || j.Last != nil && j.Last.Seq != last {
					t.Fatalf("轮次 %d，待核对 %v，预期 %v，最后成功 %d，日志 %s", seq, got, wanted, last, data)
				}
			}
			apply(d, false)
			state := [...]string{Unknown, NotSent, Legacy, Confirmed, Conflict}[steps[i+1]%5]
			if state == Unknown {
				continue
			}
			reply := *d
			target := Target{Token: "p", State: state}
			if state == Conflict || state == Confirmed {
				target.Digest = strings.Repeat("a", 64)
			}
			if state == Conflict {
				target.Conflicts = []int{slots[0].BackendAddrGroupId}
			}
			reply.Targets = []Target{target}
			apply(&reply, state == Confirmed || state == Legacy)
		}
	})
}
