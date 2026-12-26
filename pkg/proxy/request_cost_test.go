package proxy

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/internal/oteltest"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
	"github.com/realli07kkk/kibikv/pkg/telemetry"
)

func costSnapshot(t *testing.T, costs *requestCosts) *oteltest.Receiver {
	t.Helper()
	recv := oteltest.Start(t)
	p, err := telemetry.Open("proxy", "example", costs.collect)
	if err != nil {
		t.Fatal(err)
	}
	p.Close()
	recv.CheckAdditions(t, "cost", nil)
	return recv
}

func checkWork(t *testing.T, v *oteltest.Receiver, path costPath, n int, planned, dispatched, connections int) {
	t.Helper()
	for key, want := range map[string]int{"planned": planned, "commands": dispatched, "connections": connections, "duration_seconds": -1} {
		m := v.Metrics["kibikv_proxy_work_"+key]
		var found bool
		for _, pt := range m.GetHistogram().GetDataPoints() {
			if pt.Attributes[0].Value.GetStringValue() != costNames[path] {
				continue
			}
			if pt.Count != uint64(n) || want >= 0 && pt.GetSum() != float64(want) || want < 0 && n > 0 && pt.GetSum() <= 0 {
				t.Fatalf("%s %s count=%d sum=%g want %d/%d", costNames[path], key, pt.Count, pt.GetSum(), n, want)
			}
			found = true
		}
		if !found {
			t.Fatal("no measurement", key)
		}
	}
}

