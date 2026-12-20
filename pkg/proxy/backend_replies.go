package proxy

import "sync/atomic"

// 只在一次后端连接生命周期内使用。写协程把同一次已刷出的请求串成一组，
// 读协程逐个摘下，再按原协议收取回复。仍按实际帧数限制等待配对的窗口。
type backendReplies struct {
	ready   chan *Request // 每组首帧占一个通道位置。
	extra   atomic.Int64  // 同组其余帧占用的位置，包括逐键拆分的回复。
	waiting atomic.Bool
	space   chan struct{}

	// 以下只有读协程访问。
	next    *Request
	release int
}

func newBackendReplies(limit int) *backendReplies {
	return &backendReplies{ready: make(chan *Request, limit), space: make(chan struct{}, 1)}
}

// 单生产者。读取两个计数期间只有消费者能归还位置，最多会低估空位。
func (q *backendReplies) room() int {
	return cap(q.ready) - len(q.ready) - int(q.extra.Load())
}

func replyFrames(r *Request) int { return max(1, int(r.splitCount)) }

func (q *backendReplies) send(batch []*Request) {
	for len(batch) != 0 {
		need := replyFrames(batch[0])
		if need == 1 && (len(batch) == 1 || cap(q.ready) <= 1) && q.extra.Load() == 0 {
			// 包括 backend_max_pipeline=0 的无缓冲交接。
			q.ready <- batch[0]
			batch = batch[1:]
			continue
		}
		room := q.room()
		if room < need {
			q.waiting.Store(true)
			if q.room() < need {
				<-q.space
			}
			q.waiting.Store(false)
			continue
		}
		n, frames := 1, need
		for n < len(batch) {
			m := replyFrames(batch[n])
			if frames+m > room {
				break
			}
			batch[n-1].nextReply = batch[n]
			frames += m
			n++
		}
		if frames > 1 {
			q.extra.Add(int64(frames - 1))
		}
		q.ready <- batch[0]
		batch = batch[n:]
	}
}

func (q *backendReplies) signal() {
	if q.waiting.Load() {
		select {
		case q.space <- struct{}{}:
		default:
		}
	}
}

func (q *backendReplies) take() *Request {
	// 协程回到这里时上一项已经完整消费或失败。通常一次归还整组；
	// 有写协程等空间时则尽快唤醒。最后一项归还后才等下一组。
	if q.release != 0 && (q.next == nil || q.waiting.Load()) {
		q.extra.Add(-int64(q.release))
		q.release = 0
		q.signal()
	}
	r := q.next
	if r == nil {
		r = <-q.ready
		if r == nil {
			return nil
		}
		q.signal()
		q.release += replyFrames(r) - 1
	} else {
		q.release += replyFrames(r)
	}
	// setResponse 之后请求随时可能回池，不再通过它遍历下一项。
	q.next, r.nextReply = r.nextReply, nil
	return r
}
