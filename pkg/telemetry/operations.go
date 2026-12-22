package telemetry

import (
	"context"
	"net/http"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/log"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// Begin 用于控制面和独立工具的固定操作名，参数和原始错误不进入 OTLP。
func (p *Provider) Begin(ctx context.Context, operation string) func(bool) {
	if p == nil {
		return func(bool) {}
	}
	start := time.Now()
	var span trace.Span
	if p.tracer != nil {
		ctx, span = p.tracer.Start(ctx, operation)
	}
	return func(ok bool) {
		attrs := []attribute.KeyValue{attribute.String("operation", operation), attribute.Bool("success", ok)}
		p.operations.Record(ctx, time.Since(start).Seconds(), metric.WithAttributes(attrs...))
		if !ok {
			p.Event(ctx, "operation.failed", true, log.String("operation", operation))
		}
		if span != nil {
			span.SetAttributes(attrs...)
			if !ok {
				span.SetStatus(codes.Error, "")
			}
			span.End()
		}
	}
}

// 完成后异步创建历史跨度，不将客户端上下文或请求缓冲区带到后台。
func (p *Provider) Completed(start, end time.Time, name string, failed bool, fields ...attribute.KeyValue) {
	if p == nil {
		return
	}
	ctx := context.Background()
	var span trace.Span
	if p.tracer != nil {
		ctx, span = p.tracer.Start(ctx, name, trace.WithTimestamp(start), trace.WithSpanKind(trace.SpanKindServer), trace.WithAttributes(fields...))
	}
	if failed {
		p.Event(ctx, "proxy.request.failed", true, log.String("operation", name))
		if span != nil {
			span.SetStatus(codes.Error, "")
		}
	}
	if span != nil {
		span.End(trace.WithTimestamp(end))
	}
}

type response struct {
	http.ResponseWriter
	code int
}

func (w *response) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *response) WriteHeader(code int) {
	if w.code == 0 && (code >= 200 || code == 101) {
		w.code = code
	}
	w.ResponseWriter.WriteHeader(code)
}
func (w *response) Write(b []byte) (int, error) {
	if w.code == 0 {
		w.code = 200
	}
	return w.ResponseWriter.Write(b)
}
func (w *response) Flush() {
	if w.code == 0 {
		w.code = 200
	}
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

// HTTP 只收集注册模板。不得把原始 URL、签名、请求头、来源 IP 或查询参数传给 SDK。
func (p *Provider) HTTP(next http.Handler) http.Handler {
	if p == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		method := r.Method
		switch method {
		case "GET", "POST", "PUT", "HEAD", "PATCH", "DELETE", "OPTIONS":
		default:
			method = "OTHER"
		}
		ctx := r.Context()
		var span trace.Span
		if p.tracer != nil {
			propagator := propagation.TraceContext{}
			ctx = propagator.Extract(ctx, propagation.MapCarrier{"traceparent": r.Header.Get("Traceparent")})
			ctx, span = p.tracer.Start(ctx, method, trace.WithSpanKind(trace.SpanKindServer))
			r = r.WithContext(ctx)
			// 转发代理会克隆该请求。仅传递当前跨度，不携带外部 tracestate。
			r.Header = r.Header.Clone()
			if r.Header == nil {
				r.Header = make(http.Header)
			}
			r.Header.Del("Tracestate")
			propagator.Inject(ctx, propagation.HeaderCarrier(r.Header))
		}
		rw := &response{ResponseWriter: w}
		defer func() {
			route := strings.TrimPrefix(r.Pattern, method+" ")
			if route == "" {
				route = "unmatched"
			}
			status := rw.code
			if status == 0 {
				status = 200
			}
			fields := []attribute.KeyValue{attribute.String("http.request.method", method), attribute.String("http.route", route), attribute.Int("http.response.status_code", status)}
			p.requests.Record(ctx, time.Since(start).Seconds(), metric.WithAttributes(fields...))
			if status >= 400 {
				p.Event(ctx, "http.request.failed", true, log.String("route", route), log.Int("status", status))
			}
			if span != nil {
				span.SetName(method + " " + route)
				span.SetAttributes(fields...)
				if status >= 500 {
					span.SetStatus(codes.Error, "")
				}
				span.End()
			}
		}()
		next.ServeHTTP(rw, r)
	})
}
