package proxy

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/realli07kkk/kibikv/pkg/telemetry"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// 只复制固定命令名、结果分类和阶段时间，不持有原始帧、键、后端地址或会话。
type proxySample struct {
	start, end             time.Time
	command, outcome, code string
	backend                bool
	durations              [6]int64
}

type proxyTelemetry struct {
	costs                      requestCosts
	shared, dedicated, reactor backendMetrics
	engine                     atomic.Pointer[reactorEngine]
	rpc                        telemetry.Coordinator
	every                      int
	queue                      chan proxySample
	dropped                    atomic.Uint64
}

func (s *Proxy) startTelemetry() error {
	x := new(proxyTelemetry)
	var active atomic.Pointer[proxyTelemetry]
	p, err := telemetry.Open("proxy", s.config.ProductName, func(m *telemetry.Snapshot) {
		s.collectTelemetry(m)
		if v := active.Load(); v != nil {
			v.collectIO(m)
			v.costs.collect(m)
			if _, ok := s.registry().(telemetry.RPCObserver); ok {
				v.rpc.Collect(m)
			}
		}
		m.Counter("kibikv_proxy_samples_dropped_total", int64(x.dropped.Load()))
	})
	if err != nil {
		return err
	}
	s.otel = p
	if x.every = p.SampleEvery(); x.every > 0 {
		x.queue = make(chan proxySample, 1024)
		s.router.latency.export = x
		s.startBackground("proxy telemetry", func() { x.consume(s.ctx, p) })
	}
	if p.MetricsEnabled() {
		s.router.metrics = x
		s.router.pool.primary.metrics = &x.shared
		s.router.pool.replica.metrics = &x.shared
		active.Store(x)
	}
	return nil
}

func (x *proxyTelemetry) submit(start, end time.Time, r SlowRequest) {
	sample := proxySample{start: start, end: end, command: r.Command, outcome: r.Outcome, code: r.ErrorCode, backend: r.Branches > 0,
		durations: [6]int64{r.Total, r.Route, r.Queue, r.RoundTrip, r.OrderedWait, r.Write}}
	select {
	case x.queue <- sample:
	default:
		x.dropped.Add(1)
	}
}

func (x *proxyTelemetry) consume(ctx context.Context, p *telemetry.Provider) {
	duration := p.Duration("kibikv_proxy_request_duration_seconds")
	record := func(r proxySample) {
		attrs := []attribute.KeyValue{attribute.String("command", r.command), attribute.String("outcome", r.outcome), attribute.Int("sample_every", x.every)}
		for i, stage := range [...]string{"total", "route", "queue", "roundtrip", "ordered_wait", "write"} {
			if !r.backend && (stage == "queue" || stage == "roundtrip" || stage == "ordered_wait") {
				continue
			}
			seconds := float64(r.durations[i]) / 1e6
			duration.Record(ctx, seconds, metric.WithAttributes(attrs[0], attribute.String("stage", stage)))
			attrs = append(attrs, attribute.Float64("kibikv."+stage+"_seconds", seconds))
		}
		failed := r.outcome != "ok" && r.outcome != "local_ok"
		if failed {
			attrs = append(attrs, attribute.String("error.type", r.code))
		}
		p.Completed(r.start, r.end, "redis "+r.command, failed, attrs...)
	}
	for {
		select {
		case r := <-x.queue:
			record(r)
		case <-ctx.Done():
			// 关闭时只排空已入队的有限批次。仍在结束的会话不会写到已关闭的通道。
			for range len(x.queue) {
				record(<-x.queue)
			}
			if n := x.dropped.Load(); n > 0 {
				p.Event(ctx, "proxy.samples.dropped", true, attribute.Int64("count", int64(n)))
			}
			return
		}
	}
}

func (d *Router) collectMasterIdentity(m *telemetry.Snapshot) {
	d.masterProbe.Collect(m)
	d.mu.RLock()
	pending, recovered := len(d.aliasChecks), d.aliasRecoveries
	d.mu.RUnlock()
	m.Gauge("kibikv_ha_identity_pending_groups", float64(pending))
	m.Counter("kibikv_ha_identity_recovered_total", recovered)
}

