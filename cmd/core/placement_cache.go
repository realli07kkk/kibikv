package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/realli07kkk/kibikv/pkg/telemetry"
	"go.opentelemetry.io/otel/attribute"
)

// 每个节点仅保存上一次普通试排。互斥范围不含探针、etcd 读取或真实预留。
// 迁出不得复用此处结果，两端仍分别读取完整证据。
type placementCache struct {
	mu     sync.Mutex
	last   placementResult
	hits   atomic.Int64
	counts [5]atomic.Int64
	steps  [5]telemetry.Counts
}

var placementReasons = [5]string{placementOK, placementFull, placementLimit, placementUnavailable, placementStale}

func (p *placementCache) lookup(ctx context.Context, limit capacity, used map[string]capacity, waiting []placementNeed, revision uint64, evidence candidateSample, nodes map[string]string) placementResult {
	waiting = slices.Clone(waiting)
	for i := range waiting {
		waiting[i].Nodes = slices.Clone(waiting[i].Nodes)
		slices.Sort(waiting[i].Nodes)
	}
	slices.SortFunc(waiting, func(a, b placementNeed) int { return compareName(a.ID, b.ID) })
	now := time.Now()
	complete := evidence.complete(nodes, now)
	// 不把采样时间等无关输入放进版本。维护、预算和目录改变时，旧提示必须失效。
	raw, _ := json.Marshal([]any{limit, used, waiting, revision, nodes, complete})
	key := fmt.Sprintf("%x", sha256.Sum256(raw))
	p.mu.Lock()
	defer p.mu.Unlock()
	if ctx.Err() != nil {
		return placementResult{Version: key, Reason: placementStale}
	}
	if p.last.Version == key {
		p.hits.Add(1)
		return p.last
	}
	result := planPlacement(ctx, limit, used, waiting, placementBudget)
	result.Version = key
	if result.Reason == placementFull && !complete {
		result.Reason = placementUnavailable
	}
	if result.Reason != placementStale {
		p.last = result
	}
	p.observe(result)
	return result
}

func (p *placementCache) observe(result placementResult) {
	i := slices.Index(placementReasons[:], result.Reason)
	p.counts[i].Add(1)
	p.steps[i].Observe(int64(result.Steps))
}

func (p *placementCache) collect(s *telemetry.Snapshot) {
	s.Counter("kibikv_core_catalog_placement_reused_total", p.hits.Load())
	for i, reason := range placementReasons {
		a := attribute.String("result", reason)
		s.Counter("kibikv_core_catalog_placement_total", p.counts[i].Load(), a)
		s.Counts("kibikv_core_catalog_placement_steps", &p.steps[i], a)
	}
}
