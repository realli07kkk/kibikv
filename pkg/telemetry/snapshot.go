package telemetry

import (
	"context"
	"runtime"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/instrumentation"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// 每轮从已有统计构造新快照，缺测、下线的资源不会被延续到下一轮。
// SDK 的基数限制不作用于外部 Producer，因此单独限制数据点总量。
const (
	maxPoints = 32768
	// 给同一请求中的直方图和资源信息预留空间。这里只估算快照，实际大小由 OTLP 编码决定。
	maxSnapshotBytes = 3 << 20
)

type Snapshot struct {
	histograms                      map[string][]metricdata.HistogramDataPoint[float64]
	start, now                      time.Time
	gauges                          map[string][]metricdata.DataPoint[float64]
	counters                        map[string][]metricdata.DataPoint[int64]
	points, dropped, estimatedBytes int
}

func (s *Snapshot) reserve(attrs []attribute.KeyValue) bool {
	size := 48
	for _, a := range attrs {
		size += 16 + len(a.Key) + len(a.Value.AsString())
	}
	if s.points >= maxPoints || s.estimatedBytes+size > maxSnapshotBytes {
		s.dropped++
		return false
	}
	s.points++
	s.estimatedBytes += size
	return true
}

func (s *Snapshot) Gauge(name string, value float64, attrs ...attribute.KeyValue) {
	if !s.reserve(attrs) {
		return
	}
	s.gauges[name] = append(s.gauges[name], metricdata.DataPoint[float64]{Time: s.now, Value: value, Attributes: attribute.NewSet(attrs...)})
}

func (s *Snapshot) Counter(name string, value int64, attrs ...attribute.KeyValue) {
	if !s.reserve(attrs) {
		return
	}
	s.counters[name] = append(s.counters[name], metricdata.DataPoint[int64]{StartTime: s.start, Time: s.now, Value: value, Attributes: attribute.NewSet(attrs...)})
}

type producer struct {
	cluster  bool
	start    time.Time
	collect  func(*Snapshot)
	mu       sync.Mutex
	previous map[counterKey]counterValue
	elapsed  Durations
	failures int64
}

type counterKey struct {
	name  string
	attrs attribute.Distinct
}

type counterValue struct {
	n     int64
	start time.Time
}

func (p *producer) Produce(ctx context.Context) ([]metricdata.ScopeMetrics, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := ctx.Err(); err != nil {
		p.failures++
		return nil, err
	}
	s := &Snapshot{start: p.start, now: time.Now(), gauges: make(map[string][]metricdata.DataPoint[float64]), counters: make(map[string][]metricdata.DataPoint[int64])}
	if !p.cluster {
		s.Gauge("kibikv_process_uptime_seconds", s.now.Sub(p.start).Seconds())
		s.Gauge("kibikv_go_goroutines", float64(runtime.NumGoroutine()))
	}

	if p.collect != nil {
		p.collect(s)
	}
	if err := ctx.Err(); err != nil {
		p.failures++
		return nil, err
	}

	out := metricdata.ScopeMetrics{Scope: instrumentation.Scope{Name: scope + "/snapshot"}}
	for name, points := range s.histograms {
		out.Metrics = append(out.Metrics, metricdata.Metrics{Name: name, Unit: metricUnit(name), Data: metricdata.Histogram[float64]{DataPoints: points, Temporality: metricdata.CumulativeTemporality}})
	}
	for name, points := range s.gauges {
		out.Metrics = append(out.Metrics, metricdata.Metrics{Name: name, Unit: metricUnit(name), Data: metricdata.Gauge[float64]{DataPoints: points}})
	}
	// 管理命令可重置部分计数。回退的序列重新标记起点，不能污染其它累计值。
	// 仅保留最近一轮的数字和标签，已移除的序列不占用长期状态。
	next := make(map[counterKey]counterValue, len(p.previous))
	for name, points := range s.counters {
		for i, point := range points {
			key := counterKey{name, point.Attributes.Equivalent()}
			if last, ok := p.previous[key]; ok {
				points[i].StartTime = last.start
				if point.Value < last.n {
					points[i].StartTime = point.Time
				}
			}
			next[key] = counterValue{point.Value, points[i].StartTime}
		}
		out.Metrics = append(out.Metrics, metricdata.Metrics{Name: name, Unit: metricUnit(name), Data: metricdata.Sum[int64]{DataPoints: points, IsMonotonic: true, Temporality: metricdata.CumulativeTemporality}})
	}
	p.previous = next
	now := time.Now()
	p.elapsed.Observe(now.Sub(s.now))
	out.Metrics = append(out.Metrics,
		metricdata.Metrics{Name: "kibikv_otel_collect_duration_seconds", Unit: "s", Data: metricdata.Histogram[float64]{DataPoints: []metricdata.HistogramDataPoint[float64]{p.elapsed.point(s.start, now)}, Temporality: metricdata.CumulativeTemporality}},
		metricdata.Metrics{Name: "kibikv_otel_collect_failures_total", Unit: "1", Data: metricdata.Sum[int64]{DataPoints: []metricdata.DataPoint[int64]{{StartTime: s.start, Time: now, Value: p.failures}}, IsMonotonic: true, Temporality: metricdata.CumulativeTemporality}},
	)
	out.Metrics = append(out.Metrics, metricdata.Metrics{Name: "kibikv_otel_snapshot_dropped", Unit: "1", Data: metricdata.Gauge[int64]{DataPoints: []metricdata.DataPoint[int64]{{Time: s.now, Value: int64(s.dropped)}}}})
	return []metricdata.ScopeMetrics{out}, nil
}
