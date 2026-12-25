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
