package main

import (
	"context"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/realli07kkk/kibikv/pkg/models"
)

const (
	placementBootHeader = "X-Kibikv-Placement-Boot"
	placementHeader     = "X-Kibikv-Placement-Protocol"
	candidateInterval   = time.Second
	candidateValidity   = 3 * candidateInterval
)

var placementProtocol = strconv.Itoa(models.PlacementProtocol)

type candidateEvidence struct {
	Reason, Boot string
	Compatible   bool
	At, Changed  time.Time
}

type candidateSample map[string]candidateEvidence
type candidateCache struct {
	latest  atomic.Pointer[candidateSample]
	probing atomic.Bool
	stop    context.CancelFunc
	done    chan struct{}
}

func (cache *candidateCache) read() candidateSample {
	if sample := cache.latest.Load(); sample != nil {
		return *sample
	}
	return nil
}

func (e candidateEvidence) state(now time.Time) string {
	if e.At.IsZero() || now.Sub(e.At) > candidateValidity {
		return "unknown"
	}
	switch e.Reason {
	case "ready":
		return "true"
	case "not_ready":
		return "false"
	default:
		return "unknown"
	}
}

func candidateObservation(old candidateEvidence, code int, compatible bool, now time.Time) candidateEvidence {
	e := candidateEvidence{At: now, Changed: now, Reason: "probe_unavailable", Compatible: compatible}
	switch code {
	case http.StatusOK:
		e.Reason = "ready"
	case http.StatusServiceUnavailable:
		e.Reason = "not_ready"
	case http.StatusRequestTimeout:
		e.Reason = "probe_timeout"
	}
	if !old.At.IsZero() && now.Sub(old.At) <= candidateValidity && e.state(now) == old.state(now) {
		e.Changed = old.Changed
	}
	return e
}

func (s candidateSample) readyAt(now time.Time) map[string]bool {
	ready := make(map[string]bool, len(s))
	for name, e := range s {
		ready[name] = e.state(now) == "true"
	}
	return ready
}
func (s candidateSample) complete(nodes map[string]string, now time.Time) bool {
	if len(s) != len(nodes) || len(s) == 0 {
		return false
	}
	for id := range nodes {
		if s[id].state(now) == "unknown" {
			return false
		}
	}
	return true
}
func (s candidateSample) canRelocate(nodes map[string]string, now time.Time) bool {
	if !s.complete(nodes, now) {
		return false
	}
	for id := range nodes {
		boot, err := uuid.Parse(s[id].Boot)
		if !s[id].Compatible || err != nil || boot == uuid.Nil || boot.String() != s[id].Boot {
			return false
		}
	}
	return true
}

// 普通试排可复用短期样本。迁出两端强制重新取样，遇到另一轮在途时放弃本轮。
// 探针不授予控制权，交回仍须校验两端的选主版本、目录、预留和条件事务。
func (c *clusterElection) probeCandidates(parent context.Context, fresh bool) candidateSample {
	n := c.n
	cache := &n.peers
	previous := cache.read()
	if !fresh && time.Since(previous[n.manifest.NodeID].At) < candidateInterval {
		return previous
	}
	if !cache.probing.CompareAndSwap(false, true) {
		if fresh {
			return nil
		}
		return previous
	}
	defer cache.probing.Store(false)
	ctx, cancel := context.WithTimeout(parent, 350*time.Millisecond)
	defer cancel()
	sample := make(candidateSample)
	var mu sync.Mutex
	var wg sync.WaitGroup
	for node, addr := range c.plan.Nodes {
		wg.Go(func() {
			code := 0
			compatible := false
			var boot string
			if node == n.manifest.NodeID {
				code = http.StatusServiceUnavailable
				if n.routing.Load() {
					code = http.StatusOK
				}
				compatible = n.manifest.RebalanceMasters
				boot = n.boot
			} else {
				scheme := "http://"
				if n.tls != nil {
					scheme = "https://"
				}
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, scheme+addr+"/health/ready", nil)
				if err == nil {
					if resp, err := c.transport.RoundTrip(req); err == nil {
						code = resp.StatusCode
						compatible = len(resp.Header.Values(placementHeader)) == 1 && resp.Header.Get(placementHeader) == placementProtocol
						if len(resp.Header.Values(placementBootHeader)) == 1 {
							boot = resp.Header.Get(placementBootHeader)
						}
						resp.Body.Close()
					} else if ctx.Err() == context.DeadlineExceeded {
						code = http.StatusRequestTimeout
					}
				}
			}
			e := candidateObservation(previous[node], code, compatible, time.Now())
			e.Boot = boot
			if boot != "" && boot != previous[node].Boot {
				e.Changed = e.At
			}
			mu.Lock()
			sample[node] = e
			mu.Unlock()
		})
	}
	wg.Wait()
	if parent.Err() != nil {
		return nil
	}
	cache.latest.Store(&sample)
	return sample
}

// 采样与值班页面访问解耦。每个节点池只做一次，空目录不启动网络探测。
func (n *CoreNode) startCandidateSampling() {
	if len(n.manifest.Nodes) == 0 {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	n.peers.stop = cancel
	n.peers.done = make(chan struct{})
	go func() {
		defer close(n.peers.done)
		for ctx.Err() == nil {
			for _, rt := range n.routes() {
				rt.mu.RLock()
				ctrl := rt.election
				rt.mu.RUnlock()
				if ctrl != nil && ctrl.ctx.Err() == nil {
					ctrl.probeCandidates(ctx, false)
					break
				}
			}
			if !pause(ctx, candidateInterval) {
				return
			}
		}
	}()
}
