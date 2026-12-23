package topom

import (
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
)

// 完整路由表包含同机、同机房和跨机房副本，还包含待迁移、迁移中和切主锁。
func TestRouteTableForProxy(t *testing.T) {
	snap := &topoSnapshot{group: make(map[int]*models.Group), forwardMethod: models.ForwardSemiAsync}
	for id := 1; id <= 8; id++ {
		g := &models.Group{Id: id}
		g.Master = g.Master.Election(int64(id))
		for i, host := range []string{"10.1.0.1", "10.1.0.2", "10.1.0.3", "10.2.0.1"} {
			dc := "west"
			if i == 3 {
				dc = "east"
			}
			g.Servers = append(g.Servers, &models.GroupServer{Addr: fmt.Sprintf("%s:%d", host, 6000+id), DataCenter: dc, ReplicaGroup: i != 0})
		}
		snap.group[id] = g
	}
	snap.group[8].Promoting.State = models.ActionPrepared
	for i := range MaxSlotNum {
		snap.slots = append(snap.slots, &models.SlotMapping{Id: i, GroupId: i/128 + 1})
	}
	for i, state := range []string{models.ActionPending, models.ActionPreparing, models.ActionPrepared, models.ActionMigrating, models.ActionFinished} {
		snap.slots[i].Action.State, snap.slots[i].Action.TargetId = state, 2
	}
	p := &models.Proxy{AdminAddr: "10.1.0.2:7777", DataCenter: "west"}
	start := time.Now()
	out := snap.toSlotSlice(p)
	elapsed := time.Since(start)
	if len(out) != MaxSlotNum {
		t.Fatal("slot 表不完整")
	}
	v := snap.newContext()
	for i, m := range snap.slots {
		if want := v.toSlot(t.Context(), m, p); !reflect.DeepEqual(out[i], want) {
			t.Fatalf("slot %d，得到 %+v，预期 %+v", i, out[i], want)
		}
	}
	// 即使同组也不允许修改其他 slot 的下发版本、优先级或地址。
	out[5].DispatchSeq = 3
	out[5].ReplicaGroups[0][0] = "changed"
	out[5].ReplicaGroups[1] = nil
	if !reflect.DeepEqual(out[6], v.toSlot(t.Context(), snap.slots[6], p)) {
		t.Fatal("slot 共用了可写存储")
	}
	east := &models.Proxy{AdminAddr: "10.2.0.1:7777", DataCenter: "east"}
	if got := snap.toSlotSlice(east)[6]; !reflect.DeepEqual(got, v.toSlot(t.Context(), snap.slots[6], east)) {
		t.Fatal("复用了另一入口的副本优先级")
	}
	allocs := testing.AllocsPerRun(1, func() { out = snap.toSlotSlice(p) })
	t.Logf("route slots=%d elapsed_ns=%d allocations=%.0f", len(out), elapsed.Nanoseconds(), allocs)
	t.Run("candidateCost", func(t *testing.T) {
		if allocs > 250 {
			t.Errorf("路由分配次数应随组数增长，实际 %.0f 次", allocs)
		}
	})
}
