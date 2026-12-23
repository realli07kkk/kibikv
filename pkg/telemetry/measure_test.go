package telemetry

import (
	"context"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/internal/oteltest"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"google.golang.org/grpc/codes"
)

func TestOTelDurationBuckets(t *testing.T) {
	var d Durations
	var wg sync.WaitGroup
	for _, v := range []time.Duration{0, 10 * time.Microsecond, time.Millisecond, 35 * time.Second, -1} {
		wg.Go(func() { d.Observe(v) })
	}
	wg.Wait()
	p := d.point(time.Now(), time.Now())
	if p.Count != 4 || p.BucketCounts[0] != 2 || p.BucketCounts[len(p.Bounds)] != 1 || math.Abs(p.Sum-35.00101) > 1e-8 {
		t.Fatal(p)
	}
}

type failedExport struct{ sdkmetric.Exporter }

func (failedExport) Export(context.Context, *metricdata.ResourceMetrics) error {
	return errors.New("private-export-error")
}

func TestOTelExportHealth(t *testing.T) {
	recv := oteltest.Start(t)
	var h exportHealth
	exporter := metricExporter{failedExport{}, &h}
	if exporter.Export(t.Context(), new(metricdata.ResourceMetrics)) == nil {
		t.Fatal("expected failure")
	}
	q := &exportHealth{capacity: 1}
	if !q.reserve() || q.reserve() || q.queued.Load() != 1 || q.dropped.Load() != 1 {
		t.Fatal("queue admission")
	}
	q.finish(q.start(1), nil)
	pStatus := &Provider{signals: map[string]*exportHealth{"metrics": &h, "logs": q}}
	observed := pStatus.ExportStatus()
	if len(observed) != 2 || observed["metrics"].Attempts != 1 || observed["metrics"].Failures != 1 || observed["metrics"].LastFailure == 0 || observed["metrics"].LastSuccess != 0 ||
		observed["logs"].LastSuccess == 0 || observed["logs"].Queued != 0 || observed["logs"].Dropped != 1 {
		t.Fatalf("unexpected export status: %+v", observed)
	}
	delete(observed, "metrics")
	if len(pStatus.ExportStatus()) != 2 || (*Provider)(nil).ExportStatus() != nil {
		t.Fatal("mutated shared state or reported disabled export")
	}
	if !q.reserve() || q.inflight.Load() != 0 {
		t.Fatal("queue release")
	}
	var coord Coordinator
	coord.Observe(time.Second, uint32(codes.Unavailable))
	coord.Observe(time.Second, uint32(codes.OK))
	p, err := Open("test", "", func(m *Snapshot) {
		h.collect(m, "test")
		q.collect(m, "test_queue")
		coord.Collect(m)
	})
	if err != nil {
		t.Fatal(err)
	}
	p.Close()
	recv.Close()
	if recv.Sum("kibikv_otel_export_failures_total") != 1 || recv.Sum("kibikv_otel_queue_dropped_total") != 1 || recv.HistogramCount("kibikv_otel_export_duration_seconds") < 2 || recv.Contains("private-export-error") {
		t.Fatal("export metrics")
	}
	if recv.Sum("kibikv_coordinator_rpc_failures_total") != 1 || recv.HistogramCount("kibikv_coordinator_rpc_duration_seconds") != 2 || !recv.Contains("Unavailable") {
		t.Fatal("RPC metrics")
	}
	if recv.HistogramCount("kibikv_otel_collect_duration_seconds") != 1 {
		t.Fatal("snapshot time")
	}
}

func TestOTelCancelledCollection(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	p := producer{start: time.Now(), collect: func(m *Snapshot) { cancel() }}
	if _, err := p.Produce(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	data, err := p.Produce(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range data[0].Metrics {
		if m.Name == "kibikv_otel_collect_failures_total" && m.Data.(metricdata.Sum[int64]).DataPoints[0].Value == 1 {
			return
		}
	}
	t.Fatal("missing cancelled collection")
}

// 链路出口出错时，仍能通过独立指标管道看到已完成的失败批次。
func TestOTelTraceExporterFailure(t *testing.T) {
	recv := oteltest.Start(t)
	batches := make(chan struct{}, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "private-trace-error", http.StatusBadRequest)
		select {
		case batches <- struct{}{}:
		default:
		}
	}))
	defer server.Close()
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", server.URL+"/v1/traces")
	p, err := Open("proxy", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	// SDK 串行提交批次。第二次请求到达时，前一个批次必定已经返回。
	for range 2 {
		p.Begin(t.Context(), "test.export")(true)
		select {
		case <-batches:
		case <-time.After(5 * time.Second):
			t.Fatal("missing trace request")
		}
	}
	p.Close()
	recv.Close()
	if recv.Sum("kibikv_otel_export_failures_total") < 1 || recv.Contains("private-trace-error") {
		t.Fatal("trace failure was not counted or leaked")
	}
	for _, point := range recv.Metrics["kibikv_otel_queue_depth"].GetGauge().GetDataPoints() {
		for _, kv := range point.Attributes {
			if kv.Key == "signal" && kv.Value.GetStringValue() == "traces" && point.GetAsDouble() == 0 {
				return
			}
		}
	}
	t.Fatal("exporting traces retained in queue")
}
