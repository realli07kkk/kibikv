package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/models/etcd"
)

const (
	placementBudget      = 10000
	admissionSteps       = 100000
	placementOK          = "feasible"
	placementFull        = "insufficient_capacity"
	placementLimit       = "search_exhausted"
	placementBusy        = "recovery_busy"
	placementStale       = "stale_snapshot"
	placementUnavailable = "candidate_unavailable"
)

// 探针仅影响竞选顺序。失败表示本节点未确认对方就绪，不是撤销对方租约的依据。
type candidateSample struct {
	at    time.Time
	ready map[string]bool
}
type candidateCache struct {
	mu     sync.Mutex
	sample candidateSample
}

func (c *clusterElection) candidateStatus() map[string]bool {
	n := c.n
	cache := &n.peers
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if time.Since(cache.sample.at) < time.Second {
		return cache.sample.ready
	}
	ctx, cancel := context.WithTimeout(c.ctx, 350*time.Millisecond)
	defer cancel()
	ready := map[string]bool{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for node, addr := range c.plan.Nodes {
		wg.Go(func() {
			ok := n.routing.Load()
			if node != n.manifest.NodeID {
				scheme := "http://"
				if n.tls != nil {
					scheme = "https://"
				}
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, scheme+addr+"/health/ready", nil)
				ok = false
				if err == nil {
					if resp, err := c.transport.RoundTrip(req); err == nil {
						ok = resp.StatusCode == http.StatusOK
						resp.Body.Close()
					}
				}
			}
			mu.Lock()
			ready[node] = ok
			mu.Unlock()
		})
	}
	wg.Wait()
	cache.sample = candidateSample{at: time.Now(), ready: ready}
	return ready
}

type placementNeed struct {
	ID       string
	Charge   capacity
	Nodes    []string
	Revision int64
}

type placementResult struct {
	Version string
	Targets map[string]string
}

// 现任者占用不动。优先可选位置少、需求大的集群。输入版本包括目录、维护范围与实占预算。
func arrange(limit capacity, used map[string]capacity, waiting []placementNeed) placementResult {
	loads := maps.Clone(used)
	needs := slices.Clone(waiting)
	for i := range needs {
		need := &needs[i]
		need.Nodes = slices.DeleteFunc(slices.Clone(need.Nodes), func(node string) bool {
			load, ok := loads[node]
			return !ok || !load.fits(need.Charge, limit)
		})
		slices.Sort(need.Nodes)
	}
	slices.SortFunc(needs, func(a, b placementNeed) int {
		if d := len(a.Nodes) - len(b.Nodes); d != 0 {
			return d
		}
		if d := b.Charge.Servers + b.Charge.Proxies - a.Charge.Servers - a.Charge.Proxies; d != 0 {
			return d
		}
		return compareName(a.ID, b.ID)
	})
	raw, _ := json.Marshal([]any{limit, loads, needs})
	result := placementResult{Version: fmt.Sprintf("%x", sha256.Sum256(raw)), Targets: map[string]string{}}
	attempts := 0
	var place func(int) bool
	place = func(i int) bool {
		if i == len(needs) {
			return true
		}
		attempts++
		if attempts > 10000 {
			return false
		}
		need := needs[i]
		nodes := slices.Clone(need.Nodes)
		slices.SortStableFunc(nodes, func(a, b string) int { return loads[a].Clusters - loads[b].Clusters })
		for _, node := range nodes {
			prev := loads[node]
			if !prev.fits(need.Charge, limit) {
				continue
			}
			next := prev
			next.add(need.Charge, 1)
			loads[node] = next
			if place(i + 1) {
				result.Targets[need.ID] = node
				return true
			}
			loads[node] = prev
		}
		return false
	}
	if !place(0) {
		result.Targets = nil
	}
	return result
}

