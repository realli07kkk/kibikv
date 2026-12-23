package proxy

import (
	"context"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
)

func TestSharedSplitOrdering(t *testing.T) {
	srv := newKVBackend().serve(t)
	cfg := newProxyConfig()
	cfg.ProxyMultiKeyAggregate = false
	d := newAggRouter(t, cfg, []string{srv.Addr()})
	w := &aggWorld{t: t, router: d, session: newWireSession(t, d, nil)}
	keys := aggKeys(1, 3)[0]
	a, b, c := keys[0], keys[1], keys[2]
	if aggSlot(a) == aggSlot(b) || aggSlot(a) == aggSlot(c) || aggSlot(b) == aggSlot(c) {
		t.Fatal("需要三个不同的物理 slot")
	}
	enableSubRequestStats()
	defer disableSubRequestStats()
	if got := w.command("MSET", a, "1", b, "2", c, "3", a, "4"); string(got) != "+OK\r\n" {
		t.Fatal(string(got))
	}
	if got := w.command("MGET", c, a, b, a); string(got) != "*4\r\n$1\r\n3\r\n$1\r\n4\r\n$1\r\n2\r\n$1\r\n4\r\n" {
		t.Fatal(string(got))
	}
	if got := w.command("DEL", a, b, a, c); string(got) != ":3\r\n" {
		t.Fatal(string(got))
	}
	for _, cmd := range []string{"MSET", "MGET", "DEL"} {
		if n := srv.CountCommand(cmd); n != 4 {
			t.Fatalf("关闭聚合时 %s 应逐键执行，实际 %d 条", cmd, n)
		}
	}
	for _, key := range keys {
		if w.router.slots[aggSlot(key)].inflightTotal() != 0 {
			t.Fatalf("slot 引用未收回 %q", key)
		}
	}
	if n := subRequestsMade(); n != 0 {
		t.Fatalf("同一共享连接的不同 slot 仍创建了 %d 个完整子请求", n)
	}
}

func TestSharedSplitSingleSlot(t *testing.T) {
	srv := newKVBackend().serve(t)
	d := newTestRouterWith(t, srv.Addr(), nil)
	w := &aggWorld{t: t, router: d, session: newWireSession(t, d, nil)}
	// 两个不同的普通键碰巧归同一物理 slot，不能只根据花括号作判断。
	a, b := "stock", "sku253"
	if aggSlot(a) != aggSlot(b) {
		t.Fatal("测试键应属于同一 slot")
	}
	defer disableSubRequestStats()
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"MSET", a, "1", b, "2", a, "3", b, "4"}, "+OK\r\n"},
		{[]string{"MGET", b, a, b, a}, "*4\r\n$1\r\n4\r\n$1\r\n3\r\n$1\r\n4\r\n$1\r\n3\r\n"},
		{[]string{"EXISTS", a, b, a, b}, ":4\r\n"},
		{[]string{"DEL", a, b, a, b}, ":2\r\n"},
	} {
		enableSubRequestStats()
		if got := string(w.command(tc.args...)); got != tc.want {
			t.Fatalf("%s 回复错误 %q", tc.args[0], got)
		}
		if n := srv.CountCommand(tc.args[0]); n != 4 {
			t.Fatalf("%s 合并了后端命令，实际 %d 条", tc.args[0], n)
		}
		if n := subRequestsMade(); n != 0 {
			t.Errorf("%s 仍为同一 slot 拆分创建了 %d 个请求对象", tc.args[0], n)
		}
		if d.slots[aggSlot(a)].inflightTotal() != 0 {
			t.Fatal("slot 引用未归还")
		}
	}
}

