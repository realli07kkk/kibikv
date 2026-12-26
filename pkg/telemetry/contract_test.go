package telemetry

import (
	"encoding/json"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// 对照上一实现的字典与桶边界，不从当前生成器倒推期望值。
func TestOTelHistoricalUnits(t *testing.T) {
	var old struct {
		Buckets []float64
		Metrics map[string][]json.RawMessage
	}
	data, err := os.ReadFile("../../deploy/observability/testdata/0f363650.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &old); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(durationBounds[:], old.Buckets) || len(old.Metrics) != 446 {
		t.Fatal("历史桶或范围发生变化")
	}
	for id, row := range old.Metrics {
		var name, kind, unit string
		for i, dst := range []*string{&name, &kind, &unit} {
			if err := json.Unmarshal(row[i], dst); err != nil {
				t.Fatal(id, err)
			}
		}
		if kind == "Histogram" {
			if unit != "s" {
				t.Error(id, unit)
			}
			continue
		}
		if got := metricUnit(name); got != unit {
			t.Errorf("%s snapshot unit %q, historical %q", name, got, unit)
		}
	}
}

// 固定开始、完成、暂停、复位和缺测时机。重复采集不能凭空产生批次。
func TestOTelHistoricalEvents(t *testing.T) {
	var h exportHealth
	present := true
	p := producer{start: time.Now().Add(-time.Hour), collect: func(s *Snapshot) {
		if present {
			h.collect(s, "metrics")
		}
	}}
	collect := func(attempts, failures, finished int64, inflight float64, reset bool) {
		t.Helper()
		scopes, err := p.Produce(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		found := 0
		check := func(a attribute.Set) {
			if v, ok := a.Value("signal"); !ok || v.AsString() != "metrics" || a.Len() != 1 {
				t.Fatal("signal scope", a.ToSlice())
			}
		}
		for _, m := range scopes[0].Metrics {
			switch m.Name {
			case "kibikv_otel_export_attempts_total", "kibikv_otel_export_failures_total":
				n := attempts
				if m.Name == "kibikv_otel_export_failures_total" {
					n = failures
				}
				data := m.Data.(metricdata.Sum[int64])
				if !data.IsMonotonic || data.Temporality != metricdata.CumulativeTemporality || len(data.DataPoints) != 1 || m.Unit != "1" {
					t.Fatal(m)
				}
				point := data.DataPoints[0]
				check(point.Attributes)
				if point.Value != n || reset == point.StartTime.Equal(p.start) {
					t.Fatalf("%s got %+v want %d reset %v", m.Name, point, n, reset)
				}
			case "kibikv_otel_export_inflight":
				data := m.Data.(metricdata.Gauge[float64])
				if len(data.DataPoints) != 1 || data.DataPoints[0].Value != inflight {
					t.Fatal(m)
				}
				check(data.DataPoints[0].Attributes)
			case "kibikv_otel_export_duration_seconds":
				data := m.Data.(metricdata.Histogram[float64])
				if m.Unit != "s" || data.Temporality != metricdata.CumulativeTemporality || len(data.DataPoints) != 1 || data.DataPoints[0].Count != uint64(finished) || !slices.Equal(data.DataPoints[0].Bounds, durationBounds[:]) {
					t.Fatal(m)
				}
				check(data.DataPoints[0].Attributes)
			default:
				continue
			}
			found++
		}
		if present && found != 4 || !present && found != 0 {
			t.Fatalf("wrong presence %d", found)
		}
	}
	collect(0, 0, 0, 0, false)
	first := h.start(0)
	collect(1, 0, 0, 1, false)
	collect(1, 0, 0, 1, false)
	h.finish(first, errors.New("local unavailable"))
	collect(1, 1, 1, 0, false)
	h.finish(h.start(0), nil)
	collect(2, 1, 2, 0, false)
	// 对计数器人为复位，只改变对应序列的累计起点。
	h.attempts.Store(0)
	h.failures.Store(0)
	collect(0, 0, 2, 0, true)
	present = false
	collect(0, 0, 0, 0, false)
	present = true
	collect(0, 0, 2, 0, false)
}

func TestOTelCountDistribution(t *testing.T) {
	var c Counts
	for _, n := range []int64{-1, 0, 1, 2, 3, 4, 10000, 70000} {
		c.Observe(n)
	}
	p := producer{start: time.Now(), collect: func(s *Snapshot) { s.Counts("example_commands", &c, attribute.String("path", "local")) }}
	out, err := p.Produce(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range out[0].Metrics {
		if m.Name != "example_commands" {
			continue
		}
		hist := m.Data.(metricdata.Histogram[float64])
		point := hist.DataPoints[0]
		if m.Unit != "1" || hist.Temporality != metricdata.CumulativeTemporality || point.Count != 7 || point.Sum != 80010 ||
			!slices.Equal(point.Bounds, []float64{0, 1, 2, 4, 8, 16, 32, 64, 128, 256, 512, 1024, 4096, 16384, 65536}) ||
			!slices.Equal(point.BucketCounts, []uint64{1, 1, 1, 2, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 0, 1}) {
			t.Fatal(m)
		}
		return
	}
	t.Fatal("missing count distribution")
}