func (c *clusterElection) runtimePlacement() placementResult {
	n := c.n
	alive := c.candidateStatus()
	used := make(map[string]capacity)
	for node, ok := range alive {
		if ok {
			used[node] = capacity{}
		}
	}
	var pending []placementNeed
	for _, rt := range n.routes() {
		rt.mu.RLock()
		ctrl := rt.election
		rt.mu.RUnlock()
		if ctrl == nil {
			continue
		}
		var node, paused string
		if v := ctrl.observed.Load(); v != nil {
			node, paused = v.Term.NodeID, v.Maintenance
		}
		if current := ctrl.current.Load(); current != nil {
			node = n.manifest.NodeID
		}
		if node != "" {
			if value, ok := used[node]; ok {
				value.add(ctrl.charge, 1)
				used[node] = value
			}
			continue
		}
		need := placementNeed{ID: ctrl.plan.ID, Charge: ctrl.charge, Revision: ctrl.control.DirectoryRevision()}
		for candidate := range used {
			if candidate != paused && ctrl.plan.Nodes[candidate] != "" {
				need.Nodes = append(need.Nodes, candidate)
			}
		}
		pending = append(pending, need)
	}
	return arrange(n.manifest.Capacity, used, pending)
}

// 同时只重新安置一个已就绪的 Master，不能靠先腾空多个节点制造接管空间。
type resident struct {
	ID           string
	Node         string
	Epoch        int64
	Mod          int64
	Busy         bool
	WorkRevision int64
	Revision     int64
	Charge       capacity
}
type relocationPlan struct {
	resident
	Target  string
	Version string
	guards  []etcd.PlacementGuard
}

func findRelocation(ctx context.Context, limit capacity, used map[string]capacity, active []resident, pending []placementNeed) *relocationPlan {
	if len(pending) == 0 || len(active) == 0 || arrange(limit, used, pending).Targets != nil {
		return nil
	}
	// 先迁出负担较小的实例。在开始交回之前，目的地必须能独立承担整个实例。
	active = slices.Clone(active)
	slices.SortFunc(active, func(a, b resident) int {
		if d := a.Charge.Servers + a.Charge.Proxies - b.Charge.Servers - b.Charge.Proxies; d != 0 {
			return d
		}
		return compareName(a.ID, b.ID)
	})
	nodes := slices.Sorted(maps.Keys(used))
	for _, r := range active {
		if r.Busy {
			continue
		}
		for _, target := range nodes {
			if ctx.Err() != nil {
				return nil
			}
			if r.Node == target || !used[target].fits(r.Charge, limit) {
				continue
			}
			after := maps.Clone(used)
			from, to := after[r.Node], after[target]
			from.add(r.Charge, -1)
			to.add(r.Charge, 1)
			after[r.Node], after[target] = from, to
			next := arrange(limit, after, pending)
			if next.Targets != nil {
				data, _ := json.Marshal([]any{active, next.Version, r.ID, target})
				return &relocationPlan{resident: r, Target: target, Version: fmt.Sprintf("%x", sha256.Sum256(data))}
			}
		}
	}
	return nil
}

// 观察缓存仅用于触发重新核对。只有两端在各自权限下完整重读所有集群且计划相同才交回。
func (c *clusterElection) checkedRelocation(parent context.Context) *relocationPlan {
	n := c.n
	if !n.manifest.RebalanceMasters || !n.routing.Load() || n.catalog.pending.Load() != 0 {
		return nil
	}
	ctx, stop := context.WithTimeout(parent, min(time.Second, c.plan.Interval()/2))
	defer stop()
	used := map[string]capacity{}
	for id, ok := range c.candidateStatus() {
		if ok {
			used[id] = capacity{}
		}
	}
	var active []resident
	var guards []etcd.PlacementGuard
	var pending []placementNeed
	for _, rt := range n.routes() {
		rt.mu.RLock()
		ctrl := rt.election
		rt.mu.RUnlock()
		if ctrl == nil {
			if rt.spec.Mode == models.ManagedLease {
				return nil
			}
			continue
		}
		v, err := ctrl.control.Observe(ctx)
		if err != nil || v.Maintenance != "" || !maps.Equal(c.plan.Nodes, ctrl.plan.Nodes) {
			return nil
		}
		guard, err := ctrl.control.PlacementGuard(ctx, v)
		if err != nil {
			return nil
		}
		guards = append(guards, guard)
		if v.Term.Epoch == 0 {
			pending = append(pending, placementNeed{ctrl.plan.ID, ctrl.charge, slices.Sorted(maps.Keys(used)), ctrl.control.DirectoryRevision()})
			continue
		}
		load, live := used[v.Term.NodeID]
		if !live || v.Term.Phase != models.Ready {
			return nil
		}
		load.add(ctrl.charge, 1)
		used[v.Term.NodeID] = load
		active = append(active, resident{ID: ctrl.plan.ID, Node: v.Term.NodeID, Epoch: v.Term.Epoch, Mod: v.Term.Mod, Revision: ctrl.control.DirectoryRevision(), Charge: ctrl.charge, Busy: guard.Busy, WorkRevision: guard.WorkRevision})
	}
	plan := findRelocation(ctx, n.manifest.Capacity, used, active, pending)
	if plan == nil || ctx.Err() != nil {
		return nil
	}
	plan.guards = guards
	return plan
}