func TestSharedSplitReplyOwnership(t *testing.T) {
	for _, tc := range []struct {
		name, op, wire, msg, want string
	}{
		{"acks", "MSET", "+OK\r\n+OK\r\n+OK\r\n", "", "+OK\r\n"},
		{"binary", "DEL", ":1\r\n:1\r\n:0\r\n", "", ":2\r\n"},
		{"ok", "MSET", "+OK\r\n+OK\r\n+last\r\n", "", "+last\r\n"},
		{"empty", "MGET", "*1\r\n$-1\r\n*1\r\n$0\r\n\r\n*1\r\n$1\r\nz\r\n", "", "*3\r\n$-1\r\n$0\r\n\r\n$1\r\nz\r\n"},
		{"int", "DEL", ":1\r\n:0\r\n:2\r\n", "", ":3\r\n"},
		{"error", "MSET", "+OK\r\n-LOADING retry\r\n+OK\r\n", "bad mset resp", ""},
		{"wrong_count", "MGET", "*0\r\n-ERR next\r\n*1\r\n$1\r\nz\r\n", "bad mget resp", ""},
		{"wrong_int", "EXISTS", ":1\r\n:x\r\n:1\r\n", "bad exists resp", ""},
		{"cut", "MSET", "+OK\r\n", "backend conn failure", ""},
		{"closed", "DEL", "", "reset", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &Session{}
			s.pipeline.shared = new(pipelineBudget)
			mustNoError(t, s.pipeline.receive(29))
			r := newRequest()
			r.OpStr, r.splitCount = tc.op, 3
			s.trackInput(r, 0)
			pin := &slotStripe{}
			pin.inflight.Add(1)
			r.SlotStripe = pin
			bc := &BackendConn{ctx: context.Background()}
			bc.initQueue()
			bc.state.Set(stateConnected)
			bc.splitBusy.Store(true)
			bc.PushBack(r)
			if tc.name == "closed" {
				bc.Close()
			} else {
				var batch [1]*Request
				if bc.dequeueBatch(batch[:]) != 1 || batch[0] != r {
					t.Fatal("请求未完整进入队列")
				}
				wire := tc.wire
				if tc.name != "cut" {
					wire += "+NEXT\r\n"
				}
				dec := redis.NewDecoder(strings.NewReader(wire))
				err := bc.readSplit(r, dec, nil)
				if tc.name == "cut" {
					if err == nil {
						t.Fatal("断流后错误复用连接")
					}
				} else {
					mustNoError(t, err)
					next, err := dec.Decode()
					if err != nil || string(next.Value) != "NEXT" {
						t.Fatalf("后续帧错位 %v %v", next, err)
					}
				}
			}
			r.Batch.Wait()
			if tc.name == "error" && bc.state.Int64() != stateDataStale {
				t.Fatal("丢失 LOADING 状态")
			}
			if tc.msg != "" {
				if r.Resp != nil || r.Err == nil || !strings.Contains(r.Err.Error(), tc.msg) {
					t.Fatalf("错误回复 %v %v", r.Resp, r.Err)
				}
			} else {
				mustNoError(t, r.Err)
				got, err := redis.EncodeToBytes(r.Resp)
				if err != nil || string(got) != tc.want {
					t.Fatalf("合并结果 %q %v", got, err)
				}
			}
			if !r.IsDone() || bc.splitBusy.Load() || pin.inflight.Load() != 0 || s.pipeline.backend.Load() != 0 ||
				s.pipeline.output.Load() != int64(len(tc.wire)) {
				t.Fatalf("未逐条计费或未释放引用，输出 %d，预期 %d", s.pipeline.output.Load(), len(tc.wire))
			}
			releaseRequest(r)
			if s.pipeline.shared.live.Load() != 0 || s.pipeline.pending() != 0 {
				t.Fatal("字节额度未收回")
			}
		})
	}
}

