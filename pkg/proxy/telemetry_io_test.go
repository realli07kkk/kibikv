package proxy

import (
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/internal/oteltest"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

func TestOTelBackendTimeoutAndRetry(t *testing.T) {
	recv := oteltest.Start(t)
	a := newReactorGateServer(t)
	a.set(func(args []string) *redis.Resp {
		if args[0] == "GET" {
			return nil
		}
		return RespOK
	}, nil)
	cfg := newProxyConfig()
	cfg.ProxyAddr = "127.0.0.1:0"
	cfg.BackendRecvTimeout.Set(100 * time.Millisecond)
	s, addr := openStartedProxy(t, cfg)
	defer s.Close()
	fillReactorSlot(t, s.router, a.Addr(), "private")
	c := dialReactorTest(t, addr)
	c.send("GET", "private")
	if !c.reply().IsError() {
		t.Fatal("expected backend timeout")
	}
	// retries 在拨号前递增，握手完成后才会记录建连耗时。回读成功后再关闭导出器。
	a.set(func([]string) *redis.Resp { return redis.NewBulkBytes([]byte("reconnected")) }, nil)
	c.send("GET", "private")
	if got := c.replyValue(); got != "reconnected" {
		t.Fatalf("重连后回读失败 %q", got)
	}
	s.Close()
	recv.Close()
	if recv.HistogramCount("kibikv_proxy_backend_connect_duration_seconds") < 2 || recv.Sum("kibikv_proxy_backend_timeouts_total") < 1 || recv.Sum("kibikv_proxy_backend_retries_total") < 1 {
		t.Fatalf("missing timeout or reconnect: connects=%d timeouts=%v retries=%v", recv.HistogramCount("kibikv_proxy_backend_connect_duration_seconds"), recv.Sum("kibikv_proxy_backend_timeouts_total"), recv.Sum("kibikv_proxy_backend_retries_total"))
	}
	if recv.Contains("private") || recv.Contains(a.Addr()) {
		t.Fatal("raw backend fields")
	}
}

func TestOTelReactorLoopAndBackpressure(t *testing.T) {
	recv := oteltest.Start(t)
	s, _ := openStartedProxy(t, newProxyConfig())
	defer s.Close()
	e, addr := startReactorEngine(t, s.router, reactorOptions{})
	defer e.Close()
	rt := reactorOf(t, e)
	c := dialReactorTest(t, addr)
	c.send("SELECT", "0")
	if c.reply().IsError() {
		t.Fatal("select")
	}
	var paused, resumed bool
	var firstSweep time.Time
	if !rt.call(func() {
		firstSweep = rt.sweepAt
		if len(rt.order) != 1 {
			return
		}
		client := rt.order[0]
		prev := client.readyBytes
		client.readyBytes = client.writeHighWater
		rt.updateInterest(client)
		paused = rt.metrics.paused.Load() == 1
		client.readyBytes = prev
		rt.updateInterest(client)
		resumed = rt.metrics.paused.Load() == 0
	}) || !paused || !resumed {
		t.Fatal("write pause transition")
	}
	waitFor(t, "reactor sweep", 3*time.Second, func() bool {
		// 每轮定时扫描都会发布快照，至少运行到第二轮才能得到滞后样本。
		var next time.Time
		return rt.call(func() { next = rt.sweepAt }) && next.After(firstSweep)
	})
	e.Close()
	s.Close()
	recv.Close()
	if recv.HistogramCount("kibikv_reactor_loop_duration_seconds") == 0 || recv.HistogramCount("kibikv_reactor_loop_lag_seconds") == 0 || recv.HistogramCount("kibikv_reactor_write_pause_duration_seconds") != 1 || recv.Sum("kibikv_reactor_write_pauses_total") != 1 {
		t.Fatal("missing loop and pause metrics")
	}
	if len(recv.Metrics["kibikv_reactor_queue_depth"].GetGauge().GetDataPoints()) != 4 {
		t.Fatal("missing queue")
	}
	for _, k := range []string{"slow_queue_depth", "slow_queue_capacity", "write_paused_clients", "pending_output_bytes"} {
		m := recv.Metrics["kibikv_reactor_"+k]
		if m.GetGauge() == nil || m.GetUnit() == "" {
			t.Error("missing reactor gauge", k)
		}
	}
	for _, k := range []string{"write_would_block_total", "slow_disconnects_total", "slow_rejected_total"} {
		if !recv.Metrics["kibikv_reactor_"+k].GetSum().GetIsMonotonic() {
			t.Error("missing reactor counter", k)
		}
	}
}
