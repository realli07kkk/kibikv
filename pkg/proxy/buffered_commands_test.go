package proxy

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
)

func TestBufferedReplyQueueWrap(t *testing.T) {
	q := NewRequestChanBuffer(4)
	var items [12]*Request
	for i := range items {
		items[i] = &Request{UnixNano: int64(i)}
	}
	if !q.pushGroup(items[:3]) {
		t.Fatal("首组未入队")
	}
	var buf [5]*Request
	check := func(off, n int) {
		t.Helper()
		if got := q.PopBatch(buf[:n]); got != n {
			t.Fatalf("出队 %d，预期 %d", got, n)
		}
		for i, r := range buf[:n] {
			if r != items[off+i] {
				t.Fatalf("第 %d 项出队错序", off+i)
			}
		}
	}
	check(0, 2)
	if !q.pushGroup(items[3:6]) || q.Buffered() != 4 {
		t.Fatal("跨队尾发布失败")
	}
	check(2, 3)
	if !q.pushGroup(items[6:]) || q.Buffered() != 7 {
		t.Fatal("扩容丢失旧请求")
	}
	q.Close()
	if q.pushGroup(items[:2]) {
		t.Fatal("关闭后应保留请求所有权")
	}
	check(5, 5)
	check(10, 2)
	if q.PopBatch(buf[:]) != 0 {
		t.Fatal("关闭后队列未排空")
	}
}

func TestSharedQueueGroupWrap(t *testing.T) {
	bc := &BackendConn{}
	bc.initQueue()
	bc.queue = newBackendQueue(4)
	var req [6]*Request
	for i := range req {
		req[i] = &Request{Batch: &sync.WaitGroup{}}
	}
	if !bc.tryPushGroup(req[:3]) || bc.tryPushGroup(req[3:]) || bc.queue.length() != 3 {
		t.Fatal("队列不足时不应占用部分位置")
	}
	var first [2]*Request
	if bc.dequeueBatch(first[:]) != 2 || first[0] != req[0] || first[1] != req[1] {
		t.Fatal("首批出队错序")
	}
	for _, r := range first {
		bc.setResponse(r, RespOK, nil)
	}
	if !bc.tryPushGroup(req[3:]) || !bc.queue.full() {
		t.Fatal("不能绕回预留队尾")
	}
	var second [3]*Request
	if bc.dequeueBatch(second[:]) != 3 {
		t.Fatal("跨边界出队数量错误")
	}
	for i, r := range second {
		if r != req[2+i] {
			t.Fatal("跨边界错序")
		}
		bc.setResponse(r, RespOK, nil)
	}
	bc.Close()
	if bc.tryPushGroup(req[:2]) || bc.queue.length() != 0 {
		t.Fatal("关闭后仍新接收请求")
	}
	for i, r := range req {
		r.Batch.Wait()
		if !r.IsDone() || (r.Err == ErrBackendConnReset) != (i == 5) {
			t.Fatalf("请求 %d 完成异常 %v", i, r.Err)
		}
	}
}

