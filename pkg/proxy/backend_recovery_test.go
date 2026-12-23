package proxy

import (
	"net"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

func backendListener(t *testing.T) *net.TCPListener {
	t.Helper()
	ln, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	return ln
}

func acceptBackend(t *testing.T, ln *net.TCPListener) *redis.Conn {
	t.Helper()
	ln.SetDeadline(time.Now().Add(2 * time.Second))
	sock, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	c := redis.NewConn(sock, 4096, 4096)
	c.ReaderTimeout = 2 * time.Second
	t.Cleanup(func() { c.Close() })
	return c
}

func TestBackendConnReconnectsAfterLostReply(t *testing.T) {
	ln := backendListener(t)
	bc := NewBackendConn(ln.Addr().String(), 0, newProxyConfig())
	defer bc.Close()
	first := acceptBackend(t, ln)
	write := newRequest()
	write.Multi = redisMultiBulk("INCR", "counter")
	bc.PushBack(write)
	if _, err := first.Decode(); err != nil {
		t.Fatal(err)
	}
	first.Close()
	waitBatch(t, write)
	if write.Err == nil {
		t.Fatal("回执丢失不能视为写入成功")
	}

	// 无需另一个业务请求或保活包来触发重连。新连接只应收到新的命令。
	second := acceptBackend(t, ln)
	read := newRequest()
	read.Multi = redisMultiBulk("GET", "counter")
	bc.PushBack(read)
	cmd, err := second.Decode()
	if err != nil || len(cmd.Array) != 2 || string(cmd.Array[0].Value) != "GET" {
		t.Fatalf("重连后首条命令 = %v, err = %v", cmd, err)
	}
	if err := second.Encode(redis.NewBulkBytes([]byte("1")), true); err != nil {
		t.Fatal(err)
	}
	waitBatch(t, read)
	if read.Err != nil || read.Resp == nil || string(read.Resp.Value) != "1" {
		t.Fatalf("重连后读失败 %v, %v", read.Resp, read.Err)
	}
}

func TestBackendConnCloseInterruptsHandshakeAndPipeline(t *testing.T) {
	for db, name := range []string{"pipeline", "select"} {
		t.Run(name, func(t *testing.T) {
			cfg := newProxyConfig()
			cfg.BackendRecvTimeout.Set(0)
			cfg.BackendMaxPipeline = 0
			ln := backendListener(t)
			bc := NewBackendConn(ln.Addr().String(), db, cfg)
			defer bc.Close()
			peer := acceptBackend(t, ln)
			reqs := burstRequests(4)
			for _, r := range reqs {
				bc.PushBack(r)
			}
			// 等到 SELECT 或第一条 GET 真正抵达，再让服务端一直不回包。
			if _, err := peer.Decode(); err != nil {
				t.Fatal(err)
			}
			bc.Close()
			finished := make(chan struct{})
			go func() {
				for _, r := range reqs {
					r.Batch.Wait()
				}
				close(finished)
			}()
			select {
			case <-finished:
			case <-time.After(2 * time.Second):
				t.Fatal("关闭后在途请求仍在等待后端回复")
			}
			for _, r := range reqs {
				if r.Err != ErrBackendConnReset {
					t.Fatalf("关闭后收到 %v, 期望 ErrBackendConnReset", r.Err)
				}
			}
			// 建连阶段的请求可能还在队列，必须另外确认握手连接也被关闭。
			for {
				_, err := peer.Decode()
				if err != nil {
					if redis.IsTimeout(err) {
						t.Fatalf("连接未关闭 %v", err)
					}
					break
				}
			}
		})
	}
}

func TestProxyCloseInterruptsBackendBehindSlotFence(t *testing.T) {
	cfg := newProxyConfig()
	cfg.BackendRecvTimeout.Set(0)
	proxy := newBareProxy(t)
	proxy.router = NewRouter(cfg)
	ln := backendListener(t)
	slot := &models.Slot{Id: 0, BackendAddr: ln.Addr().String()}
	if err := proxy.FillSlot(slot); err != nil {
		t.Fatal(err)
	}
	req := newRequest()
	req.Multi = redisMultiBulk("PING")
	if err := proxy.router.dispatchSlot(req, 0); err != nil {
		t.Fatal(err)
	}
	peer := acceptBackend(t, ln)
	if _, err := peer.Decode(); err != nil {
		t.Fatal(err)
	}
	// FillSlot 已持有 Proxy 与 Router 的锁，正在等待旧路由上的请求。
	filled := make(chan error, 1)
	go func() { filled <- proxy.FillSlot(&models.Slot{Id: 0, Locked: true}) }()
	waitUntil(t, func() bool { return proxy.router.slots[0].state.Load().locked })
	closed := make(chan error, 1)
	go func() { closed <- proxy.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("关闭被无超时的后端请求和 slot 屏障互相阻塞")
	}
	if err := <-filled; err != nil {
		t.Fatal(err)
	}
	waitBatch(t, req)
	if req.Err == nil || proxy.router.slots[0].inflightTotal() != 0 {
		t.Fatal("在途请求或 slot 计数未正确释放")
	}
}
