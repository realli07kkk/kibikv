package telemetry

import (
	"context"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

const (
	logCapacity   = 1024
	traceCapacity = 2048
)

// SDK 不公开批处理队列的长度。在批处理入口预留名额，导出器收到批次时归还。
// 等待中的记录包括已打包但尚未交付的记录，不含正在执行的网络请求。
type exportHealth struct {
	capacity                                      int64
	queued, dropped, inflight, attempts, failures atomic.Int64
	lastSuccess, lastFailure                      atomic.Int64
	duration                                      Durations
}

func (h *exportHealth) reserve() bool {
	for {
		n := h.queued.Load()
		if n >= h.capacity {
			h.dropped.Add(1)
			return false
		}
		if h.queued.CompareAndSwap(n, n+1) {
			return true
		}
	}
}
func (h *exportHealth) start(records int) time.Time {
	h.queued.Add(-int64(records))
	h.attempts.Add(1)
	h.inflight.Add(1)
	return time.Now()
}
func (h *exportHealth) finish(start time.Time, err error) error {
	h.inflight.Add(-1)
	h.duration.Observe(time.Since(start))
	if err != nil {
		h.failures.Add(1)
		h.lastFailure.Store(time.Now().Unix())
	} else {
		h.lastSuccess.Store(time.Now().Unix())
	}
	return err
}

// ExportStatus 仅描述本进程与 Collector 的交接。没有尝试过的信号不推断可用性。
type ExportStatus struct {
	Attempts    int64 `json:"attempts"`
	Failures    int64 `json:"failures"`
	Dropped     int64 `json:"dropped"`
	Queued      int64 `json:"queued"`
	LastSuccess int64 `json:"last_success,omitempty"`
	LastFailure int64 `json:"last_failure,omitempty"`
}

func (p *Provider) ExportStatus() map[string]ExportStatus {
	if p == nil {
		return nil
	}
	out := make(map[string]ExportStatus, len(p.signals))
	for name, h := range p.signals {
		out[name] = ExportStatus{Attempts: h.attempts.Load(), Failures: h.failures.Load(), Dropped: h.dropped.Load(),
			Queued: h.queued.Load(), LastSuccess: h.lastSuccess.Load(), LastFailure: h.lastFailure.Load()}
	}
	return out
}
func (h *exportHealth) collect(m *Snapshot, signal string) {
	a := attribute.String("signal", signal)
	m.Counter("kibikv_otel_export_attempts_total", h.attempts.Load(), a)
	m.Counter("kibikv_otel_export_failures_total", h.failures.Load(), a)
	m.Gauge("kibikv_otel_export_inflight", float64(h.inflight.Load()), a)
	m.Durations("kibikv_otel_export_duration_seconds", &h.duration, a)
	if h.capacity > 0 {
		m.Gauge("kibikv_otel_queue_depth", float64(h.queued.Load()), a)
		m.Gauge("kibikv_otel_queue_capacity", float64(h.capacity), a)
		m.Counter("kibikv_otel_queue_dropped_total", h.dropped.Load(), a)
	}
}

type metricExporter struct {
	sdkmetric.Exporter
	health *exportHealth
}

func (e metricExporter) Export(ctx context.Context, b *metricdata.ResourceMetrics) error {
	start := e.health.start(0)
	return e.health.finish(start, e.Exporter.Export(ctx, b))
}

type spanProcessor struct {
	sdktrace.SpanProcessor
	health *exportHealth
}

func (p spanProcessor) OnEnd(s sdktrace.ReadOnlySpan) {
	if s.SpanContext().IsSampled() && p.health.reserve() {
		p.SpanProcessor.OnEnd(s)
	}
}

type spanExporter struct {
	sdktrace.SpanExporter
	health *exportHealth
}

func (e spanExporter) ExportSpans(ctx context.Context, b []sdktrace.ReadOnlySpan) error {
	start := e.health.start(len(b))
	return e.health.finish(start, e.SpanExporter.ExportSpans(ctx, b))
}

type logProcessor struct {
	sdklog.Processor
	health *exportHealth
}

func (p logProcessor) OnEmit(ctx context.Context, r *sdklog.Record) error {
	if !p.health.reserve() {
		return nil
	}
	err := p.Processor.OnEmit(ctx, r)
	if err != nil {
		p.health.queued.Add(-1)
		p.health.dropped.Add(1)
	}
	return err
}

type logExporter struct {
	sdklog.Exporter
	health *exportHealth
}

func (e logExporter) Export(ctx context.Context, b []sdklog.Record) error {
	start := e.health.start(len(b))
	return e.health.finish(start, e.Exporter.Export(ctx, b))
}
