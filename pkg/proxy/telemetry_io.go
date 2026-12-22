package proxy

import (
	"errors"
	"net"
	"sync/atomic"
	"time"

	"github.com/realli07kkk/kibikv/pkg/telemetry"
	"go.opentelemetry.io/otel/attribute"
)

// 连接重试只统计新的建连轮次，绝不重放已发出的命令。
type backendMetrics struct {
	connections                                    telemetry.Durations
	failures, retries, connectTimeouts, ioTimeouts atomic.Int64
}

func (b *backendMetrics) begin(retry bool) time.Time {
	if b == nil {
		return time.Time{}
	}
	if retry {
		b.retries.Add(1)
	}
	return time.Now()
}
func (b *backendMetrics) connected(start time.Time, err error) {
	if b == nil {
		return
	}
	b.connections.Observe(time.Since(start))
	if err != nil {
		b.failures.Add(1)
		if isBackendTimeout(err) {
			b.connectTimeouts.Add(1)
		}
	}
}
func isBackendTimeout(err error) bool {
	var e net.Error
	return errors.As(err, &e) && e.Timeout()
}
func (b *backendMetrics) checkIO(err error) {
	if b != nil && err != nil && isBackendTimeout(err) {
		b.ioTimeouts.Add(1)
	}
}
func (b *backendMetrics) collect(m *telemetry.Snapshot, kind string) {
	a := attribute.String("pool", kind)
	m.Durations("kibikv_proxy_backend_connect_duration_seconds", &b.connections, a)
	m.Counter("kibikv_proxy_backend_connect_failures_total", b.failures.Load(), a)
	m.Counter("kibikv_proxy_backend_retries_total", b.retries.Load(), a)
	m.Counter("kibikv_proxy_backend_timeouts_total", b.connectTimeouts.Load(), a, attribute.String("phase", "connect"))
	m.Counter("kibikv_proxy_backend_timeouts_total", b.ioTimeouts.Load(), a, attribute.String("phase", "io"))
}

// 独享连接有多种解码器，统一在底层统计套接字返回的超时。
type measuredDedicated struct {
	net.Conn
	stats *backendMetrics
}

func (c measuredDedicated) Read(p []byte) (int, error) {
	n, e := c.Conn.Read(p)
	c.stats.checkIO(e)
	return n, e
}
func (c measuredDedicated) Write(p []byte) (int, error) {
	n, e := c.Conn.Write(p)
	c.stats.checkIO(e)
	return n, e
}

type reactorMetrics struct {
	loop, lag, pause                            telemetry.Durations
	inbox, ring, backend, parked, bytes, paused atomic.Int64
	pauses, wouldBlock, slowClients, rejected   atomic.Int64
}

// 可变的连接、队列只由所属事件循环访问，导出线程只读原子快照。
func (r *reactorMetrics) collect(m *telemetry.Snapshot, id int) {
	a := attribute.Int("reactor", id)
	m.Durations("kibikv_reactor_loop_duration_seconds", &r.loop, a)
	m.Durations("kibikv_reactor_loop_lag_seconds", &r.lag, a)
	m.Durations("kibikv_reactor_write_pause_duration_seconds", &r.pause, a)
	m.Counter("kibikv_reactor_write_pauses_total", r.pauses.Load(), a)
	m.Counter("kibikv_reactor_write_would_block_total", r.wouldBlock.Load(), a)
	m.Counter("kibikv_reactor_slow_disconnects_total", r.slowClients.Load(), a)
	m.Counter("kibikv_reactor_slow_rejected_total", r.rejected.Load(), a)
	m.Gauge("kibikv_reactor_write_paused_clients", float64(r.paused.Load()), a)
	m.Gauge("kibikv_reactor_pending_output_bytes", float64(r.bytes.Load()), a)
	for _, q := range []struct {
		name  string
		depth int64
	}{
		{"inbox", r.inbox.Load()}, {"client_ring", r.ring.Load()}, {"backend", r.backend.Load()}, {"parked", r.parked.Load()},
	} {
		m.Gauge("kibikv_reactor_queue_depth", float64(q.depth), a, attribute.String("queue", q.name))
	}
}

func (rt *reactor) finishWritePause(c *reactorClient) {
	if rt.metrics != nil && !c.pauseStarted.IsZero() {
		rt.metrics.pause.Observe(time.Since(c.pauseStarted))
		rt.metrics.paused.Add(-1)
		c.pauseStarted = time.Time{}
	}
}

func (x *proxyTelemetry) collectIO(m *telemetry.Snapshot) {
	x.shared.collect(m, "shared")
	x.dedicated.collect(m, "dedicated")
	if e := x.engine.Load(); e != nil {
		x.reactor.collect(m, "reactor")
		m.Gauge("kibikv_reactor_slow_queue_depth", float64(len(e.slow.ch)))
		m.Gauge("kibikv_reactor_slow_queue_capacity", float64(cap(e.slow.ch)))
		for _, rt := range e.reactors {
			rt.metrics.collect(m, rt.id)
		}
	}
	if x.queue != nil {
		m.Gauge("kibikv_proxy_sample_queue_depth", float64(len(x.queue)))
		m.Gauge("kibikv_proxy_sample_queue_capacity", float64(cap(x.queue)))
	}
}