func TestSharedSplitAckBudget(t *testing.T) {
	for _, tc := range []struct{ op, frame string }{{"MSET", "+OK\r\n"}, {"DEL", ":0\r\n"}, {"EXISTS", ":1\r\n"}} {
		t.Run(tc.op, func(t *testing.T) {
			front, back := net.Pipe()
			defer back.Close()
			mustNoError(t, back.SetReadDeadline(time.Now().Add(time.Second)))
			s := NewSession(front, newProxyConfig())
			defer s.Conn.Close()
			s.pipeline.shared = new(pipelineBudget)
			const input = 15
			s.pipeline.limit = input + int64(2*len(tc.frame))
			mustNoError(t, s.pipeline.receive(input))
			r := newRequest()
			r.OpStr, r.splitCount = tc.op, 4
			s.trackInput(r, 0)
			bc := &BackendConn{ctx: context.Background()}
			bc.prepareEnqueue(r)
			dec := redis.NewDecoder(strings.NewReader(strings.Repeat(tc.frame, 4) + "+NEXT\r\n"))
			mustNoError(t, bc.readSplit(r, dec, nil))
			r.Batch.Wait()
			if r.Err != errPipelineBytes || r.splitErrorAt != 2 || s.pipeline.output.Load() != int64(2*len(tc.frame)) ||
				s.pipeline.shared.rejected.Load() != 1 || s.pipeline.shared.disconnected.Load() != 1 {
				t.Fatal("没有逐帧计费或没有标记第三项失败", r.Err, r.splitErrorAt, s.pipeline.output.Load())
			}
			next, err := dec.Decode()
			if err != nil || string(next.Value) != "NEXT" {
				t.Fatal("预算耗尽后仍有前一批未读的回复", err)
			}
			releaseRequest(r)
			if s.pipeline.shared.live.Load() != 0 || s.pipeline.pending() != 0 {
				t.Fatal("回复字节未归还")
			}
			if _, err := back.Read(make([]byte, 1)); err != io.EOF {
				t.Fatal("超预算会话仍然存活", err)
			}
		})
	}
}

func TestSharedSplitFallback(t *testing.T) {
	srv := redistest.NewServer(t, nil)
	d := newTestRouterWith(t, srv.Addr(), func(c *Config) { c.BackendMaxPipeline = 3 })
	other := redistest.NewServer(t, nil)
	m := d.GetSlot(aggSlot("other"))
	m.BackendAddr = other.Addr()
	mustNoError(t, d.FillSlot(m))
	const a, b = "stock", "sku253"
	slot := &d.slots[aggSlot(a)]
	for _, name := range []string{"other_slot", "count", "bytes", "acl", "resp3", "waiting", "tracking", "policy", "sample", "busy", "locked"} {
		t.Run(name, func(t *testing.T) {
			r := &Request{Batch: &sync.WaitGroup{}, OpStr: "MGET", Multi: queryArgs("MGET", a, b)}
			switch name {
			case "other_slot":
				r.Multi = queryArgs("MGET", a, "other")
			case "count":
				r.Multi = queryArgs("MGET", a, b, a, b)
			case "bytes":
				r.Multi = queryArgs("MGET", a, "{stock}"+strings.Repeat("b", 8192))
			case "acl":
				r.ACLIdentity = &SessionACLIdentity{}
			case "resp3":
				r.resp3 = true
			case "waiting":
				r.writes = &sessionWrites{}
			case "tracking":
				r.tracking = &trackingState{}
				r.cacheNext = "YES"
			case "policy":
				r.readRule = &readRule{}
			case "sample":
				r.latency = &latencyProbe{}
			case "busy":
				bc := slot.primaryBackend(slot.state.Load(), r)
				bc.splitBusy.Store(true)
				defer bc.splitBusy.Store(false)
			case "locked":
				m := d.GetSlot(aggSlot(a))
				m.Locked = true
				mustNoError(t, d.FillSlot(m))
				defer func() { m.Locked = false; mustNoError(t, d.FillSlot(m)) }()
			}
			if d.tryPackedSplit(r, len(r.Multi)-1, 1, nil) || r.splitCount != 0 || slot.inflightTotal() != 0 ||
				d.slots[m.Id].inflightTotal() != 0 || srv.CountCommand("MGET")+other.CountCommand("MGET") != 0 {
				t.Fatal("必须在入队和借用 slot 之前回退")
			}
		})
	}
}