func TestRequestCostFanout(t *testing.T) {
	for _, tc := range []struct {
		name        string
		shards      int
		aggregate   bool
		cache       int
		method      int
		want, links int
		path        costPath
	}{
		{"cached", 1, true, 4, 0, 0, 0, costLocal},
		{"partial", 1, true, 2, 0, 1, 1, costAggregate},
		{"partialSplit", 1, false, 2, 0, 2, 1, costSplit},
		{"one", 1, true, 0, 0, 1, 1, costAggregate},
		{"two", 2, true, 0, 0, 2, 2, costAggregate},
		{"packed", 1, false, 0, 0, 4, 1, costSplit},
		{"unpacked", 1, false, 0, 0, 4, 1, costSplit},
		{"split", 2, false, 0, 0, 4, 2, costSplit},
		{"syncMigration", 1, true, 0, models.ForwardSync + 1, 4, 2, costMigrating},
		{"semiMigration", 1, true, 0, models.ForwardSemiAsync + 1, 4, 2, costMigrating},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := newProxyConfig()
			cfg.ProxyMultiKeyAggregate = tc.aggregate
			if tc.name == "unpacked" {
				cfg.BackendMaxPipeline = 1
			}
			enableSubRequestStats()
			defer disableSubRequestStats()
			cfg.ProxyPipelineBytes = 1 << 20
			keys := aggKeys(tc.shards, 4)
			a := keys[0][0]
			b := keys[tc.shards-1][1]
			c := keys[0][2]
			d := keys[tc.shards-1][3]
			args := []string{"MGET", a, b, c, d}
			stores := make([]*redistest.Server, tc.shards)
			var addresses []string
			for i := range stores {
				data := newKVBackend()
				for j, k := range args[1:] {
					if aggSlot(k)%tc.shards == i && (j != 3 || tc.cache == 4) {
						data.handle([]string{"SET", k, fmt.Sprint(j)})
					}
				}
				stores[i] = data.serve(t)
				addresses = append(addresses, stores[i].Addr())
			}
			if tc.cache != 0 {
				cfg.HotKeyCacheEnabled = true
				cfg.HotKeyCacheKeys = args[1 : 1+tc.cache]
				cfg.HotKeyCacheTTL.Set(time.Minute)
			}
			router := newAggRouter(t, cfg, addresses)
			router.metrics = &proxyTelemetry{}
			var source *redistest.Server
			if tc.method != 0 {
				source = redistest.NewServer(t, func(args []string) *redis.Resp {
					switch strings.ToUpper(args[0]) {
					case "SLOTSMGRTTAGONE":
						return redistest.Int("1")
					case "SLOTSMGRT-EXEC-WRAPPER":
						return redistest.Array(redistest.Int("0"), redistest.OK())
					default:
						return redistest.OK()
					}
				})
				if err := router.FillSlot(&models.Slot{Id: aggSlot(a), BackendAddr: addresses[0], MigrateFrom: source.Addr(), ForwardMethod: tc.method - 1}); err != nil {
					t.Fatal(err)
				}
			}
			client := newWireSession(t, router, nil)
			for i, k := range cfg.HotKeyCacheKeys {
				if got := string(client.roundTrip(rawRespCommand("GET", k))); got != fmt.Sprintf("$1\r\n%d\r\n", i) {
					t.Fatal("prime", got)
				}
			}
			want := "*4\r\n$1\r\n0\r\n$1\r\n1\r\n$1\r\n2\r\n$-1\r\n"
			if tc.cache == 4 {
				want = strings.ReplaceAll(want, "$-1\r\n", "$1\r\n3\r\n")
			}
			if got := string(client.roundTrip(rawRespCommand(args...))); got != want {
				t.Fatal("key order", got)
			}
			if n := subRequestsMade(); tc.name == "packed" && n != 0 || tc.name == "unpacked" && n != 4 {
				t.Fatalf("split request objects=%d", n)
			}
			delivered := 0
			for _, srv := range stores {
				delivered += srv.CountCommand("MGET")
			}
			if delivered != tc.want {
				t.Fatal("backend observation", delivered, tc.want)
			}
			stat := &router.metrics.costs
			if source != nil {
				if n := source.CountCommand("SLOTSMGRTTAGONE") + source.CountCommand("SLOTSMGRT-EXEC-WRAPPER"); n != 1 || stat.paths[tc.path].auxiliary.Load() != int64(n) {
					t.Fatal("migration counts", n)
				}
			}
			waitUntil(t, func() bool { return router.pipeline.live.Load() == 0 })
			if stat.inflight.Load() != 0 || stat.paths[tc.path].unsent.Load() != 0 {
				t.Fatal("request not released")
			}
			for _, k := range args[1:] {
				if router.slots[aggSlot(k)].inflightTotal() != 0 {
					t.Fatal("slot still held")
				}
			}
			snapshot := costSnapshot(t, stat)
			checkWork(t, snapshot, tc.path, 1, tc.want, delivered, tc.links)
			if n := snapshot.HistogramCount("kibikv_proxy_work_commands"); n != uint64(1+tc.cache) {
				t.Fatal("duplicated frontend observation", n)
			}
		})
	}
}

func TestRequestCostWriteOrder(t *testing.T) {
	for _, aggregate := range []bool{false, true} {
		t.Run(fmt.Sprint(aggregate), func(t *testing.T) {
			cfg := newProxyConfig()
			cfg.ProxyMultiKeyAggregate = aggregate
			a, b := newKVBackend().serve(t), newKVBackend().serve(t)
			d := newAggRouter(t, cfg, []string{a.Addr(), b.Addr()})
			d.metrics = &proxyTelemetry{}
			w := newWireSession(t, d, nil)
			keys := aggKeys(2, 2)
			left, right := keys[0][0], keys[1][0]
			pipeline := bytes.Join([][]byte{
				rawRespCommand("MSET", left, "first", right, "other", left, "final", right, "last"),
				rawRespCommand("GET", left), rawRespCommand("GET", right),
				rawRespCommand("EXISTS", left, left, right, "missing"), rawRespCommand("DEL", left, right, left, right),
			}, nil)
			w.send(pipeline)
			if got := string(w.readN(5)); got != "+OK\r\n$5\r\nfinal\r\n$4\r\nlast\r\n:3\r\n:2\r\n" {
				t.Fatalf("response order %q", got)
			}
			per := 4
			path := costSplit
			if aggregate {
				per, path = 2, costAggregate
			}
			for _, cmd := range []string{"MSET", "EXISTS", "DEL"} {
				if n := a.CountCommand(cmd) + b.CountCommand(cmd); n != per {
					t.Fatal(cmd, n)
				}
			}
			snapshot := costSnapshot(t, &d.metrics.costs)
			checkWork(t, snapshot, path, 3, 3*per, 3*per, 6)
			checkWork(t, snapshot, costSingle, 2, 2, 2, 2)
		})
	}
}

