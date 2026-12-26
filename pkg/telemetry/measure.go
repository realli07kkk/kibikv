package telemetry

import (
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// 固定桶可供事件循环和底层连接直接计数，热路径不构造标签，不调用导出器。
var durationBounds = [...]float64{.00001, .000025, .00005, .0001, .00025, .0005, .001, .0025, .005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 30}

type Durations struct {
	buckets [len(durationBounds) + 1]atomic.Uint64
	nanos   atomic.Uint64
}

func (d *Durations) Observe(elapsed time.Duration) {
	if elapsed < 0 {
		return
	}
	i, _ := slices.BinarySearch(durationBounds[:], elapsed.Seconds())
	d.buckets[i].Add(1)
	d.nanos.Add(uint64(elapsed))
}

func (s *Snapshot) Durations(name string, d *Durations, attrs ...attribute.KeyValue) {
	if !s.reserve(attrs) {
		return
	}
	s.addHistogram(name, d.point(s.start, s.now, attrs...))
}

// Counts 统计单次事件包含的工作量。整数零有独立的桶，避免把未派发和单次派发合并。
type Counts struct {
	buckets [len(countBounds) + 1]atomic.Uint64
	sum     atomic.Uint64
}

var countBounds = [...]float64{0, 1, 2, 4, 8, 16, 32, 64, 128, 256, 512, 1024, 4096, 16384, 65536}

func (c *Counts) Observe(n int64) {
	if n < 0 {
		return
	}
	i, _ := slices.BinarySearch(countBounds[:], float64(n))
	c.buckets[i].Add(1)
	c.sum.Add(uint64(n))
}

func (s *Snapshot) Counts(name string, c *Counts, attrs ...attribute.KeyValue) {
	if !s.reserve(attrs) {
		return
	}
	p := metricdata.HistogramDataPoint[float64]{StartTime: s.start, Time: s.now, Attributes: attribute.NewSet(attrs...), Bounds: countBounds[:], BucketCounts: make([]uint64, len(c.buckets))}
	for i := range c.buckets {
		n := c.buckets[i].Load()
		p.BucketCounts[i] = n
		p.Count += n
	}
	p.Sum = float64(c.sum.Load())
	s.addHistogram(name, p)
}

func (s *Snapshot) addHistogram(name string, point metricdata.HistogramDataPoint[float64]) {
	if s.histograms == nil {
		s.histograms = make(map[string][]metricdata.HistogramDataPoint[float64])
	}
	s.histograms[name] = append(s.histograms[name], point)
}

func (d *Durations) point(start, now time.Time, attrs ...attribute.KeyValue) metricdata.HistogramDataPoint[float64] {
	point := metricdata.HistogramDataPoint[float64]{StartTime: start, Time: now, Attributes: attribute.NewSet(attrs...), Bounds: durationBounds[:], BucketCounts: make([]uint64, len(d.buckets))}
	for i := range d.buckets {
		n := d.buckets[i].Load()
		point.BucketCounts[i] = n
		point.Count += n
	}
	point.Sum = float64(d.nanos.Load()) / 1e9
	return point
}

// 单位反映既有采集值，不为换单位重命名或缩放历史序列。
func metricUnit(name string) string {
	name = strings.TrimPrefix(strings.TrimPrefix(name, "kibikv_"), "monitor_")
	name = strings.TrimSuffix(name, "_total")
	switch name {
	case "input_bps", "output_bps", "key_bytes_per_second", "cache_served_bytes_per_second":
		return "By/s"
	case "input_kbps", "output_kbps":
		return "KiBy/s"
	case "gc_pause_ms_per_second":
		return "ms/s"
	case "usecs_per_second":
		return "us/s"
	case "rdb_last_save_time":
		return "s"
	case "current_cow_peak", "current_cow_size", "used_memory_scripts", "used_memory_scripts_eval", "used_memory_vm_eval", "used_memory_vm_functions", "repl_backlog_size", "repl_backlog_histlen", "aof_current_size", "aof_base_size", "rdb_last_cow_size", "aof_last_cow_size", "replication_offset", "replica_offset":
		return "By"
	case "qps", "key_qps", "qps_limit", "qps_remaining", "shake_read_ops", "shake_write_ops", "read_ops", "write_ops", "proxy_qps":
		return "1/s"
	}
	switch {
	case strings.HasSuffix(name, "_bytes"):
		return "By"
	case strings.HasSuffix(name, "_percent"):
		return "%"
	case strings.HasSuffix(name, "_microseconds"), strings.HasSuffix(name, "_us"), strings.HasSuffix(name, "_usec"):
		return "us"
	case strings.HasSuffix(name, "_seconds"), strings.HasSuffix(name, "_sec"):
		return "s"
	case strings.HasSuffix(name, "_per_second"), strings.HasSuffix(name, "_per_sec"):
		return "1/s"
	case strings.HasSuffix(name, "_cpu_cores"), name == "cpu_cores":
		return "{cpu}"
	}
	return "1"
}
