package proxy

import (
	"math"
	"strconv"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

const dedicatedWriter = "write_barrier"

func (c *Config) writeBarriers() bool { return c != nil && (c.WaitEnabled || c.WaitAOFEnabled) }

// 连接上的 woff 由 Valkey 在写入传播时推进。每个会话按主库保留原连接，
// 不能在共享池或重连后使用别人的偏移。只有会话的有序 reader 访问此表。
type sessionWrites struct {
	router   *Router
	links    map[string]*dedicatedConn
	dirty    map[string]bool
	rejected bool // 本次转发至少一个写没有送出，禁止镜像原命令。
}

func (w *sessionWrites) close() {
	for _, l := range w.links {
		l.close()
	}
}

func barrierLost() *redis.Resp {
	return redis.NewErrorf("TRYAGAIN write connection lost, RESET or reconnect before new writes")
}

func (w *sessionWrites) connection(r *Request, addr string, id int, version uint64, deadline time.Time) (*dedicatedConn, *redis.Resp) {
	d := w.router
	if w.links == nil {
		w.links = make(map[string]*dedicatedConn)
		w.dirty = make(map[string]bool)
	}
	if !w.current(r) || !d.samePrimary(id, addr, version) {
		return nil, barrierLost()
	}
	if l := w.links[addr]; l != nil {
		if l.ctx.Err() == nil && l.db == r.Database && l.wire.resp3 == r.resp3 {
			return l, nil
		}
		if w.dirty[addr] {
			return nil, barrierLost()
		}
		l.close()
		delete(w.links, addr)
	}
	l, fail := d.openDedicated(r, addr, id, version, dedicatedWriter, deadline)
	if fail != nil {
		return nil, fail
	}
	w.links[addr] = l
	return l, nil
}

// 路由已选定主库，完成时沿用共享写入的回包、批次和缓存失效路径。
// 同步交接可避免同一连接同时接受两个写协程或让后序 GET 越过写入。
func (w *sessionWrites) forward(bc *BackendConn, r *Request) {
	r.latency.enqueue()
	if r.Batch != nil {
		r.Batch.Add(1)
	}
	l, fail := w.beginWrite(bc, r, r.aggFences)
	if fail != nil {
		w.rejected = true
		bc.setResponse(r, fail, nil)
		return
	}
	r.acceptCost(l)
	budget := dedicatedReplyBudget
	v, e := l.call(r.Multi, &budget)
	l.setWaiting(false)
	if e != nil {
		bc.setResponse(r, nil, ErrBackendConnReset)
		return
	}
	bc.setResponse(r, v, nil)
}

// 在发出首字节前复查身份、连接和本次写涉及的全部 slot，保留原连接的复制偏移。
func (w *sessionWrites) beginWrite(bc *BackendConn, r *Request, extra []*slotStripe) (*dedicatedConn, *redis.Resp) {
	deadline := time.Now().Add(dedicatedIOTimeout)
	stripe := r.SlotStripe
	if stripe == nil && len(extra) > 0 {
		stripe = extra[0]
	}
	if stripe == nil {
		return nil, topologyRetry()
	}
	id := int(stripe.slotID)
	_, version, _ := w.router.localPrimary(id)
	l, fail := w.connection(r, bc.addr, id, version, deadline)
	if fail != nil {
		return nil, fail
	}
	if l.wire.conn.SetDeadline(deadline) != nil || !w.current(r) || !l.rememberWrite(w.router, id, extra) {
		l.stop("failed")
		return nil, barrierLost()
	}
	w.dirty[bc.addr] = true
	l.setWaiting(true)
	return l, nil
}

func parseWait(r *Request) (time.Duration, bool) {
	a := r.Multi
	n := 3
	if r.OpStr == "WAITAOF" {
		n = 4
	}
	if len(a) != n {
		return 0, false
	}
	for i := 1; i < n; i++ {
		value, ok := decimalUint(a[i].Value)
		if !ok || len(a[i].Value) > 1 && a[i].Value[0] == '0' {
			return 0, false
		}
		switch {
		case i == n-1:
			if value > math.MaxInt32*1000 {
				return 0, false
			}
			return time.Duration(value) * time.Millisecond, true
		case i == 1 && n == 4 && value > 1 || value > math.MaxInt32:
			return 0, false
		}
	}
	return 0, false
}

type waitCounts struct{ local, replicas int64 }

func readWaitCounts(v *redis.Resp, aof bool) (waitCounts, bool) {
	integer := func(r *redis.Resp) (int64, bool) {
		if r == nil || !r.IsInt() {
			return 0, false
		}
		n, e := strconv.ParseInt(string(r.Value), 10, 64)
		return n, e == nil && n >= 0 && n <= math.MaxInt32
	}
	var out waitCounts
	if aof {
		if v == nil || !v.IsArray() || len(v.Array) != 2 {
			return out, false
		}
		n, ok := integer(v.Array[0])
		if !ok || n > 1 {
			return out, false
		}
		out.local = n
		v = v.Array[1]
	}
	n, ok := integer(v)
	out.replicas = n
	return out, ok
}

// 整个等待只计一次失败，按最先返回的原因归类，其他组被动撤销不重复计算。
func (d *Router) waitLost() *redis.Resp {
	d.failures.waitLost.Add(1)
	return barrierLost()
}

func (s *Session) waitForWrites(d *Router, r *Request) *redis.Resp {
	timeout, ok := parseWait(r)
	if !ok {
		return redis.NewErrorf("ERR invalid replication wait arguments")
	}
	if !s.waitForPrevious(time.Now().Add(dedicatedIOTimeout)) {
		d.failures.waitPending.Add(1)
		return redis.NewErrorf("TRYAGAIN earlier commands still pending")
	}
	w := s.writes
	if w == nil || len(w.dirty) == 0 {
		d.failures.waitNoWrites.Add(1)
		return redis.NewErrorf("TRYAGAIN no retained write connection in this session")
	}
	if !w.current(r) {
		return d.waitLost()
	}
	// 先固定全部 slot 和连接。预检失败时没有任何一组开始等待。
	leases := make([]*dedicatedConn, 0, len(w.dirty))
	var small [8]*slotStripe
	pinned := small[:0]
	defer func() {
		for _, stripe := range pinned {
			stripe.inflight.Add(-1)
		}
	}()
	var until time.Time
	if timeout > 0 {
		until = time.Now().Add(timeout + dedicatedIOTimeout)
	}
	deadline := time.Now().Add(dedicatedIOTimeout)
	for addr := range w.dirty {
		l := w.links[addr]
		for id := range l.writes.each {
			st, stripe, ok := d.slots[id].tryAcquireRoutingSnapshot(r)
			if !ok {
				return d.waitLost()
			}
			pinned = append(pinned, stripe)
			if st.backendBC.Addr() != addr || st.migrateBC != nil || l.ctx.Err() != nil {
				return d.waitLost()
			}
		}
		if l.wire.conn.SetWriteDeadline(deadline) != nil || l.wire.conn.SetReadDeadline(until) != nil {
			return d.waitLost()
		}
		leases = append(leases, l)
	}
	s.blocked.Store(true)
	defer s.blocked.Store(false)
	type waitResult struct {
		reply *redis.Resp
		lost  bool
	}
	wait := func(l *dedicatedConn) waitResult {
		finish := s.startWaiting(l)
		budget := 16 << 10
		reply, e := l.call(r.Multi, &budget)
		finish()
		return waitResult{reply: reply, lost: e != nil}
	}
	// 一个主库直接在当前有序循环等待。多个主库仍独立等待，任一失败时
	// 可以立刻关闭其他可能无限阻塞的连接。
	var single waitResult
	var replies chan waitResult
	if len(leases) == 1 {
		single = wait(leases[0])
	} else {
		replies = make(chan waitResult, len(leases))
		for _, l := range leases {
			go func() { replies <- wait(l) }()
		}
	}
	aof := r.OpStr == "WAITAOF"
	counts := waitCounts{local: 1, replicas: math.MaxInt32}
	var fail *redis.Resp
	for range leases {
		res := single
		if replies != nil {
			res = <-replies
		}
		if fail != nil {
			continue
		}
		v := res.reply
		if res.lost {
			fail = d.waitLost()
		} else if v != nil && v.IsError() {
			d.failures.waitReplyError.Add(1)
			fail = v
		} else if current, ok := readWaitCounts(v, aof); !ok {
			d.failures.waitReplyError.Add(1)
			fail = redis.NewErrorf("ERR invalid replication wait reply")
		} else {
			counts.local = min(counts.local, current.local)
			counts.replicas = min(counts.replicas, current.replicas)
		}
		// 某一组拒绝时其他组可能处于无限等待。关闭未确认的链路，禁止把后续回复误作新请求。
		if fail != nil && len(leases) > 1 {
			w.close()
		}
	}
	if fail != nil {
		return fail
	}
	if !w.current(r) {
		return d.waitLost()
	}
	if aof {
		return arrayReply(intReply(counts.local), intReply(counts.replicas))
	}
	return intReply(counts.replicas)
}
