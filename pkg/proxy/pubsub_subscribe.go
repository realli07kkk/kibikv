package proxy

import (
	"bytes"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

const (
	normalChannel = iota
	patternChannel
	shardChannel
	channelKinds
)

type subscriptionCounts [channelKinds]int
type subscriptions struct {
	version uint64
	timeout time.Duration
	keys    [channelKinds]map[string]bool
	links   map[int]*subscriptionLink
}
type subscriptionLink struct {
	*dedicatedConn
	acks     chan *redis.Resp
	retired  atomic.Bool
	finished chan struct{}
}

func (l *subscriptionLink) retire() {
	l.retired.Store(true)
	l.close()
	// 确保回滚后不会再把已撤销的消息排入下一次订阅。
	if l.finished != nil {
		<-l.finished
	}
}

func (l *subscriptionLink) read(s *Session) {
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
		budget := maxPushBytes
		v, e := l.wire.dec.DecodeBounded(&budget)
		if e != nil {
			return
		}
		if !v.IsError() {
			if !v.IsArray() || len(v.Array) < 3 || !v.Array[0].IsBulkBytes() {
				return
			}
			kind := v.Array[0].Value
			switch string(kind) {
			case "message", "smessage", "pmessage":
				size := 3
				if string(kind) == "pmessage" {
					size = 4
				}
				if len(v.Array) != size {
					return
				}
				for _, field := range v.Array[1:] {
					if !field.IsBulkBytes() {
						return
					}
				}
				data, err := s.encodePush(v)
				if err != nil || !s.feed.enqueue(data) {
					return
				}
				continue
			}
		}
		// 每条连接只有会话读循环发命令，只有此协程读确认与推送。
		select {
		case l.acks <- v:
		case <-l.ctx.Done():
			return
		}
	}
}

func (l *subscriptionLink) apply(op string, names []string, until time.Time) *redis.Resp {
	failed := func() *redis.Resp { return redis.NewErrorf("ERR subscription interrupted, reconnect and resubscribe") }
	if l.wire.conn.SetWriteDeadline(until) != nil {
		return failed()
	}
	a := make([]*redis.Resp, 1, 1+len(names))
	a[0] = bulkReply(op)
	for _, name := range names {
		a = append(a, bulkReply(name))
	}
	if l.wire.enc.EncodeMultiBulk(a, true) != nil {
		return failed()
	}
	timeout := time.NewTimer(time.Until(until))
	defer timeout.Stop()
	for _, name := range names {
		select {
		case <-l.ctx.Done():
			return failed()
		case <-timeout.C:
			return failed()
		case v := <-l.acks:
			if v.IsError() {
				return v
			}
			if len(v.Array) != 3 || !streamTokenEqual(v.Array[0].Value, op) || !v.Array[1].IsBulkBytes() ||
				!bytes.Equal(v.Array[1].Value, []byte(name)) || !v.Array[2].IsInt() {
				return failed()
			}
		}
	}
	return nil
}

func (p *subscriptions) counts() subscriptionCounts {
	return subscriptionCounts{len(p.keys[0]), len(p.keys[1]), len(p.keys[2])}
}

func (p *subscriptions) uses(plan *primaryPlan, i int) bool {
	if len(p.keys[patternChannel]) != 0 {
		return true
	}
	for _, kind := range []int{normalChannel, shardChannel} {
		for k := range p.keys[kind] {
			if plan.owner[Hash([]byte(k))%MaxSlotNum] == i {
				return true
			}
		}
	}
	return false
}

func (s *Session) subscribe(d *Router, r *Request) error {
	if len(r.Multi) > maxSubscriptions+1 {
		r.Resp = redis.NewErrorf("ERR too many channels")
		return nil
	}
	for _, v := range r.Multi[1:] {
		if len(v.Value) > maxChannelBytes {
			r.Resp = redis.NewErrorf("ERR channel too large")
			return nil
		}
	}
	if err := d.aclDryRunLocal(r); err != nil || r.Resp != nil {
		return err
	}
	if s.feed == nil {
		r.Resp = redis.NewErrorf("ERR subscription stream unavailable")
		return nil
	}
	r.Resp = s.updateSubscriptions(d, r)
	return nil
}

