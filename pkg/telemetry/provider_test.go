package telemetry

import (
	"bytes"
	"context"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/internal/oteltest"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

func TestOTelConfiguration(t *testing.T) {
	recv := oteltest.Start(t)
	t.Setenv("KIBIKV_OTEL_ENABLED", "")
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://secret:password@localhost")
	p, err := Open("proxy", "", nil)
	if p != nil || err != nil || p.MetricsEnabled() || p.SampleEvery() != 0 {
		t.Fatal(p, err)
	}
	p.Close()
	t.Setenv("KIBIKV_OTEL_ENABLED", "true")
	if _, err = load("proxy"); err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatal(err)
	}
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "")
	t.Setenv("OTEL_EXPORTER_OTLP_LOGS_PROTOCOL", "http/protobuf")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_PROTOCOL", "http/protobuf")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "https://localhost/custom")
	c, err := load("proxy")
	if err != nil || c.sampleEvery != 100 || c.interval != 15*time.Second || c.metrics.endpoint != "http://127.0.0.1:4317" || c.logs.endpoint != "http://127.0.0.1:4318/v1/logs" || c.traces.endpoint != "https://localhost/custom" {
		t.Fatal(c, err)
	}
	for k, v := range map[string]string{"KIBIKV_OTEL_SAMPLE_EVERY": "-1", "OTEL_METRIC_EXPORT_INTERVAL": "999", "OTEL_EXPORTER_OTLP_PROTOCOL": "http/json", "OTEL_METRICS_EXPORTER": "prometheus", "OTEL_EXPORTER_OTLP_ENDPOINT": "http://localhost/foo"} {
		t.Run(k, func(t *testing.T) {
			t.Setenv(k, v)
			if _, err := load("proxy"); err == nil {
				t.Fatal("accepted invalid setting")
			}
		})
	}
	for _, s := range []string{"METRICS", "TRACES", "LOGS"} {
		t.Setenv("OTEL_"+s+"_EXPORTER", "none")
	}
	if p, err := Open("proxy", "", nil); p != nil || err != nil {
		t.Fatal(p, err)
	}
	t.Setenv("OTEL_METRICS_EXPORTER", "otlp")
	t.Setenv("OTEL_SDK_DISABLED", "true")
	if p, err := Open("proxy", "", nil); p != nil || err != nil || recv.Contains("kibikv") {
		t.Fatal(p, err)
	}
}

func TestOTelHTTP(t *testing.T) {
	recv := oteltest.Start(t)
	p, err := Open("console", "test-product", func(m *Snapshot) {
		m.Counter("kibikv_test_total", 42)
		m.Gauge("kibikv_test_active", 5)
	})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /admin/{auth}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("auth") != "private-token" || r.Header.Get("Traceparent") == "" || r.Header.Get("Tracestate") != "" {
			t.Error("propagation")
		}
		http.Error(w, "private-text", 503)
	})
	req := httptest.NewRequest("POST", "/admin/private-token?key=private-query", nil)
	const id = "4bf92f3577b34da6a3ce929d0e0e4736"
	const parent = "00-" + id + "-00f067aa0ba902b7-01"
	req.Header.Set("Traceparent", parent)
	req.Header.Set("Tracestate", "foo=private-state")
	req.Header.Set("Authorization", "Bearer private-value")
	rec := httptest.NewRecorder()
	p.HTTP(mux).ServeHTTP(rec, req)
	if rec.Code != 503 || req.Header.Get("Traceparent") != parent {
		t.Fatal("request changed")
	}
	p.Begin(context.Background(), "admin.proxy")(false)
	p.Close()
	p.Close()
	recv.Close()
	if recv.Contains("private-") || !recv.Contains("test-product") || !recv.Contains("kibikv-console") {
		t.Fatal("invalid resource or leaked secret")
	}
	s := recv.Spans["POST /admin/{auth}"]
	l := recv.Logs["http.request.failed"]
	if s == nil || l == nil || hex.EncodeToString(s.TraceId) != id || !bytes.Equal(s.SpanId, l.SpanId) || !bytes.Equal(s.TraceId, l.TraceId) || hex.EncodeToString(s.ParentSpanId) != "00f067aa0ba902b7" {
		t.Fatal("missing HTTP correlation", s, l)
	}
	if recv.Spans["admin.proxy"] == nil || recv.Logs["operation.failed"] == nil || recv.Logs["process.started"] == nil || recv.Logs["process.stopped"] == nil {
		t.Fatal("missing lifecycle")
	}
	sum := recv.Metrics["kibikv_test_total"].GetSum()
	gauge := recv.Metrics["kibikv_test_active"].GetGauge()
	hist := recv.Metrics["kibikv_http_request_duration_seconds"].GetHistogram()
	if !sum.GetIsMonotonic() || len(sum.DataPoints) != 1 || sum.DataPoints[0].GetAsInt() != 42 || len(gauge.GetDataPoints()) != 1 || gauge.DataPoints[0].GetAsDouble() != 5 || len(hist.GetDataPoints()) != 1 || hist.DataPoints[0].Count != 1 {
		t.Fatal(sum, gauge, hist)
	}
}

