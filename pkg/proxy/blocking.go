package proxy

import (
	"crypto/tls"
	"math"
	"strconv"
	"syscall"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

const (
	dedicatedBlocking    = "blocking"
	dedicatedIOTimeout   = 5 * time.Second
	dedicatedReplyBudget = 64 << 20
)

type waitingPlan struct {
	keys    requestKeys
	block   bool
	timeout time.Duration
}

// 只在 Reactor 的慢路径分流时使用，不在事件循环中遍历所有键。
func mayWait(op string, a []*redis.Resp) bool {
	switch op {
	case "BLMOVE", "BLMPOP", "BLPOP", "BRPOP", "BRPOPLPUSH", "BZMPOP", "BZPOPMAX", "BZPOPMIN":
		return true
	case "XREAD", "XREADGROUP":
		p, e := parseWaiting(op, a)
		return e == nil && p.block
	}
	return false
}

func parseWaiting(op string, a []*redis.Resp) (waitingPlan, *redis.Resp) {
	n := len(a)
	start, end, timeout := 1, n-1, n-1
	wrong := func() (waitingPlan, *redis.Resp) {
		return waitingPlan{}, redis.NewErrorf("ERR wrong number of arguments for '%s' command", op)
	}
	switch op {
	case "XREAD", "XREADGROUP":
		return parseStreamRead(op, a)
	case "BLPOP", "BRPOP", "BZPOPMIN", "BZPOPMAX":
		if n < 3 {
			return wrong()
		}
	case "BRPOPLPUSH":
		if n != 4 {
			return wrong()
		}
	case "BLMOVE":
		if n != 6 {
			return wrong()
		}
		end = 3
	case "BLMPOP", "BZMPOP":
		if n < 5 {
			return wrong()
		}
		count, ok := decimalUint(a[2].Value)
		if !ok || count == 0 || count > uint64(n-4) {
			return wrong()
		}
		start, end, timeout = 3, 3+int(count), 1
		if n != end+1 && (n != end+3 || !streamTokenEqual(a[end+1].Value, "COUNT")) {
			return wrong()
		}
	default:
		return wrong()
	}
	b := a[timeout].Value
	if len(b) == 0 || len(b) > 64 {
		return wrong()
	}
	for _, ch := range b {
		if (ch < '0' || ch > '9') && ch != '.' && ch != '-' && ch != '+' && ch != 'e' && ch != 'E' {
			return waitingPlan{}, redis.NewErrorf("ERR invalid timeout")
		}
	}
	sec, e := strconv.ParseFloat(string(b), 64)
	if e != nil || sec < 0 || math.IsNaN(sec) || sec > math.MaxInt32 {
		return waitingPlan{}, redis.NewErrorf("ERR invalid timeout")
	}
	return waitingPlan{keys: checkedKeys{args: a[start:end]}.policyKeys(), block: true, timeout: time.Duration(math.Ceil(sec*1000)) * time.Millisecond}, nil
}

// 参数值、组名、消费者名与 stream key 都可能正好叫 BLOCK 或 STREAMS。
// 只在选项位置接受完整的 ASCII 标记，避免带 NUL 的选项穿透到共享连接。
func parseStreamRead(op string, a []*redis.Resp) (waitingPlan, *redis.Resp) {
	var p waitingPlan
	var group bool
	for i := 1; i < len(a); i++ {
		token := a[i].Value
		switch {
		case streamTokenEqual(token, "GROUP") && op == "XREADGROUP" && !group && i+2 < len(a):
			group = true
			i += 2
		case streamTokenEqual(token, "COUNT") && i+1 < len(a):
			i++
		case streamTokenEqual(token, "NOACK") && op == "XREADGROUP":
		case streamTokenEqual(token, "BLOCK") && !p.block && i+1 < len(a):
			i++
			ms, ok := decimalUint(a[i].Value)
			if !ok || ms > math.MaxInt32*1000 {
				return p, redis.NewErrorf("ERR invalid timeout")
			}
			p.block = true
			p.timeout = time.Duration(ms) * time.Millisecond
		case streamTokenEqual(token, "STREAMS"):
			if op == "XREADGROUP" && (!group || !p.block && !streamTokenEqual(a[1].Value, "GROUP")) {
				return p, redis.NewErrorf("ERR wrong number of arguments for '%s' command", op)
			}
			rest := a[i+1:]
			if len(rest) < 2 || len(rest)%2 != 0 {
				return p, redis.NewErrorf("ERR Stream keys and IDs must be paired for '%s' command", op)
			}
			p.keys = checkedKeys{args: rest[:len(rest)/2]}.policyKeys()
			return p, nil
		default:
			return p, redis.NewErrorf("ERR syntax error")
		}
	}
	return p, redis.NewErrorf("ERR missing STREAMS for '%s' command", op)
}

func (s *Session) stopping() bool {
	return s.broken.IsTrue() || s.reactorStopping != nil && s.reactorStopping.Load()
}

// 共享连接已发出的写不能被同一客户端后续的独享命令超越。
// 此时读循环只提交了当前命令之前的请求，writer 或 Reactor 独立推进 finished。
func (s *Session) waitForPrevious(deadline time.Time) bool {
	previous := s.Ops.Load() - 1
	for s.flow.finished.Load() < previous {
		if s.stopping() || time.Now().After(deadline) {
			return false
		}
		time.Sleep(time.Millisecond)
	}
	return !s.stopping()
}

func (d *Router) stablePrimary(id int) (string, uint64, bool) {
	if !d.mu.TryRLock() {
		return "", 0, false
	}
	defer d.mu.RUnlock()
	st := d.slots[id].state.Load()
	if d.closed || st == nil || st.locked || st.backendBC == nil || st.migrateBC != nil {
		return "", 0, false
	}
	return st.backendBC.Addr(), d.topoVersion.Load(), true
}

// 只在收发命令期间持有在途计数。fillSlot 在等待计数前先关闭该槽的独享连接。
func (l *dedicatedConn) pin(d *Router, r *Request, v uint64) *slotStripe {
	return l.pinAt(d, r, v, l.slot)
}

func (l *dedicatedConn) pinAt(d *Router, r *Request, v uint64, id int) *slotStripe {
	st, stripe, ok := d.slots[id].tryAcquireRoutingSnapshot(r)
	if !ok {
		return nil
	}
	if st.backendBC == nil || st.migrateBC != nil || st.backendBC.Addr() != l.address || !d.dedicatedCurrent(r, l.address, id, v, l.purpose) || l.ctx.Err() != nil {
		stripe.inflight.Add(-1)
		return nil
	}
	if r.latency != nil {
		r.latency.slot = id
	}
	return stripe
}

// 等待期间本会话不解码后续帧。只观察 TCP 断连信号，既不消费 pipeline 字节，也不触碰 TLS 明文。
func (s *Session) watchClient(l *dedicatedConn, done <-chan struct{}) {
	if s.Conn == nil {
		return
	}
	sock := s.Conn.Sock
	if tc, ok := sock.(*tls.Conn); ok {
		sock = tc.NetConn()
	}
	sc, ok := sock.(syscall.Conn)
	if !ok {
		return
	}
	raw, err := sc.SyscallConn()
	if err != nil {
		l.stop("revoked")
		return
	}
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-done:
			return
		case <-l.ctx.Done():
			return
		case <-tick.C:
			var gone bool
			if s.stopping() || raw.Control(func(fd uintptr) { gone = peerClosed(int(fd)) }) != nil || gone {
				l.stop("revoked")
				return
			}
		}
	}
}