type observedCloseConn struct {
	net.Conn
	closed chan struct{}
}

func (c *observedCloseConn) Close() error {
	defer close(c.closed)
	return c.Conn.Close()
}

func TestRequestCostDisconnect(t *testing.T) {
	for _, engine := range []string{EngineLegacy, EngineReactor} {
		for _, method := range []int{models.ForwardSync, models.ForwardSemiAsync} {
			t.Run(fmt.Sprintf("%s/%d", engine, method), func(t *testing.T) {
				entered := make(chan struct{})
				unblock := make(chan struct{})
				var once, done sync.Once
				store := newKVBackend()
				srv := redistest.NewServer(t, func(args []string) *redis.Resp {
					if strings.EqualFold(args[0], "MGET") {
						once.Do(func() { close(entered); <-unblock })
					}
					return store.handle(args)
				})
				cfg := newProxyConfig()
				cfg.ProxyEngine = engine
				cfg.ProxyPipelineBytes = 1 << 20
				cfg.ProxyMultiKeyAggregate = false
				d := newAggRouter(t, cfg, []string{srv.Addr()})
				d.metrics = &proxyTelemetry{}
				stat := &d.metrics.costs
				keys := aggKeys(1, 4)[0]
				for _, key := range keys {
					if err := d.FillSlot(&models.Slot{Id: aggSlot(key), BackendAddr: srv.Addr(), ForwardMethod: method}); err != nil {
						t.Fatal(err)
					}
				}
				args := append([]string{"MGET"}, keys...)
				var closeClient func() error
				var observed func()
				if engine == EngineReactor {
					reactors, addr := startReactorEngine(t, d, reactorOptions{})
					rt := reactorOf(t, reactors)
					client := dialReactorTest(t, addr)
					observed = func() {
						// 慢任务暂停读兴趣，主动递送同一 EOF 事件，不依赖轮询器先于后端返回。
						inspect(t, rt, func() {
							if len(rt.clients) != 1 {
								t.Errorf("expected one client, got %d", len(rt.clients))
							}
							for _, c := range rt.clients {
								if !c.session.broken.IsTrue() {
									rt.closeClient(c, io.EOF)
								}
								if !c.session.broken.IsTrue() || !c.closePending {
									t.Error("EOF not observed before slow completion")
								}
							}
						})
					}
					closeClient = client.c.Close
					client.send(args...)
				} else {
					client, server := net.Pipe()
					defer client.Close()
					conn := &observedCloseConn{Conn: server, closed: make(chan struct{})}
					s := NewSession(conn, cfg)
					s.Start(d)
					closeClient = client.Close
					observed = func() {
						select {
						case <-conn.closed:
						case <-time.After(3 * time.Second):
							t.Fatal("server did not see EOF")
						}
					}
					if _, err := client.Write(rawRespCommand(args...)); err != nil {
						t.Fatal(err)
					}
				}
				release := func() { done.Do(func() { close(unblock) }) }
				defer release()
				select {
				case <-entered:
				case <-time.After(5 * time.Second):
					t.Fatal("backend request not received")
				}
				waitUntil(t, func() bool { return stat.inflight.Load() == 4 })
				_ = closeClient()
				observed()
				if stat.inflight.Load() != 4 || stat.peak.Load() != 4 || d.pipeline.live.Load() == 0 || d.slots[aggSlot(keys[0])].inflightTotal() == 0 {
					t.Fatal("client close released backend work")
				}
				release()
				waitUntil(t, func() bool {
					return stat.inflight.Load() == 0 && d.pipeline.live.Load() == 0 && srv.CountCommand("MGET") == 4
				})
				for _, k := range keys {
					if d.slots[aggSlot(k)].inflightTotal() != 0 {
						t.Fatal("slot leak")
					}
				}
				checkWork(t, costSnapshot(t, stat), costSplit, 1, 4, 4, 1)
			})
		}
	}
}

