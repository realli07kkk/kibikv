package main

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/models/etcd"
)

func TestSharedPlacementSkewedSpareSlots(t *testing.T) {
	limit := capacity{Clusters: 10, Servers: 19, Proxies: 1}
	used := map[string]capacity{"a": {Clusters: 1, Servers: 10}, "b": {Clusters: 1, Servers: 1}}
	var needs []placementNeed
	for servers := 1; servers <= 2; servers++ {
		for i := 0; i < 9; i++ {
			needs = append(needs, placementNeed{ID: fmt.Sprintf("%d-%d", servers, i), Charge: capacity{Clusters: 1, Servers: servers}, Nodes: []string{"b", "a"}})
		}
	}
	result := arrange(limit, used, needs)
	if len(result.Targets) != len(needs) {
		t.Fatalf("feasible placement lost: %+v", result)
	}
	for _, need := range needs {
		if result.Targets[need.ID] != []string{"", "a", "b"}[need.Charge.Servers] {
			t.Fatal(result.Targets)
		}
	}
	slices.Reverse(needs)
	for i := range needs {
		slices.Reverse(needs[i].Nodes)
	}
	if other := arrange(limit, used, needs); other.Version != result.Version || !maps.Equal(other.Targets, result.Targets) {
		t.Fatal("unstable placement version")
	}
}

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

