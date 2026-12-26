package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/models/etcd"
)

type placementNeed struct {
	ID       string
	Charge   capacity
	Nodes    []string
	Revision int64
}

type placementResult struct {
	Version string
	Targets map[string]string
	Reason  string
	Steps   int
}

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

// 现任者占用不动。优先可选位置少、需求大的集群。输入版本包括目录、维护范围与实占预算。
func arrange(limit capacity, used map[string]capacity, waiting []placementNeed) placementResult {
	return planPlacement(context.Background(), limit, used, waiting, placementBudget)
}

// 两种试排共享同一套判定。只有遍历完所有可能分支，才能把失败用于迁出。
func planPlacement(ctx context.Context, limit capacity, used map[string]capacity, waiting []placementNeed, budget int) placementResult {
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
	// 按剩余任务预先计算必要条件，不能只比较总名额。只在所有候选集合
	// 均相同时跳过负载相同的对称节点，避免把有特定约束的分支一起剪掉。
	suffix := make([]placementBound, len(needs)+1)
	symmetric := true
	for i := len(needs) - 1; i >= 0; i-- {
		x := needs[i].Charge
		b := suffix[i+1]
		if i == len(needs)-1 {
			b.minServers, b.minProxies = x.Servers, x.Proxies
		}
		b.minServers = min(b.minServers, x.Servers)
		b.minProxies = min(b.minProxies, x.Proxies)
		b.total.add(x, 1)
		suffix[i] = b
		symmetric = symmetric && slices.Equal(needs[0].Nodes, needs[i].Nodes)
	}
	var place func(int) string
	place = func(i int) string {
		if ctx.Err() != nil {
			return placementStale
		}
		if i == len(needs) {
			return placementOK
		}
		if result.Steps >= budget {
			return placementLimit
		}
		result.Steps++
		if !suffix[i].possible(limit, loads, len(needs)-i) {
			return placementFull
		}
		need := needs[i]
		nodes := slices.Clone(need.Nodes)
		slices.SortStableFunc(nodes, func(a, b string) int { return loads[a].Clusters - loads[b].Clusters })
		seen := map[capacity]bool{}
		for _, node := range nodes {
			prev := loads[node]
			if !prev.fits(need.Charge, limit) || symmetric && seen[prev] {
				continue
			}
			if symmetric {
				seen[prev] = true
			}
			next := prev
			next.add(need.Charge, 1)
			loads[node] = next
			reason := place(i + 1)
			loads[node] = prev
			switch reason {
			case placementOK:
				result.Targets[need.ID] = node
				return placementOK
			case placementFull:
				continue
			default:
				return reason
			}
		}
		return placementFull
	}
	result.Reason = place(0)
	if result.Reason != placementOK {
		result.Targets = nil
	}
	return result
}

type placementBound struct {
	total                  capacity
	minServers, minProxies int
}

func (b placementBound) possible(limit capacity, loads map[string]capacity, count int) bool {
	need := b.total
	for _, load := range loads {
		// 每个待接管集群固定占一个集群名额。最小需求为零的维度不能用来推算个数。
		slots := max(0, limit.Clusters-load.Clusters)
		servers := max(0, limit.Servers-load.Servers)
		proxies := max(0, limit.Proxies-load.Proxies)
		need.Clusters -= min(need.Clusters, slots)
		need.Servers -= min(need.Servers, servers)
		need.Proxies -= min(need.Proxies, proxies)
		if b.minServers > 0 {
			slots = min(slots, servers/b.minServers)
		}
		if b.minProxies > 0 {
			slots = min(slots, proxies/b.minProxies)
		}
		count -= min(count, slots)
	}
	return count == 0 && need.Clusters == 0 && need.Servers == 0 && need.Proxies == 0
}

func (c *clusterElection) runtimePlacement() placementResult {
	n := c.n
	evidence := c.probeCandidates(c.ctx, false)
	alive := evidence.readyAt(time.Now())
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
	result := n.plans.lookup(c.ctx, n.manifest.Capacity, used, pending, n.budget.generation(), evidence, c.plan.Nodes)
	return result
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
	Target     string
	TargetBoot string
	Version    string
	guards     []etcd.PlacementGuard
}

