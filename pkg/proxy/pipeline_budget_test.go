package proxy

import (
	"bytes"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
)

func TestPipelinePausesOnlySlowClient(t *testing.T) {
	for _, mode := range []string{"raw", "ast", "resp3", "split", "merged"} {
		t.Run(mode, func(t *testing.T) {
			big := redis.NewBulkBytes(bytes.Repeat([]byte("v"), 128<<10))
			srv := newReactorGateServer(t)
			srv.set(func(a []string) *redis.Resp {
				if a[0] == "HELLO" {
					return &redis.Resp{Type: redis.TypeMap, Array: []*redis.Resp{bulkReply("proto"), intReply(3)}}
				}
				if a[0] == "MGET" {
					if len(a) == 2 {
						if a[1] == "large" {
							return arrayReply(big)
						}
						return arrayReply(bulkReply("small"))
					}
					return arrayReply(big, bulkReply("small"))
				}
				if len(a) > 1 && a[1] == "large" {
					return big
				}
				return RespOK
			}, nil)
			d := newTestRouterWith(t, srv.Addr(), func(c *Config) {
				c.SessionPipelineBytes = 96 << 10
				c.ProxyRawPassthrough = mode != "ast"
				c.ProxyMultiKeyAggregate = mode == "merged"
				c.RESP3Enabled = true
			})
			slow, healthy := newWireSession(t, d, nil), newWireSession(t, d, nil)
			if mode == "resp3" {
				slow.send(rawRespCommand("HELLO", "3"))
				// HELLO 3 的响应为 map。只读完该帧，不改变后续业务命令的格式。
				budget := 1 << 20
				if _, err := slow.dec.DecodeRESP3(&budget); err != nil {
					t.Fatal(err)
				}
			}
			cmd := rawRespCommand("GET", "large")
			if mode == "merged" || mode == "split" {
				cmd = rawRespCommand("MGET", "large", "small")
			}
			slow.send(cmd)
			waitUntil(t, func() bool { return slow.session.pipeline.output.Load() >= 128<<10 })
			done := make(chan error, 1)
			go func() { _, e := slow.conn.Write(rawRespCommand("GET", "after")); done <- e }()
			waitUntil(t, func() bool { return slow.session.pipeline.paused.Load() })
			if got := string(healthy.roundTrip(rawRespCommand("GET", "healthy"))); got != "+OK\r\n" {
				t.Fatal(got)
			}
			for _, cmd := range srv.commands() {
				if len(cmd) > 1 && cmd[1] == "after" {
					t.Fatal("超过高水位仍下发")
				}
			}
			if got := slow.readN(1); !bytes.Contains(got, big.Value) {
				t.Fatal("大回复截断")
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if got := string(slow.readN(1)); got != "+OK\r\n" {
				t.Fatal(got)
			}
			waitUntil(t, func() bool { return d.pipeline.live.Load() == 0 })
			if st := d.pipeline.snapshot(d.config); st.Pauses == 0 || st.Disconnected != 0 || st.Peak < 128<<10 {
				t.Fatal(st)
			}
		})
	}
}

func TestPipelineBurstIsolation(t *testing.T) {
	for _, raw := range []bool{false, true} {
		t.Run(fmt.Sprintf("raw=%v", raw), func(t *testing.T) {
			startRawBufferTracking(t)
			gate := make(chan struct{})
			value := redis.NewBulkBytes(make([]byte, 96<<10))
			srv := redistest.NewServer(t, func(args []string) *redis.Resp {
				if len(args) > 1 && args[1] == "slow" {
					<-gate
					return value
				}
				return RespOK
			})
			d := newTestRouterWith(t, srv.Addr(), func(c *Config) { c.SessionPipelineBytes = 96 << 10; c.ProxyRawPassthrough = raw })
			w := newWireSession(t, d, nil)
			w.send(bytes.Repeat(rawRespCommand("GET", "slow"), 8))
			waitUntil(t, func() bool { return d.slots[aggSlot("slow")].inflightTotal() == 8 })
			close(gate)
			waitUntil(t, func() bool { return w.session.broken.IsTrue() })
			fast := newWireSession(t, d, nil)
			fast.conn.SetDeadline(time.Now().Add(2 * time.Second))
			if got := string(fast.roundTrip(rawRespCommand("GET", "normal"))); got != "+OK\r\n" {
				t.Fatal(got)
			}
			waitUntil(t, func() bool { return d.pipeline.live.Load() == 0 && w.session.pipeline.pending() == 0 })
			if d.pipeline.disconnected.Load() != 1 {
				t.Fatal("未隔离超限会话")
			}
			waitRawBuffersDrained(t)
		})
	}
}

func TestPipelinePartialInputAndProcessLimit(t *testing.T) {
	for _, raw := range []bool{false, true} {
		t.Run(fmt.Sprintf("raw=%v", raw), func(t *testing.T) {
			be := newKVBackend().serve(t)
			d := newTestRouterWith(t, be.Addr(), func(c *Config) { c.ProxyRawPassthrough = raw; c.ProxyPipelineBytes = 4096 })
			partial := newWireSession(t, d, nil)
			part := []byte("*3\r\n$3\r\nSET\r\n$1\r\nx\r\n$10000\r\n" + strings.Repeat("a", 3000))
			partial.send(part)
			waitUntil(t, func() bool {
				return d.pipeline.live.Load() == int64(len(part)) && partial.session.metrics(0, 0).ReceivingBytes == int64(len(part))
			})
			overflow := newWireSession(t, d, nil)
			overflow.send(rawRespCommand("SET", "x", strings.Repeat("a", 2000)))
			waitUntil(t, func() bool { return d.pipeline.rejected.Load() == 1 })
			if be.CountCommand("SET") != 0 {
				t.Fatal("超额的写到达后端")
			}
			partial.conn.Close()
			waitUntil(t, func() bool { return d.pipeline.live.Load() == 0 })
			if got := string(newWireSession(t, d, nil).roundTrip(rawRespCommand("SET", "x", "v"))); got != "+OK\r\n" {
				t.Fatal(got)
			}
			waitUntil(t, func() bool { return d.pipeline.live.Load() == 0 })
		})
	}
}

func TestPipelineAbandonedWriteRetainsInput(t *testing.T) {
	d := testRouter(t)
	s := &Session{config: d.config, owner: d}
	s.initPipeline(d)
	if err := s.pipeline.receive(512); err != nil {
		t.Fatal(err)
	}
	r := newRequest()
	s.trackInput(r, 0)
	r.OpStr, r.OpFlag = "SET", FlagWrite
	bc := new(BackendConn)
	bc.initQueue()
	defer bc.Close()
	bc.PushBack(r)
	s.releaseAbandoned(r)
	if m := s.metrics(0, 0); m.BackendBytes != 512 || m.RequestBytes != 512 || m.ReceivingBytes != 0 {
		t.Fatal(m)
	}
	if n := d.pipeline.live.Load(); n != 512 {
		t.Fatalf("过早释放写入额度 %d", n)
	}
	bc.Close()
	waitBatch(t, r)
	releaseRequest(r)
	if n := d.pipeline.live.Load(); n != 0 {
		t.Fatalf("未归还写入额度 %d", n)
	}
	if m := s.metrics(0, 0); m.BackendBytes != 0 || m.RequestBytes != 0 {
		t.Fatal(m)
	}
}

func TestPipelineSessionStages(t *testing.T) {
	d := testRouter(t)
	s := &Session{config: d.config, owner: d}
	s.initPipeline(d)
	if err := s.pipeline.receive(100); err != nil {
		t.Fatal(err)
	}
	r := newRequest()
	s.trackInput(r, 13)
	a := r.account
	a.enqueue()
	a.enqueue()
	if !a.reply(200) {
		t.Fatal("first split reply refused")
	}
	a.backendDone()
	m := s.metrics(0, 0)
	if m.ReceivingBytes != 13 || m.BackendBytes != 87 || m.RequestBytes != 87 || m.ReplyBytes != 200 {
		t.Fatal(m)
	}
	a.backendDone()
	n := s.metrics(0, 0)
	if n.BackendBytes != 0 || n.RequestBytes != 87 {
		t.Fatal(n)
	}
	m.add(n)
	if m.BackendBytes != 87 || m.RequestBytes != 174 || m.ReceivingBytes != 26 || m.ReplyBytes != 400 {
		t.Fatal(m)
	}
	s.pipeline.discardInput(0)
	releaseRequest(r)
	if m := s.metrics(0, 0); m != (SessionMetrics{}) || d.pipeline.live.Load() != 0 {
		t.Fatal(m)
	}
}
func TestPipelineAccountsInlineMigrationResponse(t *testing.T) {
	for _, raw := range []bool{true, false} {
		t.Run(fmt.Sprintf("raw=%t", raw), func(t *testing.T) {
			big := strings.Repeat("v", 96<<10)
			d, _, _, target := migrationTestRouter(t, models.ForwardSemiAsync, func([]string) *redistest.Resp {
				return redistest.Array(redistest.Int("2"), redistest.Bulk(big))
			})
			w := newWireSession(t, d, func(c *Config) { c.ProxyRawPassthrough = raw; c.SessionPipelineBytes = 32 << 10 })
			w.send(rawRespCommand("GET", "counter"))
			waitUntil(t, func() bool { return w.session.pipeline.output.Load() >= int64(len(big)) })
			if !bytes.Contains(w.readN(1), []byte(big)) || target.CountCommand("GET") != 0 {
				t.Fatal("migration reply changed")
			}
			waitUntil(t, func() bool { return d.pipeline.live.Load() == 0 })
		})
	}
}

func TestPipelineAccountsCachedMultiGet(t *testing.T) {
	big := strings.Repeat("v", 48<<10)
	srv := redistest.NewServer(t, func(args []string) *redistest.Resp {
		if args[0] == "MGET" {
			return redistest.Array(redistest.Bulk(big))
		}
		return redistest.Bulk(big)
	})
	cfg := newHotKeyCacheTestConfig("a", "b")
	cfg.HotKeyCacheTTL.Set(time.Minute)
	cfg.SessionPipelineBytes = 16 << 10
	d := newHotKeyCacheTestRouter(t, cfg, srv.Addr(), "a", "b", "c")
	d.Start()
	defer d.Close()
	w := newWireSession(t, d, nil)
	for _, key := range []string{"a", "b"} {
		if !bytes.Contains(w.roundTrip(rawRespCommand("GET", key)), []byte(big)) {
			t.Fatal(key)
		}
	}
	for _, pair := range [][2]string{{"a", "b"}, {"a", "c"}} {
		w.send(rawRespCommand("MGET", pair[0], pair[1]))
		waitUntil(t, func() bool { return w.session.pipeline.output.Load() >= int64(2*len(big)) })
		if got := w.readN(1); bytes.Count(got, []byte(big)) != 2 {
			t.Fatal("oversize MGET lost", len(got))
		}
		waitUntil(t, func() bool { return d.pipeline.live.Load() == 0 })
	}
	if hits := d.hotKeyCache.Stats().Hits; hits != 3 {
		t.Fatal("cache misses", hits)
	}
	if d.pipeline.disconnected.Load() != 0 {
		t.Fatal("a single split response was rejected")
	}
}

func TestReactorPipelineByteBudget(t *testing.T) {
	for _, raw := range []bool{false, true} {
		t.Run(fmt.Sprintf("raw=%v", raw), func(t *testing.T) {
			gate := make(chan struct{})
			release := sync.OnceFunc(func() { close(gate) })
			defer release()
			srv := newReactorGateServer(t)
			srv.set(func(a []string) *redis.Resp {
				if len(a) > 1 {
					switch a[1] {
					case "held":
						<-gate
					case "too-big":
						return redis.NewBulkBytes(make([]byte, 128<<10))
					}
				}
				return RespOK
			}, nil)
			d := newReactorTestRouter(t, srv.Addr(), func(c *Config) {
				c.ProxyRawPassthrough = raw
				c.SessionPipelineBytes = 64
				c.ProxyPipelineBytes = 64 << 10
			})
			engine, addr := startReactorEngine(t, d, reactorOptions{})
			rt := reactorOf(t, engine)
			slow := dialReactorTest(t, addr)
			slow.c.SetReadDeadline(time.Now().Add(5 * time.Second))
			const frames = 150
			one := rawRespCommand("GET", "held")
			slow.sendRaw(bytes.Repeat(one, frames))
			waitUntil(t, func() bool { return d.pipeline.pauses.Load() > 0 })
			if got, want := clientState(t, rt, slow.remoteAddr()).pending, (64+len(one)-1)/len(one); got != want {
				t.Fatalf("高水位在途 %d，期望 %d", got, want)
			}
			other := dialReactorTest(t, addr)
			other.c.SetReadDeadline(time.Now().Add(5 * time.Second))
			other.send("SELECT", "0")
			if got := other.replyValue(); got != "OK" {
				t.Fatal(got)
			}
			release()
			// 不再写任何数据。达到低水位后还要继续处理上次已经读入的帧。
			for i := range frames {
				if got := slow.replyValue(); got != "OK" {
					t.Fatalf("reply[%d] = %s", i, got)
				}
			}
			waitUntil(t, func() bool { return d.pipeline.live.Load() == 0 })
			slow.send("GET", "too-big")
			if _, err := slow.dec.Decode(); err == nil {
				t.Fatal("超出进程额度仍收到回复")
			}
			waitUntil(t, func() bool { return d.pipeline.live.Load() == 0 && d.pipeline.disconnected.Load() == 1 })
			other.send("GET", "ok")
			if got := other.replyValue(); got != "OK" {
				t.Fatal(got)
			}
			waitUntil(t, func() bool { return d.pipeline.live.Load() == 0 })
			if d.pipeline.rejected.Load() != 1 {
				t.Fatal(d.pipeline.snapshot(d.config))
			}
		})
	}
}

func TestReactorPipelineReleaseDeferredOnClose(t *testing.T) {
	srv := newReactorGateServer(t)
	d := newReactorTestRouter(t, srv.Addr(), func(c *Config) { c.ProxyPipelineBytes = 256 })
	engine, addr := startReactorEngine(t, d, reactorOptions{})
	rt := reactorOf(t, engine)
	cl := dialReactorTest(t, addr)
	waitUntil(t, func() bool { return clientState(t, rt, cl.remoteAddr()).found })
	// 快请求的统计因为慢路径持有会话而延后。慢请求本身的回复超限时，
	// onSlowDone 内部会同步关闭连接，两个请求的额度都必须归还。
	inspect(t, rt, func() {
		c := rt.order[0]
		reserve := func() (*Request, int) {
			r := newRequest()
			r.OpStr, r.UnixNano = "GET", redis.NowUnixNano()
			if err := c.session.pipeline.receive(25); err != nil {
				t.Error(err)
			}
			c.session.trackInput(r, 0)
			return r, c.reserveSlot(r)
		}
		_, first := reserve()
		slow, second := reserve()
		c.slowInFlight = true
		rt.deliverSlot(c, first, []byte("+OK\r\n"), RespOK.Type, RespOK)
		if len(c.deferred) != 1 {
			t.Errorf("延后统计数 %d", len(c.deferred))
		}
		rt.onSlowDone(&slowResult{client: c, req: slow, idx: second, out: make([]byte, 512), typ: redis.TypeBulkBytes})
	})
	if st := d.pipeline.snapshot(d.config); st.Live != 0 || st.Disconnected != 1 {
		t.Fatalf("未完整归还额度 %+v", st)
	}
}

// 断连同时遇到多个后端返回时，每个输入和回复都只能归还一次。
func TestPipelineConcurrentShardAbandon(t *testing.T) {
	d := testRouter(t)
	s := &Session{config: d.config, owner: d}
	s.initPipeline(d)
	for round := range 256 {
		r := newRequest()
		if err := s.pipeline.receive(64); err != nil {
			t.Fatal(err)
		}
		s.trackInput(r, 0)
		a := r.account
		var wg sync.WaitGroup
		start := make(chan struct{})
		for n := range 8 {
			a.enqueue()
			wg.Go(func() {
				<-start
				a.reply(int64(n + 1))
				a.backendDone()
			})
		}
		wg.Go(func() { <-start; s.releaseAbandoned(r) })
		close(start)
		wg.Wait()
		releaseRequest(r)
		if live := d.pipeline.live.Load(); live != 0 || s.pipeline.backend.Load() != 0 || s.pipeline.output.Load() != 0 || s.pipeline.input.Load() != 0 {
			t.Fatalf("第 %d 轮残留 %d 字节, %+v", round, live, s.metrics(0, 0))
		}
	}
}

func TestPipelineAbandonDuringEnqueue(t *testing.T) {
	d := testRouter(t)
	s := &Session{config: d.config, owner: d}
	s.initPipeline(d)
	for round := range 64 {
		r := newRequest()
		mustNoError(t, s.pipeline.receive(33))
		s.trackInput(r, 0)
		a := r.account
		start := make(chan struct{})
		var done sync.WaitGroup
		for range 4 {
			done.Go(func() {
				<-start
				if a.enqueue() {
					a.backendDone()
				}
			})
		}
		done.Go(func() { <-start; s.releaseAbandoned(r) })
		close(start)
		done.Wait()
		if a.enqueue() {
			t.Fatal("abandoned input was credited again")
		}
		releaseRequest(r)
		if d.pipeline.live.Load() != 0 || s.pipeline.backend.Load() != 0 || s.pipeline.input.Load() != 0 {
			t.Fatalf("第 %d 轮额度错误 %+v", round, s.metrics(0, 0))
		}
	}
}
