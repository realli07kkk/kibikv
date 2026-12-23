// Copyright 2016 CodisLabs. All Rights Reserved.
// Licensed under the MIT (MIT-LICENSE.txt) license.

package topom

import (
	stdcontext "context"
	"net"
	"reflect"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/utils/assert"
)

func TestSlotState(x *testing.T) {
	t := openTopom(x)
	defer t.Close()

	const sid = 1
	const gid1 = 1
	const gid2 = 2
	const server1 = "server1:port"
	const server2 = "server2:port"

	check := func(confirmed int) {
		ctx, err := t.newContext()
		assert.MustNoError(x, err)
		m, err := ctx.getSlotMapping(sid)
		assert.MustNoError(x, err)
		assert.Must(x, m.Id == sid)
		assert.Must(x, m.GroupId == gid1 && m.Action.TargetId == gid2)

		g1, err := ctx.getGroup(gid1)
		assert.MustNoError(x, err)
		assert.Must(x, ctx.getGroupMaster(gid1) == server1)

		g2, err := ctx.getGroup(gid2)
		assert.MustNoError(x, err)
		assert.Must(x, ctx.getGroupMaster(gid2) == server2)

		ctx.confirmedMasterGroup = confirmed
		slot := ctx.toSlot(x.Context(), m, nil)
		// prepared 始终锁定。finished 只对本次已核实主角色的组解锁。
		locked1 := g1.Promoting.State == models.ActionPrepared || (g1.Promoting.State == models.ActionFinished && confirmed != gid1)
		locked2 := g2.Promoting.State == models.ActionPrepared || (g2.Promoting.State == models.ActionFinished && confirmed != gid2)

		switch m.Action.State {
		case models.ActionPrepared:
			assert.Must(x, slot.Locked == true)
		case models.ActionMigrating:
			switch {
			case locked1:
				assert.Must(x, slot.Locked == true)
			case locked2:
				assert.Must(x, slot.Locked == true)
			default:
				assert.Must(x, slot.Locked == false)
				assert.Must(x, slot.BackendAddr == server2)
				assert.Must(x, slot.MigrateFrom == server1)
			}
		case models.ActionFinished:
			switch {
			case locked2:
				assert.Must(x, slot.Locked == true)
			default:
				assert.Must(x, slot.Locked == false)
				assert.Must(x, slot.BackendAddr == server2)
				assert.Must(x, slot.MigrateFrom == "")
			}
		default:
			switch {
			case locked1:
				assert.Must(x, slot.Locked == true)
			default:
				assert.Must(x, slot.Locked == false)
				assert.Must(x, slot.BackendAddr == server1)
				assert.Must(x, slot.MigrateFrom == "")
			}
		}
	}

	g1 := &models.Group{
		Id: gid1,
		Servers: []*models.GroupServer{
			&models.GroupServer{Addr: server1},
		},
	}
	g2 := &models.Group{
		Id: gid2,
		Servers: []*models.GroupServer{
			&models.GroupServer{Addr: server2},
		},
	}

	m := &models.SlotMapping{Id: sid}
	m.GroupId = gid1
	m.Action.TargetId = gid2

	sstates := []string{
		models.ActionNothing,
		models.ActionPending,
		models.ActionPreparing,
		models.ActionPrepared,
		models.ActionMigrating,
		models.ActionFinished,
	}

	gstates := []string{
		models.ActionNothing,
		models.ActionPreparing,
		models.ActionPrepared,
		models.ActionFinished,
	}

	for _, m.Action.State = range sstates {
		contextUpdateSlotMapping(x, t, m)
		for _, g1.Promoting.State = range gstates {
			contextUpdateGroup(x, t, g1)
			for _, g2.Promoting.State = range gstates {
				contextUpdateGroup(x, t, g2)
				check(0)
				check(gid1)
				check(gid2)
			}
		}
	}
}

// 同一组的多个副本共用下发时限，取消后不能继续解析新地址或返回部分 slot 表。
func TestRouteResolutionHonorsBudget(t *testing.T) {
	v := (&topoSnapshot{group: map[int]*models.Group{1: statsTestGroup(1, "127.0.0.1:6000", "first.invalid:6001", "second.invalid:6002")}}).newContext()
	for _, s := range v.group[1].Servers[1:] {
		s.ReplicaGroup = true
	}
	slots := []*models.SlotMapping{{Id: 1, GroupId: 1}, {Id: 2, GroupId: 1}}
	p := &models.Proxy{AdminAddr: "127.0.0.1:9000"}
	parent, cancel := stdcontext.WithCancel(t.Context())
	defer cancel()
	calls := 0
	v.hosts.lookup = func(budget stdcontext.Context, name string) ([]net.IPAddr, error) {
		calls++
		if end, ok := budget.Deadline(); !ok || time.Until(end) > 50*time.Millisecond {
			t.Fatal("missing address budget")
		}
		if calls == 1 {
			cancel()
			if budget.Err() == nil {
				t.Fatal("lookup outlived parent")
			}
			return nil, budget.Err()
		}
		return []net.IPAddr{{IP: net.ParseIP("::1")}, {IP: net.ParseIP("127.0.0.1")}}, nil
	}
	if out, err := v.toSlotSliceWithin(parent, slots, p); err != stdcontext.Canceled || out != nil || calls != 1 {
		t.Fatalf("got %v %v calls=%d", out, err, calls)
	}
	out, err := v.toSlotSliceWithin(t.Context(), slots, p)
	if err != nil || len(out) != 2 || calls != 3 || len(out[0].ReplicaGroups) != 1 || len(out[0].ReplicaGroups[0]) != 2 {
		t.Fatalf("incomplete after cancellation: %v, calls=%d, err=%v", out, calls, err)
	}
	if got := v.lookupIPAddr(t.Context(), "first.invalid:6001"); !got.Equal(net.IPv4(127, 0, 0, 1)) {
		t.Fatalf("dual-stack host: %s", got)
	}
	if got := v.lookupIPAddr(t.Context(), "[::1]:6001"); !got.Equal(net.IPv6loopback) || calls != 3 {
		t.Fatalf("literal: %s, lookups=%d", got, calls)
	}
}

