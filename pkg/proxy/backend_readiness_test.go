package proxy

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
)

func TestKeepAliveDispatcherFullDoesNotBlockReader(t *testing.T) {
	d := newKeepAliveDispatcher()
	d.Start()
	defer d.Close()
	entered, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	d.dispatch(func() { close(entered); <-release })
	<-entered
	for range cap(d.queue) {
		d.dispatch(func() {})
	}
	done := make(chan struct{})
	go d.dispatch(func() { close(done) })
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("回调队列已满时阻塞了后端读协程")
	}
}

func TestKeepAliveDispatcherDoesNotCarryOverCallbacks(t *testing.T) {
	d := newKeepAliveDispatcher()
	d.Start()
	defer d.Close()
	entered, release := make(chan struct{}), make(chan struct{})
	d.dispatch(func() {
		close(entered)
		<-release
		panic("stop dispatcher")
	})
	<-entered
	stale := make(chan struct{})
	d.dispatch(func() { close(stale) })
	close(release)
	waitUntil(t, d.dead.IsTrue)
	d.Close()
	d.Start()
	done := make(chan struct{})
	d.dispatch(func() { close(done) })
	<-done
	select {
	case <-stale:
		t.Fatal("新一轮 dispatcher 执行了旧队列的回调")
	default:
	}
}

func TestBackendRequiresHandshakeOK(t *testing.T) {
	for _, rejected := range []string{"AUTH", "SELECT"} {
		t.Run(rejected, func(t *testing.T) {
			s := redistest.NewServer(t, func(args []string) *redistest.Resp {
				if strings.EqualFold(args[0], rejected) {
					return redistest.String("QUEUED")
				}
				return redistest.OK()
			})
			cfg := newProxyConfig()
			cfg.BackendAuthPassword = "secret"
			bc := NewBackendConn(s.Addr(), 2, cfg)
			defer bc.Close()
			r := newRequest()
			r.Multi = redisMultiBulk("SET", "key", "value")
			bc.PushBack(r)
			waitBatch(t, r)
			if r.Err == nil || bc.IsConnected() || s.CountCommand("SET") != 0 || s.CountCommand(rejected) == 0 {
				t.Fatalf("%s 未确认仍允许写入 err=%v", rejected, r.Err)
			}
			if rejected == "AUTH" && s.CountCommand("SELECT") != 0 {
				t.Fatal("认证未确认就继续切库")
			}
		})
	}
}

func probeBarrier(t *testing.T, bc *BackendConn) {
	t.Helper()
	r := newRequest()
	r.Multi = redisMultiBulk("PING")
	bc.PushBack(r)
	waitBatch(t, r)
	if r.Err != nil {
		t.Fatal(r.Err)
	}
}

func TestBackendRecoveryRequiresReadyInfo(t *testing.T) {
	for _, tc := range []struct {
		name, info string
		ready      bool
	}{
		{"empty", "", false},
		{"missing-loading", "role:master\r\n", false},
		{"malformed-loading", "role:master\r\nloading:unknown\r\n", false},
		{"missing-link", "role:slave\r\nloading:0\r\n", false},
		{"malformed-link", "loading:0\r\nmaster_link_status:pending\r\n", false},
		{"unknown-role", "loading:0\r\nrole:other\r\n", false},
		{"primary", "role:master\r\nloading:0\r\n", true},
		{"replica", "role:slave\r\nloading:0\r\nmaster_link_status:up\r\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := redistest.NewServer(t, func(args []string) *redistest.Resp {
				if args[0] == "INFO" {
					return redistest.Bulk(tc.info)
				}
				return redistest.String("PONG")
			})
			bc := NewBackendConn(s.Addr(), 0, newProxyConfig())
			defer bc.Close()
			waitUntil(t, bc.IsConnected)
			bc.observeErrorFrame([]byte("LOADING data"))
			if !bc.KeepAlive() {
				t.Fatal("探测未入队")
			}
			probeBarrier(t, bc)
			if bc.IsConnected() != tc.ready || s.CountCommand("INFO") != 1 {
				t.Fatalf("恢复判定不符 connected=%v info=%q", bc.IsConnected(), tc.info)
			}
		})
	}
}

func TestBackendRecoverySlowProbeDoesNotBlockPeers(t *testing.T) {
	stop := startKeepAliveCallbacks()
	defer stop()
	release := make(chan struct{})
	defer close(release)
	backend := func(slow bool) (*BackendConn, *redistest.Server) {
		s := redistest.NewServer(t, func(args []string) *redistest.Resp {
			if slow {
				<-release
			}
			return redistest.Bulk("role:master\r\nloading:0\r\n")
		})
		cfg := newProxyConfig()
		cfg.BackendRecvTimeout.Set(0)
		bc := NewBackendConn(s.Addr(), 0, cfg)
		waitUntil(t, bc.IsConnected)
		bc.observeErrorFrame([]byte("LOADING data"))
		return bc, s
	}
	slow, held := backend(true)
	defer slow.Close()
	fast, ready := backend(false)
	defer fast.Close()
	if !slow.KeepAlive() {
		t.Fatal("慢节点探测未启动")
	}
	waitUntil(t, func() bool { return held.CountCommand("INFO") == 1 })
	if !fast.KeepAlive() {
		t.Fatal("健康节点探测未启动")
	}
	waitUntil(t, func() bool { return ready.CountCommand("INFO") == 1 })
	deadline := time.Now().Add(time.Second)
	for !fast.IsConnected() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if !fast.IsConnected() {
		t.Error("健康节点等待无关的慢探测")
	}
	if slow.KeepAlive() {
		t.Error("前一个探测未返回就重复发送 INFO")
	}
}

func TestBackendRecoveryIgnoresObsoleteProbe(t *testing.T) {
	stop := startKeepAliveCallbacks()
	defer stop()
	release := make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()
	keepAliveCallbacks.value.dispatch(func() { <-release })
	s := redistest.NewServer(t, func(args []string) *redistest.Resp {
		if args[0] == "INFO" {
			return redistest.Bulk("role:master\r\nloading:0\r\n")
		}
		return redistest.String("PONG")
	})
	bc := NewBackendConn(s.Addr(), 0, newProxyConfig())
	defer bc.Close()
	waitUntil(t, bc.IsConnected)
	bc.observeErrorFrame([]byte("LOADING data"))
	if !bc.KeepAlive() {
		t.Fatal("探测未入队")
	}
	probeBarrier(t, bc)
	// 旧的成功回复还在回调队列中，此时又收到了更新的失败。
	bc.observeErrorFrame([]byte("MASTERDOWN unavailable"))
	resume()
	done := make(chan struct{})
	keepAliveCallbacks.value.dispatch(func() { close(done) })
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("回调未完成")
	}
	if bc.IsConnected() {
		t.Fatal("旧探测覆盖了新的 MASTERDOWN")
	}
}