func (s *Session) updateSubscriptions(d *Router, r *Request) *redis.Resp {
	op := r.OpStr
	kind := normalChannel
	switch op {
	case "PSUBSCRIBE", "PUNSUBSCRIBE":
		kind = patternChannel
	case "SSUBSCRIBE", "SUNSUBSCRIBE":
		kind = shardChannel
	}
	add := op == "SUBSCRIBE" || op == "PSUBSCRIBE" || op == "SSUBSCRIBE"
	if add && len(r.Multi) == 1 {
		return redis.NewErrorf("ERR wrong number of arguments for '%s' command", op)
	}
	deadline := time.Now().Add(dedicatedIOTimeout)
	if !s.waitForPrevious(deadline) {
		return redis.NewErrorf("TRYAGAIN earlier commands still pending")
	}
	plan, fail := d.planPrimaries()
	if fail != nil {
		return fail
	}
	p := s.subscriptions
	if p == nil {
		p = &subscriptions{version: plan.version, timeout: s.Conn.ReaderTimeout, links: make(map[int]*subscriptionLink)}
		for k := range p.keys {
			p.keys[k] = make(map[string]bool)
		}
	} else if p.version != plan.version {
		s.requestDisconnect()
		return topologyRetry()
	}
	next := maps.Clone(p.keys[kind])
	counts := p.counts()
	names := make([]string, 0, len(r.Multi)-1)
	for _, v := range r.Multi[1:] {
		names = append(names, string(v.Value))
	}
	if len(names) == 0 {
		names = slices.Sorted(maps.Keys(next))
	}
	targets := make(map[int][]string)
	var first *redis.Resp
	var frames bytes.Buffer
	ack := func(key *redis.Resp) {
		n := counts[normalChannel] + counts[patternChannel]
		if kind == shardChannel {
			n = counts[shardChannel]
		}
		v := arrayReply(bulkReply(strings.ToLower(op)), key, intReply(int64(n)))
		if first == nil {
			first = v
		}
		data, _ := s.encodePush(v)
		frames.Write(data)
	}
	if len(names) == 0 {
		ack(redis.NewBulkBytes(nil))
	}
	for _, name := range names {
		// 重复订阅、重复退订同样要逐个返回确认，但不会创建重复订阅。
		if next[name] != add {
			if add {
				next[name] = true
				counts[kind]++
			} else {
				delete(next, name)
				counts[kind]--
			}
			if kind == patternChannel {
				for i := range plan.nodes {
					targets[i] = append(targets[i], name)
				}
			} else {
				i := plan.owner[Hash([]byte(name))%MaxSlotNum]
				targets[i] = append(targets[i], name)
			}
		}
		ack(bulkReply(name))
	}
	total := counts[0] + counts[1] + counts[2]
	if total > maxSubscriptions {
		return redis.NewErrorf("ERR subscription limit exceeded")
	}

	// 先为新主库预约所有连接。配额或拨号失败时尚未发送订阅，原来的订阅保持不变。
	var opened []int
	rollback := func() {
		for _, i := range opened {
			p.links[i].retire()
			delete(p.links, i)
		}
	}
	for i := range targets {
		if p.links[i] != nil {
			continue
		}
		if !add {
			rollback()
			return topologyRetry()
		}
		l, e := d.openDedicated(r, plan.nodes[i].address, dedicatedAllSlots, plan.version, dedicatedPubSub, deadline)
		if e != nil {
			rollback()
			return e
		}
		if l.wire.conn.SetReadDeadline(time.Time{}) != nil {
			l.close()
			rollback()
			return topologyRetry()
		}
		l.setWaiting(true)
		p.links[i] = &subscriptionLink{dedicatedConn: l, acks: make(chan *redis.Resp, 1)}
		opened = append(opened, i)
	}
	if add {
		s.feed.pause()
	}
	for _, i := range opened {
		p.links[i].finished = make(chan struct{})
		go p.links[i].read(s)
	}
	for i, channels := range targets {
		fail = p.links[i].apply(op, channels, deadline)
		if fail != nil {
			break
		}
	}
	if fail == nil && !d.queryCurrent(r, plan.version) {
		fail = topologyRetry()
	}
	if fail != nil {
		// 已投递的控制命令可能只在部分主库生效，不静默重订或继续报告旧状态。
		if s.subscriptions != nil {
			s.requestDisconnect()
		} else {
			rollback()
			s.feed.discardPending()
		}
		return fail
	}
	p.keys[kind] = next
	for i, l := range p.links {
		if !p.uses(plan, i) {
			l.retire()
			delete(p.links, i)
		}
	}
	if total == 0 {
		s.subscriptions = nil
		s.subCounts.Store(nil)
		s.Conn.ReaderTimeout = p.timeout
	} else {
		s.subscriptions = p
		s.subCounts.Store(&counts)
		s.Conn.ReaderTimeout = 0
	}
	r.push = &pushFrame{data: frames.Bytes(), resume: add}
	return first
}