func TestRequestCostOwnerBoundaries(t *testing.T) {
	for _, stage := range []string{"before-queue", "partial", "unread"} {
		t.Run(stage, func(t *testing.T) {
			d := testRouter(t)
			d.metrics = &proxyTelemetry{}
			s := &Session{config: d.config, owner: d}
			s.initPipeline(d)
			mustNoError(t, s.pipeline.receive(33))
			r := newRequest()
			r.OpStr, r.splitCount = "MGET", 4
			r.Multi = redisMultiBulk("MGET", "k", "k", "b", "c")
			s.trackInput(r, 0)
			pin := new(slotStripe)
			pin.inflight.Add(1)
			r.SlotStripe = pin
			bc := &BackendConn{ctx: context.Background()}
			bc.initQueue()
			defer bc.Close()
			bc.splitBusy.Store(true)
			stat := &d.metrics.costs
			work := d.beginCost(r)
			if stage == "before-queue" {
				bc.Close()
				s.releaseAbandoned(r)
			}
			bc.PushBack(r)
			work.release()
			expected, links := 4, 1
			if stage == "before-queue" {
				expected, links = 0, 0
				if stat.inflight.Load() != 0 || stat.peak.Load() != 0 || r.Err == nil {
					t.Fatal("closed queue charged")
				}
			} else {
				var batch [1]*Request
				if bc.dequeueBatch(batch[:]) != 1 || batch[0] != r || stat.inflight.Load() != 4 {
					t.Fatal("packed frames not held")
				}
				const reply = "*1\r\n$1\r\nx\r\n"
				if stage == "partial" {
					in, out := io.Pipe()
					defer out.Close()
					defer in.Close()
					done := make(chan error, 1)
					go func() { done <- bc.readSplit(r, redis.NewDecoder(in), nil) }()
					if _, err := io.WriteString(out, reply+reply); err != nil {
						t.Fatal(err)
					}
					waitUntil(t, func() bool { return stat.inflight.Load() == 2 })
					s.releaseAbandoned(r)
					if stat.inflight.Load() != 2 || d.pipeline.live.Load() < 33 || pin.inflight.Load() != 1 {
						t.Fatal("lost unfinished frames")
					}
					out.Close()
					if <-done == nil || r.Err == nil {
						t.Fatal("short read accepted")
					}
				} else {
					mustNoError(t, bc.readSplit(r, redis.NewDecoder(strings.NewReader(strings.Repeat(reply, 4))), nil))
					if stat.inflight.Load() != 0 || s.pipeline.output.Load() == 0 || pin.inflight.Load() != 0 {
						t.Fatal("reply ownership transferred incorrectly")
					}
					s.releaseAbandoned(r)
				}
			}
			waitBatch(t, r)
			// 终止清理与回包重合时，重复归还不应减少下一条请求的占用。
			r.finishCost()
			releaseRequest(r)
			if stat.inflight.Load() != 0 || stat.peak.Load() != int64(expected) || stat.paths[costSplit].unsent.Load() != int64(4-expected) ||
				pin.inflight.Load() != 0 || d.pipeline.live.Load() != 0 || bc.splitBusy.Load() {
				t.Fatal("ownership leak", stat.inflight.Load(), stat.peak.Load(), pin.inflight.Load(), d.pipeline.live.Load())
			}
			checkWork(t, costSnapshot(t, stat), costSplit, 1, 4, expected, links)
		})
	}
}

