package topom

import (
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/balance"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

func balanceFixture(now time.Time) (*topoSnapshot, *TrafficView) {
	snap := &topoSnapshot{proxy: map[string]*models.Proxy{"p": {Token: "p"}}, group: map[int]*models.Group{1: {Id: 1, Servers: []*models.GroupServer{{Addr: "a"}}}, 2: {Id: 2, Servers: []*models.GroupServer{{Addr: "b"}}}}}
	for i := range MaxSlotNum {
		g := 1
		if i >= 700 {
			g = 2
		}
		snap.slots = append(snap.slots, &models.SlotMapping{Id: i, GroupId: g})
	}
	v := &proxy.TrafficSnapshot{CaptureID: "test", TrafficPolicy: proxy.TrafficPolicy{SampleEvery: 10}, StartMS: now.Add(-30 * time.Second).UnixMilli(), EndMS: now.UnixMilli(), Active: true}
	for i := range 5 {
		v.Slots = append(v.Slots, proxy.TrafficSlot{ID: i, Group: 1, TrafficCount: proxy.TrafficCount{Reads: 30, Output: 600}})
	}
	v.Totals.UnassignedInput = 150
	return snap, mergeTraffic(snap, map[string]*proxy.TrafficSnapshot{"p": v}, 60, "test")
}
func TestBalanceCoverage(t *testing.T) {
	now := time.Now()
	snap, traffic := balanceFixture(now)
	o := balance.Options{Mode: balance.QPS, Limit: 2}
	p, e := planTraffic(snap, traffic, o, now, new(balanceData))
	if e != nil || p.Plan == nil || len(p.Plan.Moves) != 2 || p.Plan.Groups[0].Before.QPS != 5 || p.Plan.Groups[0].After.QPS != 3 || p.Unassigned != 5 {
		t.Fatal(p, e)
	}
	traffic.Slots[0].Reads = 1000
	traffic.Keys = []HotKeyView{{TrafficKey: proxy.TrafficKey{Slot: 0, TrafficCount: proxy.TrafficCount{Reads: 55}}}}
	if v, e := planTraffic(snap, traffic, o, now, new(balanceData)); e != nil || v.HotKeySlot == nil || *v.HotKeySlot != 0 {
		t.Fatal(v, e)
	}
	for _, alter := range []func(*TrafficView){
		func(v *TrafficView) { v.Comparable = false }, func(v *TrafficView) { v.Active = 0 }, func(v *TrafficView) { v.Topology = "bad" },
		func(v *TrafficView) { v.StartMS = v.EndMS - 100 }, func(v *TrafficView) { v.EndMS -= 9000 }, func(v *TrafficView) { v.Slots = slices.Clone(v.Slots); v.Slots[0].Unstable = true },
	} {
		v := *traffic
		alter(&v)
		if p, e := planTraffic(snap, &v, o, now, new(balanceData)); e != nil || p.Plan != nil {
			t.Fatal("unsafe preview", p, e)
		}
	}
	snap.group[2].PitrJobID = "test"
	if v, e := planTraffic(snap, traffic, o, now, new(balanceData)); e != nil || v.Status != "topology" {
		t.Fatal(v, e)
	}
}
func TestBalanceAPI(t *testing.T) {
	s := openTopom(t)
	defer s.Close()
	snap, _ := balanceFixture(time.Now())
	s.topo.Store(snap)
	api := newApiClient(s)
	path := api.encodeURL("/api/topom/monitor/balance/%s", api.xauth) + "?mode=weighted&limit=7&weights=1:2,2:1"
	var v balancePreview
	if e := rpc.ApiGetJson(path, nil); e != nil {
		t.Fatal(e)
	}
	if e := rpc.ApiGetJson(path, &v); e != nil || v.Status != "ready" || len(v.Plan.Moves) != 7 || v.Plan.Moves[0].To != 2 {
		t.Fatal(v, e)
	}
	for _, m := range snap.slots {
		if m.Action.State != models.ActionNothing {
			t.Fatal("preview modified slots")
		}
	}
	for _, raw := range []string{"limit=65", "limit=1&limit=2", "mode=unknown", "weights=1:2,1:3", "weights=2:0", "weights=bad", "unknown=1"} {
		q, _ := url.ParseQuery(raw)
		if _, e := parseBalance(q); e == nil {
			t.Fatal(raw)
		}
	}
}
