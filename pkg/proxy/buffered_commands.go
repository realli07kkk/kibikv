package proxy

import "github.com/realli07kkk/kibikv/pkg/proxy/redis"

const maxBufferedCommands = 32

// 只由 Legacy reader 使用。已提交的单键命令和末尾一次多键读可以共用队列交接，
// 但每条的鉴权、准入、观测、计费和应答仍独立。组装期间不持有 slot。
type bufferedCommands struct {
	tasks   *RequestChan
	pending []*Request
	bytes   int64
}

func (s *Session) hasBufferedCommands() bool {
	return s.bufferedCommands != nil && len(s.bufferedCommands.pending) != 0
}

// 仅选择普通单键写。动态键布局、阻塞命令、返回旧值或大量成员的命令走原路径。
func bufferedWriteOp(op string, nargs int) bool {
	switch op {
	case "SET":
		return nargs == 3
	case "DEL", "UNLINK":
		return nargs == 2
	case "APPEND", "DECR", "DECRBY", "EXPIRE", "EXPIREAT", "HDEL", "HINCRBY", "HINCRBYFLOAT",
		"HMSET", "HSET", "HSETNX", "INCR", "INCRBY", "INCRBYFLOAT", "LPUSH", "LPUSHX", "LREM",
		"LSET", "LTRIM", "PERSIST", "PEXPIRE", "PEXPIREAT", "PSETEX", "RPUSH", "RPUSHX", "SADD",
		"SETBIT", "SETEX", "SETNX", "SETRANGE", "SREM", "ZADD", "ZINCRBY", "ZREM":
		return nargs >= 2 && classicSingleKey[op] == FlagWrite
	}
	return false
}

func (s *Session) canBufferCommand(r *Request, d *Router) bool {
	if s.bufferedCommands == nil || !s.hasBufferedCommands() && s.Conn.BufferedInput() == 0 ||
		r.ACLIdentity != nil || r.latency != nil || d.hotKeyCacheEnabled() || d.mirror.Enabled() ||
		s.subscriptions != nil || s.tx != nil || r.cacheNext != "" || r.readRule != nil ||
		!s.hasBufferedCommands() && r.inputSize() >= maxDedicatedBytes {
		return false
	}
	if s.tracking == nil && !d.config.writeBarriers() {
		if r.resp3 {
			return false
		}
		if r.rawRequest {
			_, single := classicSingleKey[r.OpStr]
			return single && len(r.RawKey) != 0
		}
		if s.hasBufferedCommands() && splitRead(r.OpStr, len(r.Multi)) && !d.multikeyAggregateEnabled() {
			b := s.bufferedCommands
			return len(b.pending)+len(r.Multi)-1 <= cap(b.pending)
		}
		return (r.OpStr == "DEL" || r.OpStr == "UNLINK") && len(r.Multi) == 2 && len(r.Multi[1].Value) != 0
	}
	if r.rawRequest || r.IsReadOnly() || !bufferedWriteOp(r.OpStr, len(r.Multi)) || len(r.Multi[1].Value) == 0 {
		return false
	}
	if s.tracking != nil {
		if !s.tracking.noLoop || s.tracking.mode != "" || s.tracking.bcast || d.config.writeBarriers() ||
			d.topoVersion.Load() != s.tracking.version {
			return false
		}
	}
	return true
}

func splitRead(op string, nargs int) bool {
	return nargs > 2 && (op == "MGET" || op == "EXISTS")
}

func (s *Session) stageCommand(r *Request) {
	b := s.bufferedCommands
	if n := len(b.pending); n != 0 {
		// 期间的失效通知由最后一条响应解除暂停。
		b.pending[n-1].resumeFeed = false
	}
	b.pending = append(b.pending, r)
	b.bytes += r.inputSize()
}

func (s *Session) anotherBufferedCommand(scanner *redis.FrameScanner) bool {
	b := s.bufferedCommands
	last := b.pending[len(b.pending)-1]
	if splitRead(last.OpStr, len(last.Multi)) || len(b.pending) >= cap(b.pending) || b.tasks.Buffered()+len(b.pending) >= s.pipelineLimit() ||
		s.pipeline.high > 0 && s.pipeline.pending() >= s.pipeline.high {
		return false
	}
	f, n := scanner.PeekBufferedCommand()
	if n == 0 || b.bytes+int64(n) > maxDedicatedBytes || len(f.HashKey) == 0 {
		return false
	}
	op, _, known := lookupKnownOpInfo(f.Op, opTable)
	if !known {
		return false
	}
	if b.pending[0].writes == nil && b.pending[0].tracking == nil {
		if _, ok := classicSingleKey[op]; ok || splitRead(op, f.NArgs) {
			return true
		}
	}
	return bufferedWriteOp(op, f.NArgs)
}

func (b *bufferedCommands) forward(d *Router) bool {
	if len(b.pending) < 2 {
		return false
	}
	if first := b.pending[0]; first.writes == nil && first.tracking == nil {
		return d.sendShared(b.pending)
	}
	// 切换主库时按输入顺序先刷出已编码的命令。只有已建立的专属写连接
	// 才可共用等待，后续 GET 或 WAIT 必须等整批收齐。
	if !d.sendDedicated(b.pending, true) {
		return false
	}
	for _, r := range b.pending {
		r.mirrorRouted = true
	}
	return true
}

// 已经整组转发的请求都由后端计费。只登记最后一次写，避免 reader 发布
// 第一条之后再访问已回池的请求。推送和普通应答仍共用同一生产者锁。
func (s *Session) enqueueForwarded(b *bufferedCommands) bool {
	for i := len(b.pending) - 1; i >= 0; i-- {
		if r := b.pending[i]; !r.IsReadOnly() {
			s.pendingCacheWrite.Store(r)
			break
		}
	}
	if f := s.feed; f != nil {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.closed {
			return false
		}
	}
	return b.tasks.pushGroup(b.pending)
}

func (s *Session) flushBufferedCommands(d *Router) bool {
	b := s.bufferedCommands
	ok := true
	if d.metrics != nil {
		for _, r := range b.pending {
			d.beginCost(r)
		}
	}
	if b.forward(d) {
		// 先封口再交给客户端。整批试探失败时尚未发送，原命令复用本次计量。
		if d.metrics != nil {
			for _, r := range b.pending {
				r.cost.release()
			}
		}
		ok = s.enqueueForwarded(b)
		if !ok {
			for _, r := range b.pending {
				s.abandonRequest(r)
			}
		}
	} else {
		for _, r := range b.pending {
			if err := s.handleRequestRoute(r, d); err != nil {
				r.Resp = requestErrorResponse(err)
				r.releaseRawReq()
				r.rawRequest = false
			}
			// 如果此时启用了缓存规则，末尾的 MGET 不能命中尚未失效的旧值。
			if r.mirrorRouted && !r.IsReadOnly() {
				s.pendingCacheWrite.Store(r)
			}
			if !ok || !s.enqueueResponse(b.tasks, r) {
				ok = false
				s.abandonRequest(r)
			}
		}
	}
	clear(b.pending)
	b.pending, b.bytes = b.pending[:0], 0
	return ok
}
