package proxy

import (
	"sync"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

// 每次拨号只对应一个写端。仅当原 writer 休眠时才发布，且同一时刻
// 只有一个生产者可以使用编码器。读协程始终由原连接持有。
type backendOutput struct {
	mu      sync.Mutex
	conn    *redis.Conn
	replies *backendReplies
	write   func([]byte) (int, error)
	pending [maxBufferedCommands]*Request
	n       int
	err     error
}

func (r *Request) encodeBackend(enc *redis.Encoder) error {
	if b := r.RawReq.Load(); b != nil {
		return enc.EncodeRaw(b.Bytes())
	}
	if r.splitCount != 0 {
		return r.encodeSplit(enc, false)
	}
	return enc.EncodeMultiBulk(r.Multi, false)
}

func (bc *BackendConn) written(replies *backendReplies, batch []*Request) {
	bc.flushes.Add(1)
	for _, r := range batch {
		r.releaseRawReq()
	}
	replies.send(batch)
}

// 只有确定整组编码和交接都不必等待时才借用。拿到写权后复核代次、队首
// 和可用位置，后来的入队者只能由收回写权的 writer 按序发送。
func (bc *BackendConn) tryIdleWrite(batch []*Request) bool {
	w := bc.idle.Load()
	if w == nil || len(batch) == 0 || len(batch) > len(w.pending) || !w.mu.TryLock() {
		return false
	}
	defer w.mu.Unlock()
	bc.entrants.Add(1)
	defer bc.entrants.Add(-1)
	if bc.idle.Load() != w || bc.isClosed() || bc.ctx.Err() != nil || w.n != 0 || bc.queue.length() != 0 {
		return false
	}
	frames, size := 0, int64(0)
	for _, r := range batch {
		if r.legacyTasks == nil || r.resp3 || r.writes != nil || r.tracking != nil || r.ACLIdentity != nil ||
			r.readRule != nil || r.latency != nil || r.IsBroken() {
			return false
		}
		n := replyFrames(r)
		frames += n
		if n > 1 {
			size += r.splitWireSize(n)
		} else {
			size += r.inputSize()
		}
	}
	if frames > w.replies.room() || size > maxDedicatedBytes || size > int64(w.conn.WriteRoom()) {
		return false
	}
	// 从这里起即使没有发出字节也不能退回普通队列。部分写由原 writer
	// 接手同一缓冲的未写后缀，出错时整组按失去确认处理，禁止重放。
	for _, r := range batch {
		bc.prepareEnqueue(r)
		r.acceptCost(bc.queue)
	}
	for _, r := range batch {
		if w.err = r.encodeBackend(w.conn.Encoder); w.err != nil {
			break
		}
	}
	if w.err == nil {
		var complete bool
		complete, w.err = w.conn.TryFlush(w.write)
		if complete {
			bc.written(w.replies, batch)
			return true
		}
	}
	w.n = copy(w.pending[:], batch)
	select {
	case bc.notify <- struct{}{}:
	default:
	}
	return true
}

func (bc *BackendConn) parkWriter(w *backendOutput, readerDone <-chan struct{}) (stop bool, err error) {
	if w.write != nil {
		bc.idle.Store(w)
	}
	select {
	case <-bc.ctx.Done():
		stop = true
	case <-readerDone:
		stop, err = true, ErrBackendConnReset
	case <-bc.notify:
	}
	if w.write == nil {
		return stop, err
	}
	// 先撤销再等待最后一次借用归还，连接关闭和重连都不能越过这一步。
	bc.idle.Store(nil)
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.n == 0 {
		return stop, err
	}
	batch := w.pending[:w.n]
	if !stop && w.err == nil {
		w.err = w.conn.Flush()
	}
	if stop || w.err != nil {
		for _, r := range batch {
			bc.setResponse(r, nil, ErrBackendConnReset)
		}
		if w.err != nil {
			return true, bc.ioError(w.err)
		}
		return true, err
	}
	bc.written(w.replies, batch)
	clear(batch)
	w.n = 0
	return false, nil
}