// 用读完三帧才回第一条的后端检查真实流水线。第二条可能明确被拒或中途断流。
func TestDedicatedSplitReplyOwnership(t *testing.T) {
	for _, broken := range []bool{false, true} {
		t.Run(fmt.Sprintf("disconnect=%t", broken), func(t *testing.T) {
			srv := redistest.NewServer(t, nil)
			d := newTestRouterWith(t, srv.Addr(), func(c *Config) { c.WaitEnabled = true })
			w := &sessionWrites{router: d, links: make(map[string]*dedicatedConn), dirty: make(map[string]bool)}
			parent := &Request{SessionID: 45, OpStr: "MSET", OpFlag: FlagWrite, Batch: &sync.WaitGroup{}, writes: w,
				Multi: queryArgs("MSET", "a", "one", "b", "two", "a", "three")}
			id := aggSlot("a")
			addr, v, _ := d.localPrimary(id)
			l, fail := d.reserveDedicated(parent, addr, id, v, dedicatedWriter)
			if fail != nil {
				t.Fatal(fail)
			}
			front, back := net.Pipe()
			defer back.Close()
			defer l.close()
			l.timer = time.AfterFunc(time.Minute, l.expire)
			l.wire = &queryWire{conn: front, enc: redis.NewEncoder(front), dec: redis.NewDecoder(front)}
			w.links[addr] = l
			done := make(chan error, 1)
			go func() {
				defer back.Close()
				_ = back.SetDeadline(time.Now().Add(2 * time.Second))
				decoder := redis.NewDecoder(back)
				for i := range 3 {
					m, e := decoder.DecodeMultiBulk()
					if e != nil || len(m) != 3 || string(m[0].Value) != "MSET" || string(m[1].Value) != string(parent.Multi[1+2*i].Value) || string(m[2].Value) != string(parent.Multi[2+2*i].Value) {
						done <- fmt.Errorf("第 %d 条子命令错误 %v", i, e)
						return
					}
				}
				replies := "+OK\r\n-ERR second rejected\r\n+OK\r\n"
				if broken {
					replies = "+OK\r\n+O"
				}
				_, e := io.WriteString(back, replies)
				done <- e
			}()
			sub, e := d.dispatchSplit(parent, 3, 2)
			if e != nil {
				t.Fatal(e)
			}
			parent.Batch.Wait()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if len(sub) != 3 || sub[0].Resp == nil || string(sub[0].Resp.Value) != "OK" {
				t.Fatal("丢失第一条回复")
			}
			if broken {
				if !w.rejected || w.current(parent) || sub[1].Err != ErrBackendConnReset || sub[2].Err != ErrBackendConnReset {
					t.Fatal("断流后没有中止剩余子请求或仍能沿用旧连接")
				}
			} else if sub[1].Resp == nil || !sub[1].Resp.IsError() || sub[2].Resp == nil || string(sub[2].Resp.Value) != "OK" {
				t.Fatal("中间错误覆盖了后续应答")
			}
			if d.slots[id].inflightTotal() != 0 || d.slots[aggSlot("b")].inflightTotal() != 0 || srv.CountCommand("MSET") != 0 {
				t.Fatal("slot 引用泄漏或错误重发")
			}
		})
	}
}

func TestDedicatedSplitFallback(t *testing.T) {
	a, b := redistest.NewServer(t, nil), redistest.NewServer(t, nil)
	cfg := newProxyConfig()
	cfg.WaitEnabled = true
	d := newAggRouter(t, cfg, []string{a.Addr(), b.Addr()})
	keys := aggKeys(2, 2)
	first, next, other := keys[0][0], keys[0][1], keys[1][0]
	for _, tc := range []string{"peer", "locked", "bytes", "count", "acl", "caching"} {
		t.Run(tc, func(t *testing.T) {
			p := &Request{SessionID: 11, OpStr: "DEL", OpFlag: FlagWrite, Batch: &sync.WaitGroup{}, writes: &sessionWrites{router: d}}
			q := next
			n := 2
			switch tc {
			case "peer":
				q = other
			case "locked":
				m := d.GetSlot(aggSlot(next))
				m.Locked = true
				mustNoError(t, d.FillSlot(m))
				defer func() { m.Locked = false; mustNoError(t, d.FillSlot(m)) }()
			case "bytes":
				q = strings.Repeat("a", 8193)
			case "count":
				n = 129
			case "acl":
				p.ACLIdentity = &SessionACLIdentity{}
			case "caching":
				p.tracking = &trackingState{router: d}
				p.writes = nil
				p.cacheNext = "YES"
			}
			sub := p.MakeSubRequest(n)
			for i := range sub {
				sub[i].Multi = queryArgs("DEL", first)
			}
			sub[n-1].Multi = queryArgs("DEL", q)
			if d.pipelineSplit(p, sub) {
				t.Fatal("缺少回退")
			}
			for _, k := range []string{first, q} {
				if d.slots[aggSlot(k)].inflightTotal() != 0 {
					t.Fatal("试探后保留了 slot 引用")
				}
			}
			if a.CountCommand("DEL")+b.CountCommand("DEL") != 0 {
				t.Fatal("回退前已写后端")
			}
		})
	}
}

