package proxy

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/internal/oteltest"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

func TestOTelProxyRequests(t *testing.T) {
	for _, engine := range []string{EngineLegacy, EngineReactor} {
		t.Run(engine, func(t *testing.T) {
			recv := oteltest.Start(t)
			t.Setenv("KIBIKV_OTEL_SAMPLE_EVERY", "1")
			cfg := newProxyConfig()
			cfg.ProductAuth = "private-auth"
			cfg.ProxyAddr = "127.0.0.1:0"
			backend := newReactorGateServer(t)
			backend.set(func(args []string) *redis.Resp {
				if args[0] == "GET" {
					return redis.NewError([]byte("WRONGTYPE private-value"))
				}
				return RespOK
			}, nil)
			s, addr := openStartedProxy(t, cfg)
			defer s.Close()
			if engine == EngineReactor {
				// macOS 也用便携轮询器跑 Reactor 请求路径，复用同一导出队列。
				e, a := startReactorEngine(t, s.router, reactorOptions{})
				defer e.Close()
				addr = a
			}
			fillReactorSlot(t, s.router, backend.Addr(), "private-key")
			c := dialProxy(t, addr)
			defer c.Close()
			if resp := proxyCall(t, c, "GET", "private-key"); !resp.IsError() || string(resp.Value) != "WRONGTYPE private-value" {
				t.Fatal(resp)
			}
			if resp := proxyCall(t, c, "SELECT", "0"); resp.IsError() {
				t.Fatal(resp)
			}
			if s.router.latency.summary(time.Now()) != nil {
				t.Fatal("OTLP enabled local diagnostics")
			}
			c.Close()
			s.Close()
			recv.Close()
			recv.CheckAdditions(t, "cost", nil)
			checkWork(t, recv, costSingle, 1, 1, 1, 1)
			if recv.Contains("private-") || recv.Contains(backend.Addr()) {
				t.Fatal("raw request, response or address exported")
			}
			s1, s2 := recv.Spans["redis GET"], recv.Spans["redis SELECT"]
			l := recv.Logs["proxy.request.failed"]
			if s1 == nil || s2 == nil || l == nil || !bytes.Equal(l.SpanId, s1.SpanId) || !recv.Contains("WRONGTYPE") {
				t.Fatal(s1, s2, l)
			}
			h := recv.Metrics["kibikv_proxy_request_duration_seconds"].GetHistogram()
			if len(h.GetDataPoints()) != 9 || !recv.Metrics["kibikv_proxy_requests_total"].GetSum().GetIsMonotonic() {
				t.Fatal("expected 6 remote and 3 local stages", len(h.GetDataPoints()))
			}
		})
	}
}

func TestOTelProxyQueue(t *testing.T) {
	x := &proxyTelemetry{every: 1, queue: make(chan proxySample, 1)}
	d := &latencyRecorder{export: x}
	for range 2 {
		p := d.sample()
		p.ready(&Request{OpStr: "private-command"}, redis.TypeError)
		p.trace.finish(time.Now(), false)
	}
	if x.dropped.Load() != 1 || (<-x.queue).command != "(other)" {
		t.Fatal("queue or command filter")
	}
}

func TestOTelProxyStalledCollector(t *testing.T) {
	oteltest.Start(t)
	t.Setenv("KIBIKV_OTEL_SAMPLE_EVERY", "0")
	t.Setenv("OTEL_METRIC_EXPORT_INTERVAL", "1000")
	t.Setenv("OTEL_TRACES_EXPORTER", "none")
	t.Setenv("OTEL_LOGS_EXPORTER", "none")
	waiting, release := make(chan struct{}), make(chan struct{})
	start := sync.OnceFunc(func() { close(waiting) })
	stop := sync.OnceFunc(func() { close(release) })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start()
		<-release
		w.Header().Set("Content-Type", "application/x-protobuf")
	}))
	defer srv.Close()
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", srv.URL)
	s, addr := openStartedProxy(t, newProxyConfig())
	defer s.Close()
	defer stop()
	if s.router.latency.sample() != nil {
		t.Fatal("unexpected sampling")
	}
	select {
	case <-waiting:
	case <-time.After(5 * time.Second):
		t.Fatal("missing OTLP request")
	}
	c := dialReactorTest(t, addr)
	if err := c.c.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	c.sendRaw(rawRespCommand("SELECT", "0"))
	if resp := c.reply(); resp.IsError() {
		t.Fatal(resp)
	}
}