func TestSharedPlacementBoundsAndReservations(t *testing.T) {
	limit := capacity{Clusters: 4, Servers: 4, Proxies: 4, Recoveries: 1}
	b := admissionBudget{limit: limit}
	charge := capacity{Clusters: 1, Servers: 1}
	if b.reserveReason(charge, 0) != placementOK || b.reserveReason(charge, 0) != placementStale || b.reserveReason(charge, 1) != placementBusy {
		t.Fatal("failed to distinguish stale and busy reservations")
	}
	b.recovered()
	if b.reserveReason(capacity{Clusters: 1, Servers: 4}, b.generation()) != placementFull || b.reserveReason(charge, b.generation()) != placementOK {
		t.Fatal("permanent capacity or releasing a recovery slot")
	}
	loads := map[string]capacity{"a": {Clusters: 1, Servers: 1}, "b": {}}
	active := []resident{{ID: "active", Charge: charge, Node: "a"}}
	wait := []placementNeed{{"x", charge, []string{"a", "b"}, 1}, {"y", charge, []string{"a", "b"}, 2}}
	if x := planPlacement(t.Context(), limit, loads, wait, 1); x.Reason != placementLimit || x.Steps != 1 || x.Targets != nil {
		t.Fatal(x)
	}
	if x := findRelocationWithBudget(t.Context(), limit, loads, active, wait, 1); x != nil {
		t.Fatal("moved after incomplete search")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if x := planPlacement(ctx, limit, loads, wait, 10); x.Reason != placementStale || x.Targets != nil {
		t.Fatal(x)
	}
	if x := planPlacement(t.Context(), limit, loads, wait, 2); x.Reason != placementOK || x.Steps != 2 {
		t.Fatal(x)
	}
}

// 直接枚举每种分配并在叶子检查约束，不复用被测的排序、剪枝和容量比较。
func TestSharedPlacementMatchesEnumeration(t *testing.T) {
	limit := capacity{Clusters: 3, Servers: 4, Proxies: 4}
	before := map[string]capacity{"a": {Clusters: 1, Servers: 1, Proxies: 2}, "b": {Clusters: 1, Servers: 1, Proxies: 2}}
	choices := [][]string{{"a", "b"}, {"a"}, {"b"}}
	check := func(needs []placementNeed) bool {
		for mask := 0; mask < 1<<len(needs); mask++ {
			a, b := before["a"], before["b"]
			ok := true
			for i, x := range needs {
				node, target := "a", &a
				if mask&(1<<i) != 0 {
					node, target = "b", &b
				}
				if !slices.Contains(x.Nodes, node) {
					ok = false
					break
				}
				target.Clusters++
				target.Servers += x.Charge.Servers
				target.Proxies += x.Charge.Proxies
			}
			if ok && a.Clusters <= 3 && b.Clusters <= 3 && a.Servers <= 4 && b.Servers <= 4 && a.Proxies <= 4 && b.Proxies <= 4 {
				return true
			}
		}
		return false
	}
	costs := []capacity{{Clusters: 1}, {Clusters: 1, Servers: 2}, {Clusters: 1, Proxies: 2}, {Clusters: 1, Servers: 1, Proxies: 1}}
	var visit func([]placementNeed)
	visit = func(needs []placementNeed) {
		if len(needs) < 3 {
			for _, cost := range costs {
				for _, nodes := range choices {
					visit(append(needs, placementNeed{ID: fmt.Sprint(len(needs)), Charge: cost, Nodes: nodes}))
				}
			}
			return
		}
		x := arrange(limit, before, needs)
		if expected := check(needs); (x.Reason == placementOK) != expected || !expected && (x.Reason != placementFull || x.Targets != nil) {
			t.Fatalf("needs=%+v expected feasible=%v got=%+v", needs, expected, x)
		}
		if x.Reason == placementOK {
			forced := slices.Clone(needs)
			for i, n := range needs {
				if !slices.Contains(n.Nodes, x.Targets[n.ID]) {
					t.Fatal("forbidden target", x.Targets)
				}
				forced[i].Nodes = []string{x.Targets[n.ID]}
			}
			if !check(forced) {
				t.Fatal("exceeded budget", x.Targets)
			}
		}
	}
	visit(nil)
}

func TestSharedPlacementOneCalculationPerInput(t *testing.T) {
	var p placementCache
	nodes := map[string]string{"a": "a:1", "b": "b:1"}
	evidence := candidateSample{"a": candidateObservation(candidateEvidence{}, 200, true, time.Now()), "b": candidateObservation(candidateEvidence{}, 200, true, time.Now())}
	limit := capacity{Clusters: 1, Servers: 8}
	used := map[string]capacity{"a": {}, "b": {}}
	needs := []placementNeed{{"one", capacity{Clusters: 1, Servers: 5}, []string{"a", "b"}, 3}, {"two", capacity{Clusters: 1, Servers: 4}, []string{"b", "a"}, 4}}
	calculate := func(revision uint64) placementResult {
		return p.lookup(t.Context(), limit, used, needs, revision, evidence, nodes)
	}
	// 对照不经缓存的三次独立求解，核对每一项目标、原因和搜索量。
	var direct [3]placementResult
	for i := range direct {
		direct[i] = arrange(limit, used, needs)
	}
	reference := direct[0]
	var wg sync.WaitGroup
	for i := range direct {
		wg.Go(func() {
			got := calculate(1)
			if !maps.Equal(got.Targets, direct[i].Targets) || got.Reason != direct[i].Reason || got.Steps != direct[i].Steps {
				t.Error(got)
			}
		})
	}
	wg.Wait()
	if p.hits.Load() != 2 || p.counts[0].Load() != 1 || p.last.Steps != reference.Steps {
		t.Fatal("repeated placement")
	}
	t.Logf("同输入试排 %d 次，复用后求解 %d 次、命中 %d 次，单次展开 %d 步", len(direct), p.counts[0].Load(), p.hits.Load(), reference.Steps)
	first := calculate(1)
	needs[0].Nodes = []string{"b"}
	second := calculate(1)
	if first.Version == second.Version || second.Targets["one"] != "b" || second.Version == calculate(2).Version {
		t.Fatal("stale maintenance or budget")
	}
	needs[1].Nodes = []string{"b"}
	if got := calculate(2); got.Reason != placementFull {
		t.Fatal(got)
	}
	delete(evidence, "a")
	if got := calculate(2); got.Reason != placementUnavailable || got.Targets != nil {
		t.Fatal("incomplete probe was treated as final", got)
	}
}

// 与 etcd 的 lost-response 子项合用，覆盖客户端收到交回错误后的同步撤销。
func TestSharedPlacementReleaseUnknown(t *testing.T) {
	for _, result := range []error{nil, models.ErrResultUnknown, fmt.Errorf("release: %w", models.ErrResultUnknown), etcd.ErrNotLeader} {
		c := &clusterElection{n: &CoreNode{}, plan: models.ControlPlan{TTL: 10, Deadline: 4, Retry: 1}}
		owner := &tenure{controller: c, gate: make(chan struct{}, 1), born: time.Now()}
		owner.ctx, owner.cancel = context.WithCancelCause(t.Context())
		owner.view.Store(&etcd.LeadershipView{Term: models.Term{Leadership: models.Leadership{Phase: models.Ready}}})
		owner.blocker.Store("")
		owner.leaseOK.Store(true)
		owner.kvOK.Store(true)
		owner.progress()
		if !owner.ready() || owner.finishCapacityRelease(etcd.ErrConflict) || !owner.ready() {
			t.Fatal("invalid baseline or confirmed conflict demoted leader")
		}
		if !owner.finishCapacityRelease(result) || owner.valid() || owner.enter(t.Context()) {
			t.Fatal("stale term re-entered after release", result)
		}
		sends := 0
		for range 3 {
			owner.progress()
			if owner.ready() {
				sends++
			}
		}
		if sends != 0 {
			t.Fatal("sent work after uncertain release")
		}
	}
}