func (s *Session) waitingCommand(r *Request, d *Router) error {
	plan := r.commandPlan()
	p, e := plan.waitingPlan, plan.err
	if e != nil {
		r.Resp = e
		return nil
	}
	if !p.block {
		return d.handleRequestStream(r)
	}
	if !d.config.BlockingCommandsEnabled {
		r.Resp = redis.NewErrorf("ERR unsupported blocking Stream command '%s'", r.OpStr)
		return nil
	}
	if !p.keys.sameTag() {
		r.Resp = redis.NewErrorf("CROSSSLOT keys in request don't share the same hash tag")
		return nil
	}
	if r.requiresReplica() {
		return errNoReplica
	}
	r.Resp = s.blockOnPrimary(d, r, p)
	return nil
}

func (s *Session) blockOnPrimary(d *Router, r *Request, p waitingPlan) *redis.Resp {
	deadline := time.Now().Add(dedicatedIOTimeout)
	if !s.waitForPrevious(deadline) {
		return redis.NewErrorf("TRYAGAIN earlier commands still pending")
	}
	id := int(Hash(p.keys.at(0)) % MaxSlotNum)
	addr, v, ok := d.localPrimary(id)
	if !ok {
		return topologyRetry()
	}
	var l *dedicatedConn
	var e *redis.Resp
	if r.writes != nil && !r.IsReadOnly() {
		l, e = r.writes.connection(r, addr, id, v, deadline)
	} else {
		l, e = d.openDedicated(r, addr, id, v, dedicatedBlocking, deadline)
	}
	if e != nil {
		return e
	}
	if l.purpose != dedicatedWriter {
		defer l.close()
	}
	stripe := l.pinAt(d, r, v, id)
	if stripe == nil {
		return topologyRetry()
	}
	defer stripe.inflight.Add(-1)
	var until time.Time
	if p.timeout > 0 {
		until = time.Now().Add(p.timeout + dedicatedIOTimeout)
	}
	// 写命令本身仍受建连时的写截止时间约束。只有等回复可以使用无限超时。
	if s.stopping() || l.wire.conn.SetWriteDeadline(deadline) != nil || l.wire.conn.SetReadDeadline(until) != nil {
		return topologyRetry()
	}
	if l.purpose == dedicatedWriter {
		if !l.rememberWrite(d, id, nil) {
			return barrierLost()
		}
		r.writes.dirty[addr] = true
	}
	finish := s.startWaiting(l)
	defer finish()
	s.blocked.Store(true)
	defer s.blocked.Store(false)
	budget := dedicatedReplyBudget
	reply, err := l.call(r.Multi, &budget)
	if !r.IsReadOnly() && d.hotKeyCacheEnabled() {
		changed := make([][]byte, p.keys.n)
		for i := range changed {
			changed[i] = p.keys.at(i)
		}
		d.hotKeyCacheInvalidationPlanForKeys(r, changed).apply(reply)
	}
	if err != nil {
		return redis.NewErrorf("ERR blocking command interrupted, outcome unknown")
	}
	return reply
}