func TestRequestCostWrapperRetry(t *testing.T) {
	var calls int
	var mu sync.Mutex
	source := redistest.NewServer(t, func(args []string) *redis.Resp {
		if !strings.EqualFold(args[0], "SLOTSMGRT-EXEC-WRAPPER") {
			return redistest.OK()
		}
		mu.Lock()
		defer mu.Unlock()
		calls++
		if calls == 1 {
			return redistest.Array(redistest.Int("1"), redistest.OK())
		}
		return redistest.Array(redistest.Int("2"), redistest.Bulk("old"))
	})
	target := newKVBackend().serve(t)
	cfg := newProxyConfig()
	d := newAggRouter(t, cfg, []string{target.Addr()})
	d.metrics = &proxyTelemetry{}
	key := "first"
	mustNoError(t, d.FillSlot(&models.Slot{Id: aggSlot(key), BackendAddr: target.Addr(), MigrateFrom: source.Addr(), ForwardMethod: models.ForwardSemiAsync}))
	client := newWireSession(t, d, nil)
	if got := string(client.roundTrip(rawRespCommand("GET", key))); got != "$3\r\nold\r\n" {
		t.Fatal(got)
	}
	costs := &d.metrics.costs
	if source.CountCommand("SLOTSMGRT-EXEC-WRAPPER") != 2 || target.CountCommand("GET") != 0 || costs.paths[costMigrating].auxiliary.Load() != 1 || costs.inflight.Load() != 0 {
		t.Fatal("wrapper retry counted as replay", source.Commands(), target.Commands())
	}
	checkWork(t, costSnapshot(t, costs), costMigrating, 1, 1, 1, 1)
}

func TestRequestCostWireErrors(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprint(enabled), func(t *testing.T) {
			data := newKVBackend()
			srv := redistest.NewServer(t, func(args []string) *redis.Resp {
				if len(args) > 1 && args[0] == "MGET" && (args[1] == "bad" || args[1] == "later") {
					if args[1] == "later" {
						return redistest.Int("1")
					}
					return redistest.Error("ERR bad")
				}
				return data.handle(args)
			})
			cfg := newProxyConfig()
			cfg.ProxyMultiKeyAggregate = false
			d := newAggRouter(t, cfg, []string{srv.Addr()})
			if enabled {
				d.metrics = &proxyTelemetry{}
			}
			w := newWireSession(t, d, nil)
			for _, n := range []int{4, maxSplitKeys + 1} {
				args := []string{"MGET", "k", "bad", "later"}
				for len(args) <= n {
					args = append(args, "k")
				}
				w.send(append(rawRespCommand(args...), rawRespCommand("GET", "k")...))
				if got := string(w.readN(2)); got != "-ERR handle response, bad mget resp: <error> array.len = 0\r\n$-1\r\n" {
					t.Fatalf("frames out of order %q", got)
				}
			}
			n := 4 + maxSplitKeys + 1
			if srv.CountCommand("MGET") != n || srv.CountCommand("GET") != 2 {
				t.Fatal("replayed command", srv.Commands())
			}
			if enabled {
				snapshot := costSnapshot(t, &d.metrics.costs)
				checkWork(t, snapshot, costSplit, 2, n, n, 2)
				checkWork(t, snapshot, costSingle, 2, 2, 2, 2)
			}
		})
	}
}