func TestBufferedSharedTwoPrimaries(t *testing.T) {
	a, b := newKVBackend().serve(t), newKVBackend().serve(t)
	cfg := newProxyConfig()
	cfg.ProxyRawPassthrough, cfg.ProxyMultiKeyAggregate = true, false
	d := newAggRouter(t, cfg, []string{a.Addr(), b.Addr()})
	w := newWireSession(t, d, nil)
	keys := aggKeys(2, 2)
	x, y := keys[0][0], keys[1][0]
	lane := func(key string) *BackendConn {
		slot := &d.slots[aggSlot(key)]
		return slot.primaryBackend(slot.state.Load(), &Request{SessionID: w.session.Id})
	}
	one, two := lane(x), lane(y)
	beforeA, beforeB := one.flushes.Load(), two.flushes.Load()
	cmds := [][]string{
		{"SET", x, "a"}, {"SET", y, "b"}, {"GET", y}, {"GET", x},
		{"DEL", x}, {"DEL", y}, {"GET", x}, {"GET", y},
	}
	var wire []byte
	for _, c := range cmds {
		wire = append(wire, rawRespCommand(c...)...)
	}
	w.send(wire)
	if got := string(w.readN(len(cmds))); got != "+OK\r\n+OK\r\n$1\r\nb\r\n$1\r\na\r\n:1\r\n:1\r\n$-1\r\n$-1\r\n" {
		t.Fatal("跨主库流水线错序", got)
	}
	for _, v := range []*redistest.Server{a, b} {
		if v.CountCommand("SET") != 1 || v.CountCommand("GET") != 2 || v.CountCommand("DEL") != 1 {
			t.Fatal("命令丢失或重放", v.Commands())
		}
	}
	if one.flushes.Load()-beforeA != 1 || two.flushes.Load()-beforeB != 1 {
		t.Fatalf("每个主库的四条命令应各刷出一次，得到 %d 和 %d", one.flushes.Load()-beforeA, two.flushes.Load()-beforeB)
	}
	waitUntil(t, func() bool { return d.pipeline.live.Load() == 0 && w.session.flow.finished.Load() == int64(len(cmds)) })
	for _, tail := range []string{"MGET", "EXISTS"} {
		enableSubRequestStats()
		beforeA, beforeB = one.flushes.Load(), two.flushes.Load()
		sequence := append(rawRespCommand("SET", x, "c"), rawRespCommand("SET", y, "d")...)
		w.send(append(sequence, rawRespCommand(tail, y, x, y)...))
		got := string(w.readN(3))
		n := subRequestsMade()
		disableSubRequestStats()
		want := "+OK\r\n+OK\r\n"
		if tail == "MGET" {
			want += "*3\r\n$1\r\nd\r\n$1\r\nc\r\n$1\r\nd\r\n"
		} else {
			want += ":3\r\n"
		}
		if got != want || a.CountCommand(tail) != 1 || b.CountCommand(tail) != 2 {
			t.Fatalf("%s 重复键或顺序错误 %q", tail, got)
		}
		if n != 2 || one.flushes.Load()-beforeA != 1 || two.flushes.Load()-beforeB != 1 {
			t.Errorf("%s 预期两个子请求，每个主库各刷出一次，得到 %d, %d, %d", tail, n, one.flushes.Load()-beforeA, two.flushes.Load()-beforeB)
		}
		waitUntil(t, func() bool {
			return d.pipeline.live.Load() == 0 && w.session.flow.finished.Load() == w.session.Ops.Load()
		})
	}
}

func TestBufferedAdmissionAndShortFrame(t *testing.T) {
	for _, barrier := range []bool{false, true} {
		t.Run(fmt.Sprint(barrier), func(t *testing.T) {
			srv := newKVBackend().serve(t)
			d := newTestRouterWith(t, srv.Addr(), func(c *Config) { c.WaitEnabled, c.ProxyRawPassthrough = barrier, true })
			p, err := compileCommandPolicy([]byte(`[{"id":"protect","mode":"enforce","action":"deny","commands":["SET"],"match":{"key_type":"prefix","key":"private:"}}]`))
			mustNoError(t, err)
			p.install(d, "")
			w := newWireSession(t, d, nil)
			// 中间一条被拒，末条只送半包，前面的回复不能等客户端补齐它。
			var wire []byte
			for _, key := range []string{"a", "private:b", "c"} {
				wire = append(wire, rawRespCommand("SET", key, key)...)
			}
			next := rawRespCommand("SET", "d", "d")
			w.send(append(wire, next[:len(next)-2]...))
			if got := string(w.readN(3)); got != "+OK\r\n-"+commandDenied+"\r\n+OK\r\n" {
				t.Fatalf("准入结果错误 %q", got)
			}
			if srv.CountCommand("SET") != 2 {
				t.Fatal("拒绝命令或半包进入后端")
			}
			w.send(append(next[len(next)-2:], rawRespCommand("GET", "d")...))
			if got := string(w.readN(2)); got != "+OK\r\n$1\r\nd\r\n" || srv.CountCommand("SET") != 3 {
				t.Fatalf("补齐后未按序执行 %q", got)
			}
			waitUntil(t, func() bool { return d.pipeline.live.Load() == 0 })
		})
	}
}

