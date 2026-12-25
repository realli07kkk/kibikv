package proxy

import "math/bits"

// 局部操作只核对涉及的 slot 路由版本。替换对应的路由状态时递增，即使主库 A→B→A 也不能沿用旧事务。
func (d *Router) localPrimary(id int) (string, uint64, bool) {
	if id < 0 || id >= len(d.slots) {
		return "", 0, false
	}
	st := d.slots[id].state.Load()
	if st == nil || st.locked || st.backendBC == nil || st.migrateBC != nil {
		return "", 0, false
	}
	return st.backendBC.Addr(), st.generation, true
}

func (d *Router) samePrimary(id int, addr string, version uint64) bool {
	a, v, ok := d.localPrimary(id)
	return ok && a == addr && v == version
}

func (d *Router) dedicatedCurrent(r *Request, addr string, slot int, v uint64, purpose string) bool {
	switch purpose {
	case dedicatedWriter, dedicatedTransaction, dedicatedBlocking:
		return d.samePrimary(slot, addr, v) && d.identityCurrent(r)
	default:
		return d.queryCurrent(r, v)
	}
}

// 仅 WAIT/WAITAOF 使用这张位图。会话 reader 是唯一写者，变更与撤销都在池锁内完成。
// 事务临时借用同一条连接，未写入的 WATCH 或 DISCARD 不扩大持久依赖。
type writeSlots struct {
	dirty       [MaxSlotNum / 64]uint64
	transaction int
}

func (w *writeSlots) contains(id int) bool { return w.dirty[id>>6]&(1<<uint(id&63)) != 0 }
func (w *writeSlots) add(id int)           { w.dirty[id>>6] |= 1 << uint(id&63) }
func (w *writeSlots) each(yield func(int) bool) {
	for i, word := range w.dirty {
		for word != 0 {
			if !yield(64*i + bits.TrailingZeros64(word)) {
				return
			}
			word &= word - 1
		}
	}
}

func (l *dedicatedConn) dependsOn(id int) bool {
	return l.writes != nil && (l.writes.transaction == id || l.writes.contains(id))
}

func (l *dedicatedConn) bindTransaction(d *Router, id int, v uint64) bool {
	l.pool.mu.Lock()
	defer l.pool.mu.Unlock()
	if _, ok := l.pool.entries[l]; !ok || !d.samePrimary(id, l.address, v) {
		return false
	}
	l.writes.transaction = id
	return true
}

func (l *dedicatedConn) unbindTransaction() {
	l.pool.mu.Lock()
	l.writes.transaction = -1
	l.pool.mu.Unlock()
}

// 调用者已经持有该写全部路由的在途计数。登记前若有 slot 锁，终止尚未发送的写。
// 合并命令按原始路由条带登记，无须二次解析或重算键哈希。
func (l *dedicatedConn) rememberWrite(d *Router, id int, extra []*slotStripe) bool {
	l.pool.mu.Lock()
	defer l.pool.mu.Unlock()
	if _, ok := l.pool.entries[l]; !ok {
		return false
	}
	valid := func(id int) bool {
		addr, _, ok := d.localPrimary(id)
		return ok && addr == l.address
	}
	if !valid(id) {
		return false
	}
	for _, stripe := range extra {
		if !valid(int(stripe.slotID)) {
			return false
		}
	}
	l.writes.add(id)
	for _, stripe := range extra {
		l.writes.add(int(stripe.slotID))
	}
	return true
}

func (w *sessionWrites) current(r *Request) bool {
	if !w.router.identityCurrent(r) {
		return false
	}
	for addr := range w.dirty {
		l := w.links[addr]
		if l == nil || l.ctx.Err() != nil || l.db != r.Database || l.wire.resp3 != r.resp3 {
			return false
		}
	}
	return true
}