func (c *clusterElection) tryRelocation(v etcd.LeadershipView) bool {
	n := c.n
	if !n.manifest.RebalanceMasters || v.Term.Phase != models.Ready || v.Maintenance != "" || !n.routing.Load() {
		return false
	}
	blocked := false
	for _, rt := range n.routes() {
		rt.mu.RLock()
		other := rt.election
		rt.mu.RUnlock()
		if other != nil && other.status.Load() == "capacity_exhausted" {
			blocked = true
			break
		}
	}
	if !blocked || !n.rebalancing.CompareAndSwap(false, true) {
		return false
	}
	claimed := true
	defer func() {
		if claimed {
			n.rebalancing.Store(false)
		}
	}()
	version := n.budget.generation()
	plan := c.checkedRelocation(c.ctx)
	if plan == nil || plan.ID != c.plan.ID || plan.Target != n.manifest.NodeID || plan.Epoch != v.Term.Epoch || plan.Mod != v.Term.Mod || plan.Node != v.Term.NodeID {
		return false
	}
	probe, stop := context.WithTimeout(c.ctx, c.plan.Interval())
	fresh, err := c.data.Observe(probe)
	stop()
	if err != nil || fresh.Term != v.Term || !n.budget.reserveAt(c.charge, version) {
		return false
	}
	c.status.Store("reserving_capacity")
	var start time.Time
	accepted, err := c.control.Relocate(c.ctx, v.Term, n.manifest.NodeID, n.boot, plan.Version, func() {
		start = time.Now()
		c.attempts.Add(1)
		c.status.Store("candidate")
	})
	if err != nil {
		if !start.IsZero() {
			c.failed.Observe(time.Since(start))
		}
		n.budget.recovered()
		n.budget.release(c.charge)
		c.status.Store("follower")
		return false
	}
	claimed = false
	n.rebalancing.Store(false)
	c.runTenure(accepted, start)
	return true
}

// 只允许在持有管理串行许可、目标已准入且本轮快照完整时交回。状态不明时停止发令。
func (t *tenure) tryReleaseCapacity(ctx context.Context, v *etcd.LeadershipView, s *etcd.Snapshot) bool {
	c := t.controller
	if !c.n.manifest.RebalanceMasters || v.Term.Phase != models.Ready || !t.ready() {
		return false
	}
	r, err := s.Relocation()
	if err != nil || r == nil || snapBlocked(s, v.Term) {
		return false
	}
	plan := c.checkedRelocation(ctx)
	if plan == nil || plan.ID != v.Term.ID || plan.Epoch != v.Term.Epoch || plan.Mod != v.Term.Mod || plan.Node != v.Term.NodeID || plan.Target != r.Target || plan.Version != r.Version {
		return false
	}
	err = c.data.ReleaseTo(ctx, v.Term, s, *r, plan.Version, t.ready, plan.guards...)
	if err == nil {
		t.cancel(fmt.Errorf("capacity_relocation"))
		return true
	}
	if err == models.ErrResultUnknown || err == etcd.ErrNotLeader {
		t.cancel(err)
		return true
	}
	return false
}