func TestBufferedTailBusy(t *testing.T) {
	a, b := newKVBackend().serve(t), newKVBackend().serve(t)
	cfg := newProxyConfig()
	cfg.ProxyRawPassthrough, cfg.ProxyMultiKeyAggregate = true, false
	d := newAggRouter(t, cfg, []string{a.Addr(), b.Addr()})
	w := newWireSession(t, d, nil)
	keys := aggKeys(2, 1)
	x, y := keys[0][0], keys[1][0]
	lane := func(key string) *BackendConn {
		slot := &d.slots[aggSlot(key)]
		return slot.primaryBackend(slot.state.Load(), &Request{SessionID: w.session.Id})
	}
	one, two := lane(x), lane(y)
	two.splitBusy.Store(true)
	defer two.splitBusy.Store(false)
	sequence := append(rawRespCommand("SET", x, "a"), rawRespCommand("SET", y, "b")...)
	w.send(append(sequence, rawRespCommand("MGET", x, y, y, x)...))
	if got := string(w.readN(3)); got != "+OK\r\n+OK\r\n*4\r\n$1\r\na\r\n$1\r\nb\r\n$1\r\nb\r\n$1\r\na\r\n" {
		t.Fatal("回退后错序", got)
	}
	for _, srv := range []*redistest.Server{a, b} {
		if srv.CountCommand("SET") != 1 || srv.CountCommand("MGET") != 2 {
			t.Fatal("回退后漏发或重发", srv.Commands())
		}
	}
	waitUntil(t, func() bool { return d.pipeline.live.Load() == 0 })
	if one.splitBusy.Load() || !two.splitBusy.Load() ||
		d.slots[aggSlot(x)].inflightTotal() != 0 || d.slots[aggSlot(y)].inflightTotal() != 0 {
		t.Fatal("试探失败后连接名额或 slot 计数有误")
	}
}

func TestBufferedBehindEarlierReply(t *testing.T) {
	a, b := newKVBackend().serve(t), newKVBackend().serve(t)
	cfg := newProxyConfig()
	cfg.ProxyRawPassthrough, cfg.ProxyMultiKeyAggregate = true, false
	d := newAggRouter(t, cfg, []string{a.Addr(), b.Addr()})
	w := newWireSession(t, d, nil)
	keys := aggKeys(2, 1)
	x, y := keys[0][0], keys[1][0]
	// net.Pipe 的另一端暂不取走第一条回复。第二段已经完整到达，
	// 无须等第一条在前端写完才可以按主库入队。
	w.send(rawRespCommand("GET", x))
	waitUntil(t, func() bool { return w.session.pipeline.output.Load() != 0 })
	enableSubRequestStats()
	defer disableSubRequestStats()
	wire := append(rawRespCommand("SET", x, "1"), rawRespCommand("sEt", y, "2")...)
	w.send(append(wire, rawRespCommand("mGet", y, x, y)...))
	waitUntil(t, func() bool { return a.CountCommand("MGET") == 1 && b.CountCommand("MGET") == 2 })
	if w.session.flow.finished.Load() != 0 {
		t.Fatal("第一条应答未写完，完成计数却已推进")
	}
	if got := string(w.readN(4)); got != "$-1\r\n+OK\r\n+OK\r\n*3\r\n$1\r\n2\r\n$1\r\n1\r\n$1\r\n2\r\n" {
		t.Fatal("分段到达后回复有误", got)
	}
	if n := subRequestsMade(); n != 2 {
		t.Fatalf("已有前序请求时退回逐键入队，实际子请求 %d", n)
	}
	waitUntil(t, func() bool { return d.pipeline.live.Load() == 0 && w.session.flow.finished.Load() == 4 })
}

