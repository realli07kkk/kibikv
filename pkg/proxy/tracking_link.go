package proxy

import (
	"sync/atomic"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

// reader 是后端连接唯一解码者。前端有序循环一次最多等待一条普通回复。
// 任一链路异常时让客户端感知断连，禁止无声重建已丢失的跟踪状态。
type trackingLink struct {
	*dedicatedConn
	replies        chan *redis.Resp
	finished       chan struct{}
	armed, retired atomic.Bool
}

func (l *trackingLink) start(s *Session) {
	l.replies = make(chan *redis.Resp, 1)
	l.finished = make(chan struct{})
	go l.read(s)
}

func validInvalidation(v *redis.Resp) bool {
	if v == nil || v.Type != redis.TypePush || len(v.Array) != 2 || !v.Array[0].IsBulkBytes() || string(v.Array[0].Value) != "invalidate" {
		return false
	}
	keys := v.Array[1]
	if keys.Type == redis.TypeNull {
		return true
	}
	if !keys.IsArray() || len(keys.Array) == 0 {
		return false
	}
	for _, key := range keys.Array {
		if !key.IsBulkBytes() || key.Value == nil {
			return false
		}
	}
	return true
}

func (l *trackingLink) read(s *Session) {
	defer close(l.finished)
	defer func() {
		if !l.retired.Load() {
			l.stop("failed")
			if !s.feed.done() {
				s.requestDisconnect()
			}
		}
	}()
	for {
		budget := dedicatedReplyBudget
		v, err := l.wire.dec.DecodeRESP3(&budget)
		if err != nil || l.retired.Load() {
			return
		}
		if v.Type == redis.TypePush {
			if !validInvalidation(v) {
				return
			}
			data, err := redis.EncodeToBytes(v)
			if err != nil || !s.feed.enqueue(data) {
				return
			}
			continue
		}
		if !l.armed.Swap(false) {
			return
		}
		select {
		case l.replies <- v:
		case <-l.ctx.Done():
			return
		}
	}
}

func (l *trackingLink) exchange(a []*redis.Resp, deadline time.Time) *redis.Resp {
	if l.ctx.Err() != nil || l.wire.conn.SetWriteDeadline(deadline) != nil || !l.armed.CompareAndSwap(false, true) || l.wire.enc.EncodeMultiBulk(a, true) != nil {
		return nil
	}
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	select {
	case v := <-l.replies:
		l.touch()
		return v
	case <-l.ctx.Done():
	case <-timer.C:
	}
	return nil
}

// 沿用多键拆分、同槽检查和在途计数。不能在共享池执行跟踪读取或临时切换副本。
func (t *trackingState) forward(bc *BackendConn, r *Request) {
	r.latency.enqueue()
	if r.Batch != nil {
		r.Batch.Add(1)
	}
	l := t.links[bc.addr]
	if l == nil || !t.router.queryCurrent(r, t.version) {
		t.rejected = true
		bc.setResponse(r, topologyRetry(), nil)
		return
	}
	deadline := time.Now().Add(dedicatedIOTimeout)
	var v *redis.Resp
	if r.cacheNext != "" {
		v = l.exchange(queryArgs("CLIENT", "CACHING", r.cacheNext), deadline)
		if v != nil && v.IsError() {
			t.rejected = true
			bc.setResponse(r, v, nil)
			return
		}
		if v == nil || !v.IsString() || string(v.Value) != "OK" {
			t.rejected = true
			l.stop("failed")
			bc.setResponse(r, nil, ErrBackendConnReset)
			return
		}
	}
	v = l.exchange(r.Multi, deadline)
	if v == nil {
		l.stop("failed")
		bc.setResponse(r, nil, ErrBackendConnReset)
		return
	}
	bc.setResponse(r, v, nil)
}
