package proxy

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

func TestReactorCloseCancelsBlockedHandshake(t *testing.T) {
	backend := newReactorGateServer(t)
	release := make(chan struct{})
	defer close(release)
	backend.set(func([]string) *redis.Resp { return RespOK }, func([]string) <-chan struct{} { return release })
	router := newReactorTestRouter(t, backend.Addr(), func(c *Config) {
		c.BackendAuthPassword = "secret"
		c.BackendRecvTimeout.Set(0)
	})
	engine, addr := startReactorEngine(t, router, reactorOptions{})
	rt := reactorOf(t, engine)
	c := dialReactorTest(t, addr)
	c.send("GET", "auth:wait")
	waitFor(t, "等待 AUTH 握手", 3*time.Second, func() bool {
		var dialing bool
		inspect(t, rt, func() {
			be := rt.backends[backendKey{addr: backend.Addr()}]
			dialing = be != nil && be.dialing && be.outstanding() == 1
		})
		return dialing && len(backend.commands()) > 0
	})
	done := make(chan struct{})
	go func() { engine.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("关闭 Reactor 时仍在等待后端 AUTH")
	}
	if router.backendCtx.Err() != nil {
		t.Fatal("关闭独立引擎影响了 Router 的共享后端")
	}
}

func TestReactorProxyCloseReleasesSlotFence(t *testing.T) {
	backend := newReactorGateServer(t)
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	backend.set(nil, func([]string) <-chan struct{} { return release })
	router := newReactorTestRouter(t, backend.Addr(), func(c *Config) { c.BackendRecvTimeout.Set(0) })
	engine, addr := startReactorEngine(t, router, reactorOptions{})
	proxy := newBareProxy(t)
	proxy.router, proxy.reactor = router, engine
	c := dialReactorTest(t, addr)
	key := "reactor:close"
	slot := int(Hash([]byte(key)) % MaxSlotNum)
	c.send("GET", key)
	waitFor(t, "等待后端读请求", 3*time.Second, func() bool {
		return len(backend.commands()) > 0 && router.slots[slot].inflightTotal() == 1
	})
	filled := make(chan error, 1)
	go func() { filled <- proxy.FillSlot(&models.Slot{Id: slot, Locked: true}) }()
	waitUntil(t, func() bool { return router.slots[slot].state.Load().locked })
	closed := make(chan error, 1)
	go func() { closed <- proxy.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		unblock()
		t.Fatal("Reactor 等待后端回包阻塞了切换 slot 和关停")
	}
	if err := <-filled; err != nil || router.slots[slot].inflightTotal() != 0 {
		t.Fatalf("旧请求的 slot 计数未归还 %v", err)
	}
}

func TestReactorRejectsConnectionsPostedAfterShutdown(t *testing.T) {
	rt := &reactor{poller: newProbePoller()}
	rt.shutdown()
	for _, kind := range []reactorMsgKind{msgAccept, msgDial} {
		c, peer := net.Pipe()
		defer c.Close()
		defer peer.Close()
		if kind == msgAccept {
			rt.post(reactorMsg{kind: kind, conn: c})
		} else {
			rt.post(reactorMsg{kind: kind, rc: &reactorConn{nc: c}})
		}
		peer.SetReadDeadline(time.Now().Add(250 * time.Millisecond))
		if _, err := peer.Read(make([]byte, 1)); err != io.EOF {
			t.Errorf("关停后到达的连接未释放 kind=%d err=%v", kind, err)
		}
	}
	if len(rt.inbox) != 0 {
		t.Fatalf("关闭后仍滞留 %d 条消息", len(rt.inbox))
	}
	if rt.call(func() { t.Error("关停后执行了回调") }) {
		t.Fatal("关停后接受了同步回调")
	}
}

func TestReactorStartAfterClose(t *testing.T) {
	router := NewRouter(newProxyConfig())
	defer router.Close()
	ln := backendListener(t)
	e, err := newReactorEngine(router.config, router, nil, reactorOptions{
		reactors: 1, listeners: []net.Listener{ln},
		poller: func() (reactorPoller, error) { return newProbePoller(), nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	e.Close()
	if err := e.start(); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("关闭后仍允许启动 %v", err)
	}
	if err := ln.SetDeadline(time.Now()); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("未关闭引擎持有的监听器 %v", err)
	}
}

func TestReactorLateDialDoesNotReplaceNewBackend(t *testing.T) {
	rt := newReactor(&reactorEngine{config: newProxyConfig()}, 0, newProbePoller())
	defer rt.shutdown()
	key := backendKey{addr: "127.0.0.1:6380"}
	old, current := newReactorBackend(rt, key), newReactorBackend(rt, key)
	current.dialing = true
	rt.backends[key] = current
	nc, peer := net.Pipe()
	defer peer.Close()
	late := &reactorConn{nc: nc}
	defer late.Close()
	rt.onDial(old, late, nil)
	rt.onDial(old, nil, net.ErrClosed)
	if !late.closed || current.conn != nil || !current.dialing || current.dialFails != 0 {
		t.Fatal("旧拨号的成功或失败回执干扰了新后端")
	}
}

func TestReactorDropCancelsHandshake(t *testing.T) {
	ln := backendListener(t)
	cfg := newProxyConfig()
	cfg.BackendRecvTimeout.Set(0)
	cfg.BackendAuthPassword = "secret"
	e := &reactorEngine{config: cfg, ctx: context.Background()}
	rt := newReactor(e, 0, newProbePoller())
	defer rt.shutdown()
	be := rt.backend(ln.Addr().String(), 0)
	peer := acceptBackend(t, ln)
	if r, err := peer.Decode(); err != nil || len(r.Array) == 0 || string(r.Array[0].Value) != "AUTH" {
		t.Fatalf("没有进入后端握手 %v %v", r, err)
	}
	rt.dropBackend(be, nil, true)
	done := make(chan struct{})
	go func() { e.dialWG.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("已删除的后端仍在等待握手")
	}
	rt.drainInbox()
	if _, err := peer.Decode(); err == nil || redis.IsTimeout(err) || len(rt.backends) != 0 || len(rt.byFD) != 0 {
		t.Fatalf("删除后仍有连接或注册项 %v", err)
	}
}
