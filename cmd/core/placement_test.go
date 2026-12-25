package main

import "testing"

func TestSharedPlacementRemainingCapacity(t *testing.T) {
	limit := capacity{4, 100, 100, 2}
	used := map[string]capacity{"a": {Clusters: 1, Servers: 40}, "b": {Clusters: 1, Servers: 60}}
	small := placementNeed{"s", capacity{Clusters: 1, Servers: 40}, []string{"a", "b"}, 1}
	big := placementNeed{"l", capacity{Clusters: 1, Servers: 60}, []string{"b", "a"}, 2}
	x := arrange(limit, used, []placementNeed{small, big})
	y := arrange(limit, used, []placementNeed{big, small})
	if x.Version != y.Version || x.Targets["s"] != "b" || x.Targets["l"] != "a" || used["a"].Servers != 40 {
		t.Fatal(x, y)
	}
	small.Nodes = []string{"a"}
	if plan := arrange(limit, used, []placementNeed{small, big}); plan.Version == x.Version || plan.Targets != nil {
		t.Fatal("overcommit", plan)
	}
	big.Charge.Servers = 40
	if plan := arrange(limit, used, []placementNeed{small, big}); plan.Targets["s"] != "a" || plan.Targets["l"] != "b" {
		t.Fatal(plan)
	}
}

func TestSharedPlacementVersion(t *testing.T) {
	charge := capacity{Clusters: 1, Servers: 10}
	b := admissionBudget{limit: capacity{Clusters: 3, Servers: 100, Recoveries: 3}}
	v := b.generation()
	if !b.reserveAt(charge, v) || b.reserveAt(charge, v) {
		t.Fatal("stale plan accepted")
	}
	v = b.generation()
	b.recovered()
	if b.reserveAt(charge, v) {
		t.Fatal("recovery slots changed")
	}
	v = b.generation()
	b.release(charge)
	if b.reserveAt(charge, v) || b.used != (capacity{}) {
		t.Fatal("stale release or leaked budget")
	}
}

func TestSharedPlacementSkipsBusy(t *testing.T) {
	limit := capacity{Clusters: 8, Servers: 8, Proxies: 8, Recoveries: 2}
	used := map[string]capacity{"a": {Clusters: 2, Servers: 6}, "b": {Clusters: 1, Servers: 4}}
	charge := capacity{Clusters: 1, Servers: 3}
	residentList := []resident{{ID: "1", Node: "a", Charge: charge, Busy: true}, {ID: "2", Node: "a", Charge: charge, Mod: 2}, {ID: "3", Node: "b", Charge: capacity{Clusters: 1, Servers: 4}}}
	needs := []placementNeed{{"4", capacity{Clusters: 1, Servers: 5}, []string{"a", "b"}, 1}}
	plan := findRelocation(t.Context(), limit, used, residentList, needs)
	if plan == nil || plan.ID != "2" || plan.Target != "b" {
		t.Fatal(plan)
	}
	residentList[1].Mod++
	next := findRelocation(t.Context(), limit, used, residentList, needs)
	if next == nil || next.Version == plan.Version {
		t.Fatal("lock revision not bound")
	}
}