// 复用计数器，保持原有统计刷新和重置语义。对应 Core 的速率为不同指标。
func (s *Proxy) collectTelemetry(m *telemetry.Snapshot) {
	x := s.Stats(StatsCmds | StatsRuntime)
	s.router.collectMasterIdentity(m)
	if r := x.Registration; r != nil {
		registered := 0.
		if r.Registered {
			registered = 1
		}
		m.Gauge("kibikv_coordinator_registered", registered)
		m.Gauge("kibikv_coordinator_lease_ttl_seconds", float64(r.EstimatedTTL))
		if r.LastKeepAliveUnix > 0 {
			m.Gauge("kibikv_coordinator_keepalive_age_seconds", float64(max(0, time.Now().Unix()-r.LastKeepAliveUnix)))
		}
		m.Counter("kibikv_coordinator_keepalive_responses_total", int64(r.KeepAliveResponses))
		m.Counter("kibikv_coordinator_keepalive_failures_total", int64(r.KeepAliveFailures))
		m.Counter("kibikv_coordinator_registration_retries_total", int64(r.Retries))
		m.Counter("kibikv_coordinator_registration_repairs_total", int64(r.Repairs))
	}
	var v MonitorSnapshot
	s.router.monitorConnections(&v, time.Now())
	m.Counter("kibikv_proxy_requests_total", x.Ops.Total)
	m.Counter("kibikv_proxy_failures_total", x.Ops.Fails)
	m.Counter("kibikv_proxy_redis_errors_total", x.Ops.Redis.Errors)
	m.Counter("kibikv_proxy_connections_total", x.Sessions.Total)
	m.Counter("kibikv_proxy_input_bytes_total", v.Input)
	m.Counter("kibikv_proxy_output_bytes_total", v.Output)
	m.Gauge("kibikv_proxy_connections", float64(x.Sessions.Alive))
	m.Gauge("kibikv_proxy_qps", float64(x.Ops.QPS))
	m.Gauge("kibikv_proxy_cpu_cores", x.Rusage.CPU)
	m.Gauge("kibikv_proxy_rss_bytes", float64(x.Rusage.Mem))
	m.Gauge("kibikv_proxy_heap_bytes", float64(x.Runtime.Heap.Alloc))
	m.Gauge("kibikv_proxy_offheap_bytes", float64(x.Runtime.MemOffheap))
	m.Counter("kibikv_proxy_gc_total", int64(x.Runtime.GC.Num))
	m.Gauge("kibikv_proxy_backend_connections", float64(v.BackendConnections))
	m.Gauge("kibikv_proxy_backend_ready", float64(v.BackendReady))
	m.Gauge("kibikv_proxy_pipeline_pending", float64(v.Pending))
	m.Gauge("kibikv_proxy_pipeline_pending_bytes", float64(x.Pipeline.Live))
	m.Counter("kibikv_proxy_pipeline_rejected_total", int64(x.Pipeline.Rejected))
	m.Counter("kibikv_proxy_pipeline_disconnected_total", int64(x.Pipeline.Disconnected))
	m.Counter("kibikv_proxy_acl_reconnects_total", int64(x.ACLPool.Reconnects))
	for _, o := range x.Ops.Cmd {
		if o == nil || DiagnosticCommand(o.OpStr) == "(unknown)" {
			continue
		}
		cmd := attribute.String("command", o.OpStr)
		m.Counter("kibikv_proxy_command_calls_total", o.Calls, cmd)
		m.Counter("kibikv_proxy_command_errors_total", o.Fails+o.RedisErrType, cmd)
		m.Counter("kibikv_proxy_command_duration_microseconds_total", o.Usecs, cmd)
	}
	if q := x.QPSLimit; q != nil {
		m.Counter("kibikv_proxy_rate_accepted_total", q.Accepted)
		m.Counter("kibikv_proxy_rate_rejected_total", q.Rejected)
	}
	if c := x.HotKeyCache; c != nil {
		m.Counter("kibikv_proxy_cache_hits_total", c.Hits)
		m.Counter("kibikv_proxy_cache_misses_total", c.Misses)
		m.Counter("kibikv_proxy_cache_invalidations_total", c.Invalidations)
	}
	if c := x.CacheUsage; c != nil {
		m.Gauge("kibikv_proxy_cache_resident_bytes", float64(c.Resident))
	}
	if a := x.SessionAuthBruteforce; a != nil {
		m.Counter("kibikv_proxy_auth_failures_total", int64(a.Failures))
	}
	if b := x.Mirror; b != nil {
		m.Gauge("kibikv_proxy_mirror_queued", float64(b.Queued))
		m.Gauge("kibikv_proxy_mirror_queued_bytes", float64(b.QueuedBytes))
		m.Gauge("kibikv_proxy_mirror_inflight", float64(b.Inflight))
		m.Counter("kibikv_proxy_mirror_commands_total", b.Commands)
		m.Counter("kibikv_proxy_mirror_written_total", b.Written)
		m.Counter("kibikv_proxy_mirror_replies_total", b.Replies)
		m.Counter("kibikv_proxy_mirror_redis_errors_total", b.RedisErrors)
		m.Counter("kibikv_proxy_mirror_dropped_total", b.Dropped)
		m.Counter("kibikv_proxy_mirror_lost_total", b.Lost)
		m.Counter("kibikv_proxy_mirror_connect_errors_total", b.ConnectErrors)
		m.Counter("kibikv_proxy_mirror_reconnects_total", b.Reconnects)
	}
}