func findRelocation(ctx context.Context, limit capacity, used map[string]capacity, active []resident, pending []placementNeed) *relocationPlan {
	return findRelocationWithBudget(ctx, limit, used, active, pending, placementBudget)
}
func findRelocationWithBudget(ctx context.Context, limit capacity, used map[string]capacity, active []resident, pending []placementNeed, budget int) *relocationPlan {
	if len(pending) == 0 || len(active) == 0 || planPlacement(ctx, limit, used, pending, budget).Reason != placementFull {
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
			next := planPlacement(ctx, limit, after, pending, budget)
			if next.Reason == placementLimit || ctx.Err() != nil {
				return nil
			}
			if next.Targets != nil {
				data, _ := json.Marshal([]any{"placement-v2", active, next.Version, r.ID, target})
				return &relocationPlan{resident: r, Target: target, Version: fmt.Sprintf("%x", sha256.Sum256(data))}
			}
		}
	}
	return nil
}

// 已发布目录和当前线性一致读都要完整。两端都停留在同一个旧集合并不构成证明。
func (n *CoreNode) placementComplete(view catalogRoutes, entries []etcd.CatalogEntry) bool {
	if view.revision <= 0 || len(view.pending) != 0 || view.proof != catalogProof(entries) {
		return false
	}
	base := n.manifest.placement(clusterSpec{})
	count := 0
	for _, e := range entries {
		if e.Placement == nil || e.Placement.Pool != base.Pool {
			continue
		}
		rt := view.loaded[e.Name]
		if !e.Active || rt == nil || !rt.spec.dynamic || rt.spec.ClusterIdentity != e.ClusterIdentity || rt.spec.revision != e.Revision || n.manifest.placement(rt.spec) != *e.Placement {
			return false
		}
		count++
	}
	for _, rt := range view.loaded {
		if rt.spec.dynamic {
			count--
		}
	}
	return count == 0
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
	evidence := c.probeCandidates(ctx, true)
	if !evidence.canRelocate(c.plan.Nodes, time.Now()) {
		c.rejected.candidate.Add(1)
		return nil
	}
	for id, ok := range evidence.readyAt(time.Now()) {
		if ok {
			used[id] = capacity{}
		}
	}
	var active []resident
	var guards []etcd.PlacementGuard
	view := n.routeView()
	if n.catalog.client != nil {
		entries, rev, guard, err := n.catalog.client.PlacementCatalog(ctx)
		if err != nil || rev < view.revision || !n.catalog.observeEntries(entries, rev) || !n.placementComplete(view, entries) {
			return nil
		}
		guards = append(guards, guard)
	}
	var pending []placementNeed
	for _, rt := range view.loaded {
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
	// 预留只属于目标的当前启动实例。同地址进程替换后不能继承临时租约的本地容量。
	plan.TargetBoot = evidence[plan.Target].Boot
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
		if other != nil && other.status.Load() == "capacity_exhausted" && other.capacityReason.Load() == placementFull {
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
	if plan == nil || plan.ID != c.plan.ID || plan.Target != n.manifest.NodeID || plan.TargetBoot != n.boot || plan.Epoch != v.Term.Epoch || plan.Mod != v.Term.Mod || plan.Node != v.Term.NodeID {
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
	if plan.TargetBoot != r.Boot {
		c.rejected.restarted.Add(1)
		return false
	}
	err = c.data.ReleaseTo(ctx, v.Term, s, *r, plan.Version, t.ready, plan.guards...)
	return t.finishCapacityRelease(err)
}

// 交回请求已交给协调器。应答不明和失去持锁身份都先撤销本地发令资格。
func (t *tenure) finishCapacityRelease(err error) bool {
	if err == nil {
		t.cancel(fmt.Errorf("capacity_relocation"))
		return true
	}
	if errors.Is(err, models.ErrResultUnknown) || errors.Is(err, etcd.ErrNotLeader) {
		t.cancel(err)
		return true
	}
	return false
}