func TestSharedSplitAcrossPrimaries(t *testing.T) {
	a, b := newKVBackend().serve(t), newKVBackend().serve(t)
	d := newAggRouter(t, newProxyConfig(), []string{a.Addr(), b.Addr()})
	w := &aggWorld{t: t, router: d, session: newWireSession(t, d, nil)}
	k := aggKeys(2, 2)
	x, y, z, q := k[0][0], k[1][0], k[0][1], k[1][1]
	defer disableSubRequestStats()
	for _, test := range []struct {
		args []string
		want string
	}{
		{[]string{"MSET", x, "1", y, "2", z, "3", q, "4", y, "5", x, "6"}, "+OK\r\n"},
		{[]string{"MGET", y, x, z, q, x, y}, "*6\r\n$1\r\n5\r\n$1\r\n6\r\n$1\r\n3\r\n$1\r\n4\r\n$1\r\n6\r\n$1\r\n5\r\n"},
		{[]string{"EXISTS", x, z, q, y, y, x}, ":6\r\n"},
		{[]string{"DEL", z, y, x, q, x, y}, ":4\r\n"},
	} {
		enableSubRequestStats()
		if got := string(w.command(test.args...)); got != test.want {
			t.Fatalf("回复 %q, 预期 %q", got, test.want)
		}
		if a.CountCommand(test.args[0]) != 3 || b.CountCommand(test.args[0]) != 3 {
			t.Fatal("各主库应分别收到三条独立命令")
		}
		if n := subRequestsMade(); n != 2 {
			t.Errorf("%s 应按两个连接交接，实际 %d 个请求", test.args[0], n)
		}
	}
	for _, key := range []string{x, y, z, q} {
		if d.slots[aggSlot(key)].inflightTotal() != 0 {
			t.Fatal("未释放 slot", key)
		}
	}
}

func TestSharedSplitSlotFence(t *testing.T) {
	keys := aggKeys(2, 2)
	x, y := keys[0][0], keys[0][1]
	u, v := keys[1][0], keys[1][1]
	started, gate := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	defer release()
	first := newKVBackend()
	block := sync.OnceFunc(func() { close(started); <-gate })
	a := redistest.NewServer(t, func(args []string) *redis.Resp {
		if args[0] == "MSET" && args[1] == y {
			block()
		}
		return first.handle(args)
	})
	b, next := newKVBackend().serve(t), newKVBackend().serve(t)
	d := newAggRouter(t, newProxyConfig(), []string{a.Addr(), b.Addr()})
	w := newWireSession(t, d, nil)
	m := d.GetSlot(aggSlot(y))
	m.BackendAddr = next.Addr()
	w.send(rawRespCommand("MSET", x, "1", u, "2", y, "3", v, "4", y, "5"))
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("没有收到旧路由的第二个 slot")
	}
	done := make(chan error, 1)
	go func() { done <- d.FillSlot(m) }()
	slot := &d.slots[m.Id]
	waitUntil(t, func() bool { return slot.state.Load().locked })
	if slot.inflightTotal() != 1 {
		t.Fatal("同组重复键应共用该 slot 的一次引用")
	}
	select {
	case <-done:
		t.Fatal("后续 slot 仍有回复未到就完成了切换 slot")
	default:
	}
	release()
	if reply := string(w.readN(1)); reply != "+OK\r\n" {
		t.Fatal(reply)
	}
	select {
	case err := <-done:
		mustNoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("旧回复收齐后仍无法切换 slot")
	}
	if got := string(w.roundTrip(rawRespCommand("GET", y))); got != "$-1\r\n" ||
		a.CountCommand("MSET") != 3 || b.CountCommand("MSET") != 2 || next.CountCommand("GET") != 1 ||
		next.CountCommand("MSET") != 0 || slot.inflightTotal() != 0 {
		t.Fatalf("切换 slot 后错读、重放或未归还引用 %q", got)
	}
}