func TestBufferedInputBeforePause(t *testing.T) {
	srv := newKVBackend().serve(t)
	d := newTestRouterWith(t, srv.Addr(), func(c *Config) { c.SessionPipelineBytes = 100 })
	front, back := net.Pipe()
	defer back.Close()
	s := NewSession(front, d.config)
	defer s.CloseWithError(nil)
	s.initPipeline(d)
	q := NewRequestChan()
	defer q.Close()
	s.bufferedCommands = &bufferedCommands{tasks: q}
	r := newRequest()
	r.Multi, r.OpStr, r.OpFlag = queryArgs("DEL", "key"), "DEL", FlagWrite
	mustNoError(t, s.pipeline.receive(70))
	s.trackInput(r, 0)
	s.stageCommand(r)
	if !s.pipeline.chargeReply(40) {
		t.Fatal("前一条回复未计费")
	}
	done := make(chan bool, 1)
	go func() { done <- s.waitForPipeline(d) }()
	waitUntil(t, func() bool { return s.pipeline.paused.Load() })
	if q.Buffered() != 1 {
		t.Fatal("暂停时尚有已计费的输入没有投递")
	}
	item, _ := q.PopFront()
	if item != r {
		t.Fatal("入队的是其他请求")
	}
	r.Batch.Wait()
	s.finishCacheWrite(r, d)
	releaseRequest(r)
	select {
	case ok := <-done:
		if !ok || s.hasBufferedCommands() || s.pipeline.pending() != 40 {
			t.Fatal("归还到低水位后未恢复")
		}
	case <-time.After(time.Second):
		t.Fatal("读循环仍在等待自己尚未提交的输入")
	}
	s.returnPipeline(0, 40)
	if d.pipeline.live.Load() != 0 || srv.CountCommand("DEL") != 1 {
		t.Fatal("额度泄漏或命令次数错误")
	}
}

// 后端先读完两条才回第一条。检测独享写路径是否仍逐条交替收发。
func TestBufferedDedicatedReplies(t *testing.T) {
	srv := redistest.NewServer(t, nil)
	d := newTestRouterWith(t, srv.Addr(), func(c *Config) { c.WaitEnabled, c.ProxyRawPassthrough = true, true })
	front, client := net.Pipe()
	defer client.Close()
	mustNoError(t, client.SetDeadline(time.Now().Add(3*time.Second)))
	s := NewSession(front, d.config)
	defer s.CloseWithError(nil)
	x, y := "stock", "cost"
	id := aggSlot(x)
	addr, version, _ := d.localPrimary(id)
	l, fail := d.reserveDedicated(&Request{SessionID: s.Id}, addr, id, version, dedicatedWriter)
	if fail != nil {
		t.Fatal(fail)
	}
	defer l.close()
	conn, back := net.Pipe()
	defer back.Close()
	mustNoError(t, back.SetDeadline(time.Now().Add(2*time.Second)))
	l.timer = time.AfterFunc(time.Minute, l.expire)
	l.wire = &queryWire{conn: conn, enc: redis.NewEncoder(conn), dec: redis.NewDecoder(conn)}
	s.writes = &sessionWrites{router: d, links: map[string]*dedicatedConn{addr: l}, dirty: make(map[string]bool)}
	s.Start(d)
	request := append(rawRespCommand("SET", x, "5"), rawRespCommand("INCR", y)...)
	if _, err := client.Write(request); err != nil {
		t.Fatal(err)
	}
	wire := make([]byte, len(request))
	if _, err := io.ReadFull(back, wire); err != nil || !bytes.Equal(wire, request) {
		t.Fatalf("同一主库未连续收到命令 %q %v", wire, err)
	}
	replies := "-ERR first rejected\r\n:7\r\n"
	_, err := io.WriteString(back, replies)
	mustNoError(t, err)
	in := make([]byte, len(replies))
	_, err = io.ReadFull(client, in)
	mustNoError(t, err)
	if string(in) != replies || d.slots[id].inflightTotal() != 0 || d.slots[aggSlot(y)].inflightTotal() != 0 || srv.CountCommand("SET") != 0 {
		t.Fatal("回复错位、引用未释放或错误重试", string(in))
	}
}