func TestRequestCostCachedOverflow(t *testing.T) {
	for _, hits := range []int{2, 4} {
		t.Run(fmt.Sprint(hits), func(t *testing.T) {
			srv := newKVBackend().serve(t)
			cfg := newProxyConfig()
			cfg.ProxyPipelineBytes = 64
			cfg.HotKeyCacheEnabled = true
			cfg.HotKeyCacheTTL.Set(time.Minute)
			keys := aggKeys(1, 4)[0]
			cfg.HotKeyCacheKeys = keys[:hits]
			d := newAggRouter(t, cfg, []string{srv.Addr()})
			d.metrics = &proxyTelemetry{}
			for _, k := range keys[:hits] {
				_, token, _ := d.hotKeyCacheLookup(0, []byte(k))
				d.hotKeyCacheStore(token, redistest.Bulk(strings.Repeat("v", 128)))
			}
			a, b := net.Pipe()
			defer b.Close()
			s := NewSession(a, cfg)
			defer s.Conn.Close()
			s.initPipeline(d)
			mustNoError(t, s.pipeline.receive(23))
			r := newRequest()
			r.OpStr, r.Multi = "MGET", redisMultiBulk(append([]string{"MGET"}, keys...)...)
			s.trackInput(r, 0)
			work := d.beginCost(r)
			if err := d.dispatchMGetWithHotKeyCache(r); err != errPipelineBytes {
				t.Fatal("cached bytes not charged", err)
			}
			work.release()
			s.releaseAbandoned(r)
			releaseRequest(r)
			path := costSplit
			if hits == 4 {
				path = costLocal
			}
			st := &d.metrics.costs
			if left := st.paths[path].unsent.Load(); left != int64(4-hits) || srv.CountCommand("MGET") != 0 || d.pipeline.live.Load() != 0 {
				t.Fatalf("unsent=%d received=%d pending=%d", left, srv.CountCommand("MGET"), d.pipeline.live.Load())
			}
			checkWork(t, costSnapshot(t, st), path, 1, 4-hits, 0, 0)
		})
	}
}