func TestSharedSplitOriginalErrorOrder(t *testing.T) {
	keys := aggKeys(2, 3)
	left, right := keys[0], keys[1]
	a := redistest.NewServer(t, func(args []string) *redis.Resp {
		if args[0] == "MSET" && args[1] == left[1] {
			return redistest.Error("later")
		}
		return redistest.OK()
	})
	b := redistest.NewServer(t, func(args []string) *redis.Resp {
		if args[0] == "MSET" && args[1] == right[0] {
			return redistest.Error("second")
		}
		return redistest.OK()
	})
	d := newAggRouter(t, newProxyConfig(), []string{a.Addr(), b.Addr()})
	w := &aggWorld{t: t, router: d, session: newWireSession(t, d, nil)}
	args := []string{"MSET", left[0], "a", right[0], "b", left[1], "c", right[1], "d", left[2], "e", right[2], "f"}
	if got := string(w.command(args...)); !strings.Contains(got, "bad mset resp: <error> value.len = 6") {
		t.Fatalf("应按键序返回第二个键的错误 %q", got)
	}
	if a.CountCommand("MSET") != 3 || b.CountCommand("MSET") != 3 || string(w.command("SET", left[0], "g")) != "+OK\r\n" {
		t.Fatal("命令丢失、重放或影响后续回复")
	}
}

func TestPackedBarrierWrites(t *testing.T) {
	store := newKVBackend()
	srv := redistest.NewServer(t, func(a []string) *redis.Resp {
		if a[0] == "WAIT" {
			return redistest.Int("1")
		}
		return store.handle(a)
	})
	d := newTestRouterWith(t, srv.Addr(), func(c *Config) { c.WaitEnabled = true })
	w := &aggWorld{t: t, router: d, session: newWireSession(t, d, nil)}
	keys := aggKeys(1, 3)[0]
	a, b, c := keys[0], keys[1], keys[2]
	enableSubRequestStats()
	defer disableSubRequestStats()
	slot := &d.slots[aggSlot(a)]
	bc := slot.primaryBackend(slot.state.Load(), &Request{SessionID: w.session.session.Id})
	bc.splitBusy.Store(true)
	if got := string(w.command("MSET", a, "one", b, "two", c, "three", a, "last")); got != "+OK\r\n" {
		t.Fatal(got)
	}
	if !bc.splitBusy.Swap(false) {
		t.Fatal("专属写连接错误地归还了共享连接的名额")
	}
	if got := string(w.command("WAIT", "1", "100")); got != ":1\r\n" {
		t.Fatal(got)
	}
	if got := string(w.command("MGET", a, b, c)); got != "*3\r\n$4\r\nlast\r\n$3\r\ntwo\r\n$5\r\nthree\r\n" {
		t.Fatal(got)
	}
	if got := string(w.command("DEL", b, b, a, c)); got != ":3\r\n" {
		t.Fatal(got)
	}
	if srv.CountCommand("MSET") != 4 || srv.CountCommand("WAIT") != 1 || srv.CountCommand("MGET") != 3 || srv.CountCommand("DEL") != 4 {
		t.Fatal("逐键命令数量不符")
	}
	if n := subRequestsMade(); n != 0 {
		t.Errorf("单连接写仍产生 %d 个完整子请求", n)
	}
	d.dedicated.mu.Lock()
	defer d.dedicated.mu.Unlock()
	if len(d.dedicated.entries) != 1 {
		t.Fatal("确认没有复用同一条写连接")
	}
	for link := range d.dedicated.entries {
		for _, k := range keys {
			if !link.dependsOn(aggSlot(k)) || d.slots[aggSlot(k)].inflightTotal() != 0 {
				t.Fatal("写入 slot 依赖或在途计数错误", k)
			}
		}
	}
}