func TestBufferedLostPeerStopsLaterWrites(t *testing.T) {
	a, b := redistest.NewServer(t, nil), redistest.NewServer(t, nil)
	cfg := newProxyConfig()
	cfg.WaitEnabled = true
	d := newAggRouter(t, cfg, []string{a.Addr(), b.Addr()})
	w := &sessionWrites{router: d, links: make(map[string]*dedicatedConn), dirty: make(map[string]bool)}
	keys := aggKeys(2, 2)
	x, y, z := keys[0][0], keys[1][0], keys[0][1]
	var sent [2]bytes.Buffer
	for i, key := range []string{x, y} {
		id := aggSlot(key)
		addr, version, _ := d.localPrimary(id)
		l, fail := d.reserveDedicated(&Request{SessionID: 13}, addr, id, version, dedicatedWriter)
		if fail != nil {
			t.Fatal(fail)
		}
		defer l.close()
		front, back := net.Pipe()
		defer back.Close()
		l.timer = time.AfterFunc(time.Minute, l.expire)
		l.wire = &queryWire{conn: front, enc: redis.NewEncoder(&sent[i]), dec: redis.NewDecoder(bytes.NewBufferString(":1\r\n:2\r\n"))}
		w.links[addr], w.dirty[addr] = l, true
		if i == 1 {
			// 第二条连接会在更新写时限时发现断开。
			back.Close()
		}
	}
	var batch []*Request
	for _, k := range []string{x, y, z} {
		batch = append(batch, &Request{SessionID: 13, OpStr: "INCR", OpFlag: FlagWrite, writes: w,
			Batch: &sync.WaitGroup{}, Multi: queryArgs("INCR", k)})
	}
	if !d.sendDedicated(batch, true) {
		t.Fatal("没有在已有写连接上发送")
	}
	for _, r := range batch {
		r.Batch.Wait()
		if r.Err != nil || r.Resp == nil || r.SlotStripe != nil {
			t.Fatal("没有完整配对应答或释放 slot", r.Err)
		}
	}
	if !bytes.Equal(sent[0].Bytes(), rawRespCommand("INCR", x)) || sent[1].Len() != 0 ||
		string(batch[0].Resp.Value) != "1" || !batch[1].Resp.IsError() || !batch[2].Resp.IsError() ||
		!w.rejected || w.current(batch[0]) {
		t.Fatalf("失去复制偏移后仍继续发送，A 收到 %q，B 收到 %q", sent[0].Bytes(), sent[1].Bytes())
	}
}

// 同一客户端先往两个主库各写一条，后续流水线必须沿用这两条写连接。
// 主库 A 要等主库 B 也收到写才应答。两端各自 FIFO，客户端按原始次序收齐。
func TestBufferedWritesExistingPrimaries(t *testing.T) {
	keys := aggKeys(2, 2)
	a, b, c := keys[0][0], keys[1][0], keys[0][1]
	received := make(chan struct{}, 1)
	first := redistest.NewServer(t, func(cmd []string) *redis.Resp {
		switch cmd[0] {
		case "INCR":
			if cmd[1] == a {
				select {
				case <-received:
					return redistest.Int("1")
				case <-time.After(time.Second):
					return redistest.Error("ERR missing peer")
				}
			}
			return redistest.Int("3")
		case "WAIT":
			return redistest.Int("2")
		}
		return redistest.OK()
	})
	second := redistest.NewServer(t, func(cmd []string) *redis.Resp {
		switch cmd[0] {
		case "INCR":
			received <- struct{}{}
			return redistest.Int("2")
		case "WAIT":
			return redistest.Int("1")
		}
		return redistest.OK()
	})
	cfg := newProxyConfig()
	cfg.WaitEnabled, cfg.ProxyRawPassthrough = true, true
	d := newAggRouter(t, cfg, []string{first.Addr(), second.Addr()})
	w := newWireSession(t, d, nil)
	for _, k := range []string{a, b} {
		if got := string(w.roundTrip(rawRespCommand("SET", k, "0"))); got != "+OK\r\n" {
			t.Fatal(got)
		}
	}
	var wire []byte
	for _, k := range []string{a, b, c} {
		wire = append(wire, rawRespCommand("INCR", k)...)
	}
	w.send(append(wire, rawRespCommand("WAIT", "1", "1000")...))
	if got := string(w.readN(4)); got != ":1\r\n:2\r\n:3\r\n:1\r\n" {
		t.Fatalf("跨主库命令或 WAIT 确认异常 %q", got)
	}
	if first.CountCommand("INCR") != 2 || second.CountCommand("INCR") != 1 || first.CountCommand("WAIT") != 1 || second.CountCommand("WAIT") != 1 {
		t.Fatal("后端命令重复或缺失")
	}
	for _, k := range []string{a, b, c} {
		if d.slots[aggSlot(k)].inflightTotal() != 0 {
			t.Fatal("slot 引用泄漏", k)
		}
	}
}
