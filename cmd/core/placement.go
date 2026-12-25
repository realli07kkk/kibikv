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
