// Package oteltest 在回环地址解码真实的 OTLP/HTTP 请求，供各组件的集成测试使用。
package oteltest

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	logs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	metrics "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	traces "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	logsv1 "go.opentelemetry.io/proto/otlp/logs/v1"
	metricsv1 "go.opentelemetry.io/proto/otlp/metrics/v1"
	tracesv1 "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"
)

// HistogramCount 汇总测试中的所有标签，便于检查真实上报的样本数。
func (r *Receiver) HistogramCount(name string) uint64 {
	var count uint64
	for _, pt := range r.Metrics[name].GetHistogram().GetDataPoints() {
		count += pt.Count
	}
	return count
}

func (r *Receiver) Sum(name string) int64 {
	var n int64
	for _, pt := range r.Metrics[name].GetSum().GetDataPoints() {
		n += pt.GetAsInt()
	}
	return n
}

// Receiver 的字段在被测 Provider 关闭后读取。
type Receiver struct {
	server  *httptest.Server
	mu      sync.Mutex
	data    bytes.Buffer
	Metrics map[string]*metricsv1.Metric
	Logs    map[string]*logsv1.LogRecord
	Spans   map[string]*tracesv1.Span
}

func Start(t *testing.T) *Receiver {
	t.Helper()
	// 屏蔽外部地址和认证信息，避免测试从开发环境继承逐信号端点。
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(k, "OTEL_") || strings.HasPrefix(k, "KIBIKV_OTEL_") {
			t.Setenv(k, "")
		}
	}
	r := &Receiver{Metrics: make(map[string]*metricsv1.Metric), Logs: make(map[string]*logsv1.LogRecord), Spans: make(map[string]*tracesv1.Span)}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		data, err := io.ReadAll(req.Body)
		if err != nil || req.Method != "POST" || req.Header.Get("Content-Type") != "application/x-protobuf" {
			t.Error("invalid OTLP request", err)
			w.WriteHeader(400)
			return
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		r.data.Write(data)
		switch req.URL.Path {
		case "/v1/metrics":
			var m metrics.ExportMetricsServiceRequest
			err = proto.Unmarshal(data, &m)
			for _, resource := range m.ResourceMetrics {
				for _, scope := range resource.ScopeMetrics {
					for _, metric := range scope.Metrics {
						r.Metrics[metric.Name] = metric
					}
				}
			}
		case "/v1/logs":
			var m logs.ExportLogsServiceRequest
			err = proto.Unmarshal(data, &m)
			for _, resource := range m.ResourceLogs {
				for _, scope := range resource.ScopeLogs {
					for _, record := range scope.LogRecords {
						r.Logs[record.Body.GetStringValue()] = record
					}
				}
			}
		case "/v1/traces":
			var m traces.ExportTraceServiceRequest
			err = proto.Unmarshal(data, &m)
			for _, resource := range m.ResourceSpans {
				for _, scope := range resource.ScopeSpans {
					for _, span := range scope.Spans {
						r.Spans[span.Name] = span
					}
				}
			}
		default:
			t.Errorf("unexpected OTLP path %s", req.URL.Path)
			w.WriteHeader(404)
			return
		}
		if err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "application/x-protobuf")
	}))
	r.server = srv
	t.Cleanup(r.Close)
	t.Setenv("KIBIKV_OTEL_ENABLED", "true")
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", srv.URL)
	t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "http/protobuf")
	return r
}

func (r *Receiver) Close() { r.server.Close() }

func (r *Receiver) Contains(text string) bool {
	return bytes.Contains(r.data.Bytes(), []byte(text))
}
