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
	version  uint64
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
	if len(w.dirty) == 0 && w.version != version {
		w.close()
		clear(w.links)
	}
	if len(w.links) == 0 {
		w.version = version
	}
	if w.version != version || !d.queryCurrent(r, version) {
		return nil, barrierLost()
	}
	for dirty := range w.dirty {
		if w.links[dirty].ctx.Err() != nil {
			return nil, barrierLost()
		}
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
	// 合并的 MSET、DEL 已经持有每个键的在途计数。选取该主库的稳定槽
	// 仅作为后续 WAIT 的连接锚点，等待时还要核对整个拓扑代际。
	if id < 0 {
		for i := range d.slots {
			st := d.slots[i].state.Load()
			if st != nil && !st.locked && st.migrateBC == nil && st.backendBC != nil && st.backendBC.Addr() == addr {
				id = i
				break
			}
		}
	}
	if id < 0 {
		return nil, topologyRetry()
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
	deadline := time.Now().Add(dedicatedIOTimeout)
	l, fail := w.connection(r, bc.addr, -1, w.router.topoVersion.Load(), deadline)
	if fail != nil {
		w.rejected = true
		bc.setResponse(r, fail, nil)
		return
	}
	if l.wire.conn.SetDeadline(deadline) != nil || !w.router.queryCurrent(r, w.version) {
		l.stop("failed")
		w.rejected = true
		bc.setResponse(r, barrierLost(), nil)
		return
	}
	w.dirty[bc.addr] = true
	l.setWaiting(true)
	budget := dedicatedReplyBudget
	v, e := l.call(r.Multi, &budget)
	l.setWaiting(false)
	if e != nil {
		bc.setResponse(r, nil, ErrBackendConnReset)
		return
	}
	bc.setResponse(r, v, nil)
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

func (s *Session) waitForWrites(d *Router, r *Request) *redis.Resp {
	timeout, ok := parseWait(r)
	if !ok {
		return redis.NewErrorf("ERR invalid replication wait arguments")
	}
	if !s.waitForPrevious(time.Now().Add(dedicatedIOTimeout)) {
		return redis.NewErrorf("TRYAGAIN earlier commands still pending")
	}
	w := s.writes
	if w == nil || len(w.dirty) == 0 {
		return redis.NewErrorf("TRYAGAIN no retained write connection in this session")
	}
	if !d.queryCurrent(r, w.version) {
		return barrierLost()
	}
	// 先固定全部槽和连接。预检失败时没有任何一组开始等待。
	leases := make([]*dedicatedConn, 0, len(w.dirty))
	var until time.Time
	if timeout > 0 {
		until = time.Now().Add(timeout + dedicatedIOTimeout)
	}
	deadline := time.Now().Add(dedicatedIOTimeout)
	for addr := range w.dirty {
		l := w.links[addr]
		stripe := l.pin(d, r, w.version)
		if stripe == nil {
			return barrierLost()
		}
		defer stripe.inflight.Add(-1)
		if l.wire.conn.SetWriteDeadline(deadline) != nil || l.wire.conn.SetReadDeadline(until) != nil {
			return barrierLost()
		}
		leases = append(leases, l)
	}
	s.blocked.Store(true)
	defer s.blocked.Store(false)
	replies := make(chan *redis.Resp, len(leases))
	for _, l := range leases {
		go func() {
			finish := s.startWaiting(l)
			budget := 16 << 10
			reply, e := l.call(r.Multi, &budget)
			finish()
			if e != nil {
				reply = barrierLost()
			}
			replies <- reply
		}()
	}
	aof := r.OpStr == "WAITAOF"
	counts := waitCounts{local: 1, replicas: math.MaxInt32}
	var fail *redis.Resp
	for range leases {
		v := <-replies
		if fail != nil {
			continue
		}
		if v != nil && v.IsError() {
			fail = v
		} else if current, ok := readWaitCounts(v, aof); !ok {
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
	if !d.queryCurrent(r, w.version) {
		return barrierLost()
	}
	if aof {
		return arrayReply(intReply(counts.local), intReply(counts.replicas))
	}
	return intReply(counts.replicas)
}