// 联合五的功能时序。不测吞吐。一个跨分片读已交给后端，另一个连接在未受影响的
// slot 读写。换路由必须等待前者释放引用，客户端先断开不能跳过屏障。
func TestRequestCostRouteChange(t *testing.T) {
	for _, engine := range []string{EngineLegacy, EngineReactor} {
		for _, method := range []int{models.ForwardSync, models.ForwardSemiAsync} {
			t.Run(fmt.Sprintf("%s/%d", engine, method), func(t *testing.T) {
				cfg := newProxyConfig()
				cfg.ProxyEngine = engine
				cfg.ProxyPipelineBytes = 1 << 20
				cfg.ProxyMultiKeyAggregate = false
				keys := aggKeys(2, 2)
				left, right, fast := keys[0][0], keys[1][0], keys[1][1]
				first, second, next := newKVBackend(), newKVBackend(), newKVBackend()
				first.handle([]string{"SET", left, "old"})
				second.handle([]string{"SET", right, "two"})
				next.handle([]string{"SET", left, "new"})
				arrived, open := make(chan struct{}), make(chan struct{})
				release := sync.OnceFunc(func() { close(open) })
				var count atomic.Int32
				a := redistest.NewServer(t, func(args []string) *redis.Resp {
					if strings.EqualFold(args[0], "MGET") {
						if count.Add(1) == 3 {
							close(arrived)
							<-open
						}
					}
					return first.handle(args)
				})
				b, target := second.serve(t), next.serve(t)
				d := newAggRouter(t, cfg, []string{a.Addr(), b.Addr()})
				d.metrics = &proxyTelemetry{}
				for _, key := range []string{left, right, fast} {
					slot := aggSlot(key)
					mustNoError(t, d.FillSlot(&models.Slot{Id: slot, BackendAddr: []string{a.Addr(), b.Addr()}[slot%2], ForwardMethod: method}))
				}
				var observed func()
				dial := func(watch bool) *reactorTestConn {
					c, s := net.Pipe()
					endpoint := s
					if watch {
						conn := &observedCloseConn{Conn: s, closed: make(chan struct{})}
						endpoint = conn
						observed = func() {
							select {
							case <-conn.closed:
							case <-time.After(3 * time.Second):
								t.Fatal("server did not see EOF")
							}
						}
					}
					session := NewSession(endpoint, cfg)
					session.Start(d)
					t.Cleanup(func() { session.CloseWithError(nil); c.Close(); s.Close() })
					w := &reactorTestConn{t: t, c: c}
					w.dec = redis.NewDecoder(io.TeeReader(c, &w.buf))
					return w
				}
				if engine == EngineReactor {
					reactors, addr := startReactorEngine(t, d, reactorOptions{})
					rt := reactorOf(t, reactors)
					dial = func(watch bool) *reactorTestConn {
						client := dialReactorTest(t, addr)
						if watch {
							remote := client.remoteAddr()
							observed = func() {
								// 慢路径可能暂停读兴趣。只向断开的这一条连接递送 EOF，
								// 等事件循环确认待关，另一条连接仍需继续读写。
								inspect(t, rt, func() {
									for _, c := range rt.clients {
										if c.session == nil || c.session.Conn == nil || c.session.Conn.RemoteAddr() != remote {
											continue
										}
										if !c.session.broken.IsTrue() {
											rt.closeClient(c, io.EOF)
										}
										if !c.session.broken.IsTrue() || !c.closePending {
											t.Error("EOF did not retain pending close")
										}
										return
									}
									t.Error("cross-shard client detached before backend completion")
								})
							}
						}
						return client
					}
				}
				slow, other := dial(true), dial(false)
				defer release()
				for _, c := range []*reactorTestConn{slow, other} {
					mustNoError(t, c.c.SetReadDeadline(time.Now().Add(5*time.Second)))
				}
				read := rawRespCommand("MGET", left, right)
				for range 2 {
					if got := string(slow.roundTrip(read)); got != "*2\r\n$3\r\nold\r\n$3\r\ntwo\r\n" {
						t.Fatal("wrong key order", got)
					}
				}
				slow.sendRaw(read)
				select {
				case <-arrived:
				case <-time.After(3 * time.Second):
					t.Fatal("cross-shard read not observed")
				}
				waitUntil(t, func() bool { return b.CountCommand("MGET") == 3 })
				moved := make(chan error, 1)
				id := aggSlot(left)
				go func() { moved <- d.FillSlot(&models.Slot{Id: id, BackendAddr: target.Addr(), ForwardMethod: method}) }()
				waitUntil(t, func() bool { return d.slots[id].state.Load().locked })
				other.sendRaw(bytes.Join([][]byte{rawRespCommand("SET", fast, "first"), rawRespCommand("GET", fast), rawRespCommand("SET", fast, "last"), rawRespCommand("GET", fast)}, nil))
				for _, want := range []string{"OK", "first", "OK", "last"} {
					if got := other.replyValue(); got != want {
						t.Fatal("unexpected independent reply", got)
					}
				}
				mustNoError(t, slow.c.Close())
				observed()
				if d.slots[id].inflightTotal() == 0 || d.metrics.costs.inflight.Load() <= 0 || d.pipeline.live.Load() <= 0 {
					t.Fatal("premature return before backend completion")
				}
				select {
				case <-moved:
					t.Fatal("old route reclaimed")
				default:
				}
				release()
				select {
				case err := <-moved:
					mustNoError(t, err)
				case <-time.After(4 * time.Second):
					t.Fatal("route reference leaked")
				}
				if got := string(other.roundTrip(read)); got != "*2\r\n$3\r\nnew\r\n$3\r\ntwo\r\n" {
					t.Fatal("old route or wrong order after move", got)
				}
				waitUntil(t, func() bool {
					return d.metrics.costs.inflight.Load() == 0 && d.pipeline.live.Load() == 0 && d.slots[id].inflightTotal() == 0 && d.slots[aggSlot(right)].inflightTotal() == 0 && d.slots[aggSlot(fast)].inflightTotal() == 0
				})
				if a.CountCommand("MGET") != 3 || b.CountCommand("MGET") != 4 || target.CountCommand("MGET") != 1 || b.CountCommand("SET") != 2 || b.CountCommand("GET") != 2 {
					t.Fatal("unexpected backend command counts")
				}
			})
		}
	}
}
