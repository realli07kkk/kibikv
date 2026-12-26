package oteltest

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	common "go.opentelemetry.io/proto/otlp/common/v1"
	metrics "go.opentelemetry.io/proto/otlp/metrics/v1"
)

// 核对真实接收的 OTLP 属性组合，与 Python 的静态序列预算使用同一份独立接受范围。
// 集群身份由本次测试创建，节点级指标不得带集群属性。仅在导出器关闭后调用。
func (r *Receiver) CheckAdditions(t *testing.T, group string, clusters map[string]string) {
	t.Helper()
	var rules map[string]struct {
		Group, Kind, Unit string
		Labels            map[string][]string
		Budget            int
	}
	read := func(name string, target any) {
		t.Helper()
		raw, err := os.ReadFile("../../deploy/observability/testdata/" + name + ".json")
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, target); err != nil {
			t.Fatal(err)
		}
	}
	read("additions", &rules)
	var previous struct{ Buckets []float64 }
	read("0f363650", &previous)
	hits := 0
	for id, rule := range rules {
		if rule.Group != group {
			continue
		}
		hits++
		name := "kibikv_" + id
		m := r.Metrics[name]
		if m == nil || m.Unit != rule.Unit {
			t.Fatalf("%s missing or wrong unit", id)
		}
		want := 1
		for key, values := range rule.Labels {
			if key == "cluster_id" {
				want *= len(clusters)
			} else {
				want *= len(values)
			}
		}
		seen := map[string]bool{}
		point := func(attrs []*common.KeyValue) {
			t.Helper()
			got := map[string]string{}
			for _, item := range attrs {
				if _, ok := got[item.Key]; ok {
					t.Fatal(id, "duplicate field", item.Key)
				}
				got[item.Key] = item.Value.GetStringValue()
			}
			if _, scoped := rule.Labels["cluster_id"]; scoped {
				product, ok := clusters[got["cluster_id"]]
				if !ok || got["kibikv.product"] != product {
					t.Fatal(id, "cluster identity")
				}
				delete(got, "kibikv.product")
			}
			if len(got) != len(rule.Labels) {
				t.Fatal(id, "label count", len(got))
			}
			var parts []string
			for key, values := range rule.Labels {
				s, ok := got[key]
				if !ok || key != "cluster_id" && !slices.Contains(values, s) {
					t.Fatal(id, "unexpected label or value", key)
				}
				parts = append(parts, key+"="+s)
			}
			slices.Sort(parts)
			sig := strings.Join(parts, "\x00")
			if seen[sig] {
				t.Fatal(id, "duplicate point")
			}
			seen[sig] = true
		}
		cost := 1
		switch rule.Kind {
		case "Sum":
			sum := m.GetSum()
			if !sum.GetIsMonotonic() || sum.GetAggregationTemporality() != metrics.AggregationTemporality_AGGREGATION_TEMPORALITY_CUMULATIVE {
				t.Fatal(id, "counter")
			}
			for _, p := range sum.DataPoints {
				point(p.Attributes)
			}
		case "Gauge":
			for _, p := range m.GetGauge().GetDataPoints() {
				point(p.Attributes)
			}
		case "Histogram":
			bounds := previous.Buckets
			if rule.Unit == "1" {
				bounds = []float64{0, 1, 2, 4, 8, 16, 32, 64, 128, 256, 512, 1024, 4096, 16384, 65536}
			}
			cost = len(bounds) + 3
			if m.GetHistogram().GetAggregationTemporality() != metrics.AggregationTemporality_AGGREGATION_TEMPORALITY_CUMULATIVE {
				t.Fatal(id, "delta")
			}
			for _, p := range m.GetHistogram().GetDataPoints() {
				if !slices.Equal(p.ExplicitBounds, bounds) || len(p.BucketCounts) != len(bounds)+1 {
					t.Fatal(id, "wrong buckets")
				}
				point(p.Attributes)
			}
		default:
			t.Fatal(id, "unknown kind")
		}
		budget := rule.Budget
		if _, ok := rule.Labels["cluster_id"]; ok {
			budget *= len(clusters)
		}
		if want == 0 || len(seen) != want || len(seen)*cost > budget {
			t.Fatal(id, "points or series budget", len(seen), want, budget)
		}
	}
	if hits == 0 {
		t.Fatal("missing contract group", group)
	}
}