// 缓存锁不能串行化不同入口的 DNS 或阻挡已知字面量地址。
func TestRouteResolutionReleasesCacheLock(t *testing.T) {
	v := (&topoSnapshot{}).newContext()
	v.hosts.lookup = func(_ stdcontext.Context, _ string) ([]net.IPAddr, error) {
		if !v.hosts.TryLock() {
			t.Fatal("held cache lock while resolving")
		}
		v.hosts.Unlock()
		return []net.IPAddr{{IP: net.IPv6loopback}}, nil
	}
	if got := v.lookupIPAddr(t.Context(), "example.invalid:9000"); !got.Equal(net.IPv6loopback) {
		t.Fatal(got)
	}
}

func TestInterleavedReplicaGroups(t *testing.T) {
	g := &models.Group{Id: 7, Servers: []*models.GroupServer{
		{Addr: "127.0.0.2:6000", DataCenter: "west"},
		{Addr: "[::ffff:127.0.0.1]:6001", DataCenter: "west", ReplicaGroup: true},
		{Addr: "127.0.0.1:6002", DataCenter: "west", ReplicaGroup: true},
		{Addr: "127.0.0.1:6003", DataCenter: "east", ReplicaGroup: true},
		{Addr: "127.0.0.4:6004", DataCenter: "west", ReplicaGroup: true},
	}}
	snap := &topoSnapshot{group: map[int]*models.Group{7: g, 2: {Id: 2, Servers: []*models.GroupServer{{Addr: "127.0.0.1:7000"}}}},
		slots: []*models.SlotMapping{{Id: 98, GroupId: 7}, {Id: 15, GroupId: 2}, {Id: 3, GroupId: 7}, {Id: 1, GroupId: 0}}}
	snap.slots[2].Action.State = models.ActionPending
	p := &models.Proxy{AdminAddr: "127.0.0.1:7777", DataCenter: "west"}
	out := snap.toSlotSlice(p)
	want := [][]string{{g.Servers[1].Addr, g.Servers[2].Addr}, {g.Servers[4].Addr}, {g.Servers[3].Addr}}
	if !reflect.DeepEqual(out[0].ReplicaGroups, want) || !reflect.DeepEqual(out[2].ReplicaGroups, want) ||
		out[1].ReplicaGroups != nil || out[3].ReplicaGroups != nil || out[2].Id != 3 || out[0].Id != 98 {
		t.Fatalf("副本分组、优先级或 slot 号错误 %+v", out)
	}
	out[0].ReplicaGroups[0] = append(out[0].ReplicaGroups[0], "more")
	out[0].ReplicaGroups[2] = append(out[0].ReplicaGroups[2], "added")
	out[0].ReplicaGroups = append(out[0].ReplicaGroups, []string{"new"})
	if !reflect.DeepEqual(out[2].ReplicaGroups, want) || out[0].ReplicaGroups[1][0] != want[1][0] {
		t.Fatal("追加地址覆盖了相邻 slot 或其他优先级")
	}
	if got := snap.toSlotSlice(nil)[0].ReplicaGroups; !reflect.DeepEqual(got, [][]string{{g.Servers[1].Addr, g.Servers[2].Addr, g.Servers[3].Addr, g.Servers[4].Addr}}) {
		t.Fatal("无入口时应保留后端顺序", got)
	}
}

func TestRouteTemplateAcrossBlocks(t *testing.T) {
	group := &models.Group{Id: 3, Servers: []*models.GroupServer{
		{Addr: "127.0.0.1:6200"}, {Addr: "127.0.0.2:6201", ReplicaGroup: true},
		{Addr: "127.0.0.3:6202", ReplicaGroup: true},
	}}
	snap := &topoSnapshot{group: map[int]*models.Group{3: group}}
	for i := range 259 {
		m := &models.SlotMapping{Id: 700 - i, GroupId: 3}
		if i == 127 || i == 256 {
			m.Action.State = models.ActionPreparing
		}
		snap.slots = append(snap.slots, m)
	}
	out := snap.toSlotSlice(nil)
	ctx := snap.newContext()
	for _, i := range []int{0, 126, 127, 128, 129, 255, 256, 258} {
		if want := ctx.toSlot(t.Context(), snap.slots[i], nil); !reflect.DeepEqual(out[i], want) {
			t.Fatalf("块边界 %d 下发内容不一致", i)
		}
	}
	out[128].ReplicaGroups[0][1] = "changed"
	out[258].ReplicaGroups[0] = nil
	for _, i := range []int{0, 129, 255, 257} {
		if !reflect.DeepEqual(out[i], ctx.toSlot(t.Context(), snap.slots[i], nil)) {
			t.Fatalf("slot %d 共享其他 slot 的可写地址", i)
		}
	}
}
