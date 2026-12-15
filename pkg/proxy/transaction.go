package proxy

import (
	"bytes"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

// 事务只由当前会话的 reader 维护。MULTI 本身没有路由键，未 WATCH 时在
// 第一个带键命令到达后才绑定主库。绑定后直到结束都不会重连或重放。
type transaction struct {
	multi, started, failed bool
	version                uint64
	slot                   int
	policy                 *commandPolicy
	user                   *SessionACLIdentity
	db                     int32
	lease                  *dedicatedConn
	tag                    []byte
	tagged                 bool
	pending                [][]*redis.Resp
	changed                [][]byte
	bytes                  int64
	commands, keys, queued int
}

func txAborted() *redis.Resp {
	return redis.NewErrorf("EXECABORT Transaction discarded because of previous errors.")
}
func txCrossSlot() *redis.Resp {
	return redis.NewErrorf("CROSSSLOT transaction keys must share the same hash tag")
}
func (s *Session) failedMulti() {
	s.tx = &transaction{multi: true, failed: true}
	s.multiCount.Store(1)
}

func (t *transaction) fail() {
	t.failed = true
	if t.lease != nil {
		t.lease.close()
	}
	t.pending = nil
	t.changed = nil
	t.lease = nil
	t.tag = nil
	t.user = nil
	t.policy = nil
}
func (s *Session) endTransaction() {
	if s.tx != nil {
		s.tx.fail()
	}
	s.tx = nil
	s.multiCount.Store(0)
}

// 包括到达路由器之前被命令策略、限流、协议或认证拦截的请求。
// 不能在本地拒绝若干写之后仍然让后端执行其余写。
func (s *Session) rejectTransaction(op string) {
	t := s.tx
	if t == nil {
		return
	}
	if t.multi && (op == "EXEC" || op == "DISCARD") || !t.multi && op == "UNWATCH" {
		s.endTransaction()
		return
	}
	if op == "MULTI" {
		t.multi = true
		s.multiCount.Store(1)
	}
	t.fail()
}

func (t *transaction) current(d *Router, r *Request) bool {
	return t.db == r.Database && t.user == r.ACLIdentity && d.commands.Load() == t.policy && d.identityCurrent(r) && (t.lease == nil || t.lease.ctx.Err() == nil && d.samePrimary(t.slot, t.lease.address, t.version))
}

func (s *Session) transactionCommand(d *Router, r *Request) *redis.Resp {
	a, op, t := r.Multi, r.OpStr, s.tx
	if (op == "MULTI" || op == "DISCARD" || op == "UNWATCH") && len(a) != 1 {
		if t != nil {
			t.fail()
		}
		return redis.NewErrorf("ERR wrong number of arguments for '%s' command", op)
	}
	if op == "DISCARD" || op == "EXEC" {
		if t == nil || !t.multi {
			return redis.NewErrorf("ERR %s without MULTI", op)
		}
		defer s.endTransaction()
		if op == "DISCARD" {
			if t.failed || !t.current(d, r) || t.lease == nil {
				return authorizeLocalResponse(d, r)
			}
			return t.run(d, r, requestKeys{})
		}
		if t.failed {
			d.failures.execPriorError.Add(1)
			return txAborted()
		}
		if !t.current(d, r) {
			d.failures.execInvalidated.Add(1)
			return txAborted()
		}
		if t.bytes+r.inputSize() > maxTransactionBytes {
			return redis.NewErrorf("EXECABORT transaction limit exceeded")
		}
		k, e := transactionKeys(d.config, r)
		if e != nil {
			return e
		}
		if t.keys+k.n > maxTransactionKeys {
			return redis.NewErrorf("EXECABORT transaction key limit exceeded")
		}
		return t.run(d, r, k)
	}
	if op == "UNWATCH" && (t == nil || !t.multi) {
		defer s.endTransaction()
		if t == nil || t.failed || !t.current(d, r) || t.lease == nil {
			return authorizeLocalResponse(d, r)
		}
		return t.run(d, r, requestKeys{})
	}
	if t != nil && (t.failed || !t.current(d, r)) {
		s.rejectTransaction(op)
		return txAborted()
	}
	if t == nil {
		if !s.waitForPrevious(time.Now().Add(dedicatedIOTimeout)) {
			if op == "MULTI" {
				s.failedMulti()
			} else if op == "WATCH" {
				s.tx = &transaction{failed: true}
			}
			return redis.NewErrorf("TRYAGAIN earlier commands still pending")
		}
		t = &transaction{policy: d.commands.Load(), db: r.Database, user: r.ACLIdentity}
		s.tx = t
	}
	if op == "MULTI" {
		if t.multi {
			t.fail()
			return redis.NewErrorf("ERR MULTI calls can not be nested")
		}
		t.multi = true
		s.multiCount.Store(1)
		var resp *redis.Resp
		if t.lease == nil {
			resp = authorizeLocalResponse(d, r)
		} else {
			resp = t.run(d, r, requestKeys{})
		}
		if resp.IsError() {
			t.fail()
		}
		return resp
	}
	if op == "WATCH" && t.multi {
		t.fail()
		return redis.NewErrorf("ERR WATCH inside MULTI is not allowed")
	}
	if r.requiresReplica() {
		t.fail()
		return redis.NewErrorf("TRYAGAIN %s", errNoReplica)
	}
	k, e := transactionKeys(d.config, r)
	if e != nil {
		t.fail()
		return e
	}
	if t.multi || op == "WATCH" {
		t.bytes += r.inputSize()
		t.keys += k.n
		t.commands++
		if t.bytes > maxTransactionBytes || t.keys > maxTransactionKeys || t.commands > maxTransactionCommands {
			t.fail()
			return redis.NewErrorf("ERR transaction limit exceeded")
		}
	}
	if k.n == 0 && t.lease == nil && t.multi {
		if t.bytes > 64<<10 {
			t.fail()
			return redis.NewErrorf("ERR transaction prefix too large")
		}
		// PING、ECHO、UNWATCH 在第一个键之前无法选择主库。先按原命令预检，
		// 仅保存这几类有界无键参数，绑定时按顺序原样交给同一后端。
		if reply := authorizeLocalResponse(d, r); reply.IsError() {
			t.fail()
			return reply
		}
		cmd := make([]*redis.Resp, len(a))
		for i, arg := range a {
			cmd[i] = redis.NewBulkBytes(bytes.Clone(arg.Value))
		}
		t.pending = append(t.pending, cmd)
		t.queued++
		s.multiCount.Store(int32(t.queued + 1))
		return redis.NewString([]byte("QUEUED"))
	}
	reply := t.run(d, r, k)
	if t.multi && !reply.IsError() {
		t.queued++
		s.multiCount.Store(int32(t.queued + 1))
	}
	if op == "WATCH" && reply.IsError() {
		t.fail()
	}
	return reply
}

func authorizeLocalResponse(d *Router, r *Request) *redis.Resp {
	if err := d.aclDryRunLocal(r); err != nil {
		return redis.NewErrorf("ERR command authorization unavailable")
	}
	if r.Resp != nil {
		return r.Resp
	}
	return RespOK
}

func (t *transaction) bind(d *Router, r *Request, k requestKeys, deadline time.Time) *redis.Resp {
	if !k.sameTag() {
		return txCrossSlot()
	}
	id := -1
	if k.n != 0 {
		first := k.at(0)
		tag, tagged := hashTagOrKeyWithTag(first)
		if t.lease != nil {
			if tagged != t.tagged || !bytes.Equal(tag, t.tag) {
				return txCrossSlot()
			}
			return nil
		}
		t.tag, t.tagged = bytes.Clone(tag), tagged
		id = int(Hash(first) % MaxSlotNum)
	} else if t.lease != nil {
		return nil
	}
	if id < 0 {
		// 没有任何键的空事务或仅含无键命令的事务也由原生 EXEC 生成结果。
		for i := range d.slots {
			if _, _, ok := d.localPrimary(i); ok {
				id = i
				break
			}
		}
		if id < 0 {
			return topologyRetry()
		}
	}
	addr, v, ok := d.localPrimary(id)
	if !ok {
		return topologyRetry()
	}
	t.slot, t.version = id, v
	var l *dedicatedConn
	var e *redis.Resp
	if r.writes != nil {
		l, e = r.writes.connection(r, addr, id, v, deadline)
	} else {
		l, e = d.openDedicated(r, addr, id, v, dedicatedTransaction, deadline)
	}
	if e != nil {
		return e
	}
	if l.writes != nil && !l.bindTransaction(d, id, v) {
		return topologyRetry()
	}
	t.lease = l
	return nil
}

func transactionStatus(v *redis.Resp, name string) bool {
	return v != nil && v.IsString() && string(v.Value) == name
}

func (t *transaction) run(d *Router, r *Request, k requestKeys) *redis.Resp {
	deadline := time.Now().Add(dedicatedIOTimeout)
	if e := t.bind(d, r, k, deadline); e != nil {
		t.fail()
		return e
	}
	l := t.lease
	stripe := l.pinAt(d, r, t.version, t.slot)
	if stripe == nil {
		t.fail()
		return topologyRetry()
	}
	defer stripe.inflight.Add(-1)
	if !t.current(d, r) || l.wire.conn.SetDeadline(deadline) != nil {
		t.fail()
		return topologyRetry()
	}
	l.setWaiting(true)
	defer l.setWaiting(false)
	budget := dedicatedReplyBudget
	if t.multi && !t.started {
		v, e := l.call(queryArgs("MULTI"), &budget)
		if e != nil || !transactionStatus(v, "OK") {
			t.fail()
			if v != nil && v.IsError() {
				return v
			}
			return redis.NewErrorf("ERR transaction initialization failed")
		}
		t.started = true
		if r.OpStr == "MULTI" {
			return v
		}
		for _, a := range t.pending {
			q, e := l.call(a, &budget)
			if e != nil || !transactionStatus(q, "QUEUED") {
				t.fail()
				return txAborted()
			}
		}
		t.pending = nil
	}
	if l.purpose == dedicatedWriter && (r.OpStr == "EXEC" && len(t.changed) > 0 || !t.multi && !r.IsReadOnly() && !transactionControl(r.OpStr)) {
		if !l.rememberWrite(d, t.slot, nil) {
			t.fail()
			return barrierLost()
		}
		r.writes.dirty[l.address] = true
	}
	v, e := l.call(r.Multi, &budget)
	if l.purpose == dedicatedWriter && e == nil && !v.IsError() && (r.OpStr == "EXEC" || r.OpStr == "DISCARD" || r.OpStr == "UNWATCH" && !t.multi) {
		// 已正常离开事务，保留同一连接及其复制偏移。其他结束路径仍会销毁事务连接。
		l.unbindTransaction()
		t.lease = nil
	}
	if r.OpStr == "EXEC" {
		// EXEC 可在部分子命令报错时完成其余写。结果未知时也必须清本地缓存。
		uncertain := e != nil || !v.IsError() && v.Type != redis.TypeNull && (!v.IsArray() || v.Array != nil && len(v.Array) != t.queued)
		if uncertain {
			t.invalidate(d, r, nil)
		} else if v.IsArray() && v.Array != nil {
			t.invalidate(d, r, v)
		}
		if uncertain {
			d.failures.execUnknown.Add(1)
			l.stop("failed")
			t.fail()
			return redis.NewErrorf("ERR EXEC interrupted, outcome unknown")
		}
		return v
	}
	if !t.multi && !r.IsReadOnly() {
		t.record(k)
		t.invalidate(d, r, v)
		t.changed = nil
	}
	if e != nil {
		t.fail()
		return redis.NewErrorf("ERR transaction connection interrupted, outcome unknown")
	}
	if (r.OpStr == "WATCH" || r.OpStr == "DISCARD" || r.OpStr == "UNWATCH" && !t.multi) && !v.IsError() && !transactionStatus(v, "OK") {
		t.fail()
		return redis.NewErrorf("ERR invalid transaction control reply")
	}
	if t.multi && r.OpStr != "DISCARD" {
		if !transactionStatus(v, "QUEUED") {
			t.fail()
			if v.IsError() {
				return v
			}
			return redis.NewErrorf("ERR transaction queue unavailable")
		}
		if !r.IsReadOnly() {
			t.record(k)
		}
	}
	return v
}

func (t *transaction) record(keys requestKeys) {
	for i := range keys.n {
		t.changed = append(t.changed, bytes.Clone(keys.at(i)))
	}
}
func (t *transaction) invalidate(d *Router, r *Request, v *redis.Resp) {
	if len(t.changed) != 0 && d.hotKeyCacheEnabled() {
		d.hotKeyCacheInvalidationPlanForKeys(r, t.changed).apply(v)
	}
}