func TestManagedClusterTelemetry(t *testing.T) {
	recv := oteltest.Start(t)
	node, err := Open("core", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer node.Close()
	a, err := node.OpenCluster("orders", "cluster-A", 1, func(s *Snapshot) { s.Gauge("kibikv_test_a", 1) })
	if err != nil {
		t.Fatal(err)
	}
	b, err := node.OpenCluster("payments", "cluster-B", 2, func(s *Snapshot) { s.Gauge("kibikv_test_b", 2) })
	if err != nil {
		t.Fatal(err)
	}
	if a.instance != node.instance || b.instance != node.instance {
		t.Fatal("inconsistent process identity")
	}
	a.Close()
	b.Close()
	if recv.Contains("kibikv_process_uptime_seconds") || recv.Contains("kibikv_go_goroutines") || recv.Contains("kibikv_process_cpu") || !recv.Contains("cluster-A") || !recv.Contains("cluster-B") || !recv.Contains("kibikv.cluster.generation") {
		t.Fatal("process sampling or cluster identity leaked")
	}
	node.Close()
	if recv.Metrics["kibikv_process_uptime_seconds"] == nil || recv.Metrics["kibikv_test_a"] == nil || recv.Metrics["kibikv_test_b"] == nil {
		t.Fatal("lost node or cluster samples")
	}
}

func TestOTelSnapshotBudget(t *testing.T) {
	p := producer{start: time.Now(), collect: func(m *Snapshot) {
		m.points = maxPoints - 1
		m.Counter("last", 1)
		m.Gauge("over", 2)
		m.Counter("over", 3)
	}}
	data, err := p.Produce(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range data[0].Metrics {
		if m.Name == "over" {
			t.Fatal("budget exceeded")
		}
		if m.Name == "kibikv_otel_snapshot_dropped" && m.Data.(metricdata.Gauge[int64]).DataPoints[0].Value == 2 {
			return
		}
	}
	t.Fatal("missing drops")
}

func TestOTelCounterReset(t *testing.T) {
	var count int64
	p := producer{start: time.Now().Add(-time.Hour), collect: func(m *Snapshot) {
		m.Counter("resettable", count)
		m.Counter("unchanged", 42)
	}}
	for _, n := range []int64{100, 2, 3} {
		count = n
		if _, err := p.Produce(t.Context()); err != nil {
			t.Fatal(err)
		}
		for key, v := range p.previous {
			reset := key.name == "resettable" && count < 100
			if reset == v.start.Equal(p.start) {
				t.Fatalf("%s count=%d start=%s", key.name, n, v.start)
			}
		}
	}
	p.collect = nil
	if _, err := p.Produce(t.Context()); err != nil || len(p.previous) != 0 {
		t.Fatal("retained inactive counters", err)
	}
}

func TestOTelLogsOnly(t *testing.T) {
	recv := oteltest.Start(t)
	t.Setenv("OTEL_TRACES_EXPORTER", "none")
	t.Setenv("OTEL_METRICS_EXPORTER", "none")
	p, err := Open("proxy", "", func(*Snapshot) { t.Error("unexpected collection") })
	if err != nil {
		t.Fatal(err)
	}
	p.Completed(time.Now(), time.Now(), "redis GET", true)
	p.Close()
	recv.Close()
	if p.MetricsEnabled() || len(recv.Metrics) != 0 || len(recv.Spans) != 0 || recv.Logs["proxy.request.failed"] == nil {
		t.Fatal("logs only")
	}
}
