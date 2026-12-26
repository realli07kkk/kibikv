package proxy

import (
	"errors"
	"math"
	"sync"
	"sync/atomic"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

var errPipelineBytes = errors.New("pipeline byte budget exceeded")

// 统计排队占用，不包含 Go 对象头、解码暂存、套接字缓冲及内核缓存。
// 每个 Proxy 的两种引擎和所有 DB、用户共享一份额度。
type pipelineBudget struct {
	live         atomic.Int64
	peak         atomic.Int64
	pauses       atomic.Uint64
	rejected     atomic.Uint64
	disconnected atomic.Uint64
}

type PipelineStats struct {
	Limit        int64  `json:"limit_bytes"`
	HighWater    int64  `json:"session_high_water"`
	Live         int64  `json:"pending_bytes"`
	Peak         int64  `json:"peak_bytes"`
	Pauses       uint64 `json:"read_pauses"`
	Rejected     uint64 `json:"rejected"`
	Disconnected uint64 `json:"slow_clients"`
}

func (p *pipelineBudget) snapshot(c *Config) PipelineStats {
	return PipelineStats{Limit: int64(c.ProxyPipelineBytes), HighWater: int64(c.SessionPipelineBytes), Live: p.live.Load(), Peak: p.peak.Load(), Pauses: p.pauses.Load(), Rejected: p.rejected.Load(), Disconnected: p.disconnected.Load()}
}

type pipelineFlow struct {
	shared      *pipelineBudget
	high, limit int64
	receiving   atomic.Int64 // reader 或 Reactor 单写，会话查询并发采样。
	backend     atomic.Int64 // input 的子集，包含排队或尚未配对回复的共享后端请求。
	input       atomic.Int64
	output      atomic.Int64
	paused      atomic.Bool
	evicted     atomic.Bool
}

func (s *Session) initPipeline(d *Router) {
	if d == nil || s.config == nil {
		return
	}
	f := &s.pipeline
	f.high = int64(s.config.SessionPipelineBytes)
	f.limit = int64(d.config.ProxyPipelineBytes)
	if f.high != 0 || f.limit != 0 {
		f.shared = &d.pipeline
	}
}

func (f *pipelineFlow) take(n int64) bool {
	p := f.shared
	live := p.live.Add(n)
	if f.limit > 0 && live > f.limit {
		p.live.Add(-n)
		p.rejected.Add(1)
		return false
	}
	for peak := p.peak.Load(); live > peak; peak = p.peak.Load() {
		if p.peak.CompareAndSwap(peak, live) {
			break
		}
	}
	return true
}

// 读到多少收取多少。半包、空行、解码失败和断连均有对应的归还路径。
// 完整帧的额度直接转交给请求，不按声明的 bulk 长度预分配。
func (f *pipelineFlow) receive(n int) error {
	if f.shared != nil {
		if !f.take(int64(n)) {
			return errPipelineBytes
		}
		f.receiving.Add(int64(n))
	}
	return nil
}

func (f *pipelineFlow) discardInput(left int) {
	if f.shared != nil {
		f.shared.live.Add(int64(left) - f.receiving.Swap(int64(left)))
	}
}

func (s *Session) trackInput(r *Request, left int) {
	f := &s.pipeline
	if f.shared == nil {
		return
	}
	n := f.receiving.Swap(int64(left)) - int64(left)
	f.input.Add(n)
	a := &r.alloc.charge
	a.session = s
	a.input = n
	r.account = a
}

func (f *pipelineFlow) pending() int64 { return f.input.Load() + f.output.Load() }

func (s *Session) waitForPipeline(d *Router) bool {
	f := &s.pipeline
	if f.high == 0 || f.pending() < f.high {
		return true
	}
	// 前一批回复可在收集本批命令时到达。等待低水位前必须先交出已计费的
	// 命令，否则光是这些尚未入队的输入就可能阻止下降到一半。
	if s.hasBufferedCommands() && !s.flushBufferedCommands(d) {
		return false
	}
	// 只有客户端 reader 等待。共享的后端 reader 始终继续按序取回回复。
	b := &s.localReplies
	b.Lock()
	if b.drained == nil {
		b.drained = sync.NewCond(&b.Mutex)
	}
	f.paused.Store(true)
	f.shared.pauses.Add(1)
	for f.pending() > f.high/2 && !s.broken.IsTrue() {
		b.drained.Wait()
	}
	f.paused.Store(false)
	b.Unlock()
	return !s.broken.IsTrue()
}

func (f *pipelineFlow) chargeReply(n int64) bool { return f.chargeResponse(n, 0) }
func (f *pipelineFlow) chargeResponse(n, ownInput int64) bool {
	if n <= 0 || f.shared == nil {
		return true
	}
	if f.evicted.Load() {
		return false
	}
	output := f.output.Add(n)
	// 一条超大回复可以独占该会话。其余已发出的回复留一倍突发余量。
	// 同一条 MGET 的分片可能同时到达，不能把它们当成多个慢读请求。
	if (f.high == 0 || output <= 2*f.high || output == n || ownInput > 0 && f.input.Load() == ownInput) && f.take(n) {
		return true
	}
	f.output.Add(-n)
	return false
}

// 父请求及并发分片共用一份回执。负数表示 writer 已退出，迟到的回复只归还额度。
// 该对象复用 requestAlloc，不为每条命令增加分配。
type pipelineRequest struct {
	session *Session
	input   int64
	refs    atomic.Int32
	replies atomic.Int64
}

func (a *pipelineRequest) reply(n int64) bool {
	s := a.session
	if s.reactorStopping != nil || n <= 0 {
		return true
	} // Reactor 在放入回复环时按实际编码长度收取。
	f := &s.pipeline
	if a.replies.Load() < 0 {
		return false
	}
	if !f.chargeResponse(n, a.input) {
		if f.evicted.CompareAndSwap(false, true) {
			f.shared.disconnected.Add(1)
			s.markBroken()
			// Close 可能涉及 TLS、写锁或独享连接，不能在共享 reader 内执行。
			go s.CloseWithError(errPipelineBytes)
		}
		return false
	}
	// 断开路径设置符号位，与并发分片的加法按原子顺序裁决。已占的在途回复不可能达到 2^63 字节。
	if a.replies.Add(n) < 0 {
		s.returnPipeline(0, n)
		return false
	}
	return true
}

// 正常回收发生在 Batch.Wait 或 Reactor 已收齐回包之后，不再有并发分片。
// 不必和断开路径一样交换标记或递减共享引用数。
func (a *pipelineRequest) finish() {
	if out := a.replies.Load(); out >= 0 {
		a.session.returnPipeline(a.input, out)
	}
}

// 最低位为前端放弃标记，每个已入队分片占高位计数中的一个。
// 断开后最后一个分片释放输入，尚未断开时由前端的 finish 释放。
const (
	abandonedRef int32 = 1
	backendRef   int32 = 2
)

func (r *Request) releasePipeline() {
	a := r.account
	if a == nil {
		return
	}
	out := a.replies.Swap(math.MinInt64)
	if out < 0 {
		return
	}
	var input int64
	if a.refs.Add(abandonedRef) == abandonedRef {
		input = a.input
	}
	a.session.returnPipeline(input, out)
}

// 前端放弃且最后一份后端引用已归还时，输入额度已释放。
// 随后发生的迟到交接（包括关闭队列的拒收清理）不能重新取得归还权。
func (a *pipelineRequest) enqueue() bool {
	for {
		refs := a.refs.Load()
		if refs == abandonedRef {
			return false
		}
		if a.refs.CompareAndSwap(refs, refs+backendRef) {
			if refs == 0 {
				a.session.pipeline.backend.Add(a.input)
			}
			return true
		}
	}
}

func (a *pipelineRequest) backendDone() {
	if refs := a.refs.Add(-backendRef); refs < backendRef {
		f := &a.session.pipeline
		f.backend.Add(-a.input)
		if refs == abandonedRef {
			a.session.returnPipeline(a.input, 0)
		}
	}
}

func (s *Session) returnPipeline(input, out int64) {
	f := &s.pipeline
	if input|out == 0 {
		return
	}
	if input > 0 {
		f.input.Add(-input)
	}
	if out > 0 {
		f.output.Add(-out)
	}
	f.shared.live.Add(-(input + out))
	if f.paused.Load() && f.pending() <= f.high/2 {
		s.localReplies.Lock()
		s.localReplies.drained.Signal()
		s.localReplies.Unlock()
	}
}

func (r *Request) accountLocal(n int) {
	if r.account == nil || r.mirrorRouted || r.push != nil && r.push.unsolicited {
		return
	}
	if n > 0 {
		r.account.reply(int64(n))
		return
	}
	if r.Resp != nil {
		r.account.reply(mirrorRespSize(r.Resp))
	}
}

func (r *Request) accountResponse(resp *redis.Resp) bool {
	return r.account == nil || resp == nil || r.account.reply(mirrorRespSize(resp))
}
func (f *pipelineFlow) written(n int) {
	if f.shared != nil && n > 0 {
		f.output.Add(-int64(n))
		f.shared.live.Add(-int64(n))
	}
}
