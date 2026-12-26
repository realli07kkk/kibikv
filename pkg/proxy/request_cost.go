package proxy

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/realli07kkk/kibikv/pkg/telemetry"
	"go.opentelemetry.io/otel/attribute"
)

// 计量只随已有指标开关启用。每条经过准入的前端命令计一个样本，
// 路径标签在采集端创建。该统计不参与路由、限流和命令重试。
type costPath uint8

const (
	costLocal costPath = iota
	costSingle
	costAggregate
	costSplit
	costMigrating
	costPaths
)

var costNames = [costPaths]string{"local", "single", "aggregate", "split", "migration"}

type costTotals struct {
	planned, commands, connections telemetry.Counts
	elapsed                        telemetry.Durations
	unsent, auxiliary              atomic.Int64
}
type requestCosts struct {
	paths          [costPaths]costTotals
	inflight, peak atomic.Int64
}

func (s *requestCosts) collect(m *telemetry.Snapshot) {
	m.Gauge("kibikv_proxy_work_inflight", float64(s.inflight.Load()))
	m.Gauge("kibikv_proxy_work_peak", float64(s.peak.Load()))
	for i, name := range costNames {
		a := attribute.String("path", name)
		row := &s.paths[i]
		m.Counts("kibikv_proxy_work_planned", &row.planned, a)
		m.Counts("kibikv_proxy_work_commands", &row.commands, a)
		m.Counts("kibikv_proxy_work_connections", &row.connections, a)
		m.Durations("kibikv_proxy_work_duration_seconds", &row.elapsed, a)
		m.Counter("kibikv_proxy_work_unsent_total", row.unsent.Load(), a)
		m.Counter("kibikv_proxy_work_auxiliary_total", row.auxiliary.Load(), a)
	}
}

// 除 owners 和共享统计之外，仅派发协程写入。最后一个归还者读取已封口的统计。
// 根持有一份引用直至派发结束，避免先回包的子请求与后续分片竞争归零。
type requestCost struct {
	owners                       atomic.Int64
	stats                        *requestCosts
	begin                        time.Time
	path                         costPath
	planned, commands, auxiliary int64
	first                        any
	others                       map[any]struct{}
}

var costPool = sync.Pool{New: func() any { return new(requestCost) }}

func (d *Router) beginCost(r *Request) *requestCost {
	if d == nil || d.metrics == nil {
		return nil
	}
	if r.cost != nil {
		return r.cost
	}
	n := len(r.Multi) - 1
	switch r.OpStr {
	case "GET":
		if !r.rawRequest && n != 1 {
			return nil
		}
		n = 1
	case "MGET", "EXISTS", "DEL", "UNLINK":
		if n <= 0 {
			return nil
		}
	case "MSET":
		if n <= 0 || n%2 != 0 {
			return nil
		}
		n /= 2
	default:
		return nil
	}
	w := costPool.Get().(*requestCost)
	w.stats = &d.metrics.costs
	w.owners.Store(1)
	w.begin = time.Now()
	w.planned = int64(n)
	w.path = costSingle
	if n > 1 {
		w.path = costSplit
	}
	r.cost = w
	return w
}

func (w *requestCost) plan(path costPath, n int) {
	if w != nil {
		w.path, w.planned = path, int64(n)
	}
}

// 只在成功取得队列位置且发布之前、或独享写端接手时调用。试探和待入队不占用。
func (r *Request) acceptCost(link any) {
	w := r.cost
	if w == nil {
		return
	}
	n := replyFrames(r)
	r.costUnits = uint8(n)
	w.owners.Add(1)
	if r.costAux {
		w.auxiliary += int64(n)
	} else {
		w.commands += int64(n)
	}
	if w.first == nil {
		w.first = link
	} else if link != w.first {
		if w.others == nil {
			w.others = make(map[any]struct{})
		}
		w.others[link] = struct{}{}
	}
	current := w.stats.inflight.Add(int64(n))
	for peak := w.stats.peak.Load(); current > peak; peak = w.stats.peak.Load() {
		if w.stats.peak.CompareAndSwap(peak, current) {
			break
		}
	}
}

// 打包请求已配对的帧逐个归还，最后一帧和断流剩余部分统一由 finishBackend 归还。
func (r *Request) finishCost() {
	if n := r.costUnits; n != 0 {
		r.costUnits = 0
		r.cost.stats.inflight.Add(-int64(n))
		r.cost.release()
	}
}

func (w *requestCost) release() {
	if w == nil || w.owners.Add(-1) != 0 {
		return
	}
	row := &w.stats.paths[w.path]
	row.planned.Observe(w.planned)
	row.commands.Observe(w.commands)
	var links int64
	if w.first != nil {
		links = 1 + int64(len(w.others))
	}
	row.connections.Observe(links)
	row.unsent.Add(max(0, w.planned-w.commands))
	row.auxiliary.Add(w.auxiliary)
	row.elapsed.Observe(time.Since(w.begin))
	*w = requestCost{}
	costPool.Put(w)
}
