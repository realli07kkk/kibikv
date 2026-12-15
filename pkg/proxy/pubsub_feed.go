package proxy

import (
	"sync"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

const (
	maxPushCount = 256
	maxPushBytes = 4 << 20
)

type pushFrame struct {
	data        []byte
	unsolicited bool
	resume      bool
}

// 仅显式开启订阅或客户端跟踪时使用。不同主库的读协程与原有 reader 共同串行化入队，
// 仍由原来的唯一 writer（或 Reactor 事件循环）持有前端套接字。
type pushFeed struct {
	mu             sync.Mutex
	tasks          *RequestChan
	post           func([]byte)
	closed, paused bool
	count, bytes   int
	pending        [][]byte
}

func (s *Session) enqueueTask(tasks *RequestChan, r *Request) bool {
	if f := s.feed; f != nil {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.closed {
			return false
		}
	}
	return tasks.PushBackTracked(r)
}

func (f *pushFeed) close() {
	f.mu.Lock()
	f.closed = true
	f.pending = nil
	f.mu.Unlock()
}
func (f *pushFeed) done() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closed
}

// 订阅确认或跟踪读取回复进入发送队列前，暂存期间收到的推送。
func (f *pushFeed) pause() {
	f.mu.Lock()
	f.paused = true
	f.mu.Unlock()
}
func (f *pushFeed) resume() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.paused = false
	for _, data := range f.pending {
		f.sendLocked(data)
	}
	f.pending = nil
}

func (f *pushFeed) sendLocked(data []byte) {
	if f.post != nil {
		f.post(data)
		return
	}
	r := newRequest()
	r.push = &pushFrame{data: data, unsolicited: true}
	if !f.tasks.PushBackTracked(r) {
		releaseRequest(r)
	}
}
func (f *pushFeed) enqueue(data []byte) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed || f.count >= maxPushCount || len(data) > maxPushBytes-f.bytes {
		return false
	}
	f.count++
	f.bytes += len(data)
	if f.paused {
		f.pending = append(f.pending, data)
	} else {
		f.sendLocked(data)
	}
	return true
}
func (f *pushFeed) sent(n int) {
	f.mu.Lock()
	f.count--
	f.bytes -= n
	f.mu.Unlock()
}
func (rt *reactor) reactorFeed(c *reactorClient) *pushFeed {
	f := &pushFeed{}
	f.post = func(data []byte) {
		rt.postCall(func() {
			f.sent(len(data))
			if c.closed || c.closePending || rt.stopping.Load() {
				return
			}
			if c.level()+len(data) > maxPushBytes {
				rt.closeClient(c, errReactorSlowClient)
				return
			}
			if !c.session.pipeline.chargeReply(int64(len(data))) {
				rt.closeClient(c, errPipelineBytes)
				return
			}
			c.appendOutput(data)
			rt.markClientDirty(c)
			rt.updateInterest(c)
		})
	}
	return f
}

func (s *Session) encodePush(v *redis.Resp) ([]byte, error) {
	if s.resp3.Load() {
		v = &redis.Resp{Type: redis.TypePush, Array: typedNulls(v).Array}
	}
	return redis.EncodeToBytes(v)
}

func (f *pushFeed) discardPending() {
	f.mu.Lock()
	for _, v := range f.pending {
		f.count--
		f.bytes -= len(v)
	}
	f.pending = nil
	f.paused = false
	f.mu.Unlock()
}
