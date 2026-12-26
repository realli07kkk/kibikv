package proxy

type sharedBatch struct {
	requests [maxBufferedCommands]*Request
	targets  [maxBufferedCommands]*BackendConn
	n        int
}

func (b *sharedBatch) add(r *Request, bc *BackendConn) {
	b.requests[b.n], b.targets[b.n] = r, bc
	b.n++
}

// 只有前面的单键命令会需要撤回，末尾的多键读必须在试探全部成功后才加入。
func (b *sharedBatch) release() {
	for _, r := range b.requests[:b.n] {
		r.SlotStripe.inflight.Add(-1)
		r.SlotStripe = nil
	}
}

// 所有命令均已完成会话准入。先用非阻塞 slot 快照确定这批命令的各自连接。
// 遇到迁移、slot 锁或连接缺失时，先归还全部计数再让调用方逐条走正常路径。
func (d *Router) sendShared(pending []*Request) bool {
	var batch sharedBatch
	for i, r := range pending {
		if splitRead(r.OpStr, len(r.Multi)) {
			n := len(r.Multi) - 1
			if i+1 != len(pending) || batch.n+n > maxBufferedCommands || !d.tryPackedSplit(r, n, 1, &batch) {
				batch.release()
				return false
			}
			break
		}
		key := r.RawKey
		if !r.rawRequest {
			key = r.Multi[1].Value
		}
		bc, pin, _, ok := d.aggregateTarget(r, r.Seed16(), key)
		if !ok {
			batch.release()
			return false
		}
		r.SlotStripe = pin
		batch.add(r, bc)
	}
	// 主库按会话选定，副本仍按原请求的种子选取。仅合并同一连接的交接，
	// 连接内保留原始次序，前端回复仍由 pending 的顺序决定。
	var same [maxBufferedCommands]*Request
	for i, bc := range batch.targets[:batch.n] {
		if bc == nil {
			continue
		}
		group := same[:0]
		for j := i; j < batch.n; j++ {
			if batch.targets[j] == bc {
				batch.targets[j] = nil
				r := batch.requests[j]
				r.mirrorRouted = true
				if r.rawRequest {
					r.rawReplyPending.Store(true)
				}
				group = append(group, r)
			}
		}
		if len(group) > 1 && bc.tryIdleWrite(group) {
			continue
		}
		if len(group) == 1 || !bc.tryPushGroup(group) {
			for _, r := range group {
				bc.PushBack(r)
			}
		}
	}
	return true
}

// 一次预留连续队列项，容量、在途计数和原始帧所有权仍逐条登记。
// 单消费者先发布可复用的节点再推进 dequeuePos，故其后的连续空位均可写。
// 预留失败不修改请求。仅适用于普通共享连接，调用方仍可逐条入队。
func (bc *BackendConn) tryPushGroup(group []*Request) bool {
	bc.entrants.Add(1)
	defer bc.entrants.Add(-1)
	if bc.isClosed() {
		return false
	}
	q := bc.queue
	pos := q.enqueuePos.Load()
	n := uint64(len(group))
	if n == 0 || n > uint64(len(q.nodes)) || pos-q.dequeuePos.Load() > uint64(len(q.nodes))-n ||
		!q.enqueuePos.CompareAndSwap(pos, pos+n) {
		return false
	}
	// 最后发布首项，避免后台写循环在同一组的后续项准备好前提前刷出。
	for i := len(group) - 1; i >= 0; i-- {
		r := group[i]
		bc.prepareEnqueue(r)
		r.acceptCost(q)
		offset := pos + uint64(i)
		node := &q.nodes[offset&q.mask]
		node.request = r
		node.sequence.Store(offset + 1)
	}
	bc.wakeWriter(pos)
	return true
}
