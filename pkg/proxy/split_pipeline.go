package proxy

import (
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

const (
	maxDedicatedCommands = 128
	maxDedicatedBytes    = 8 << 10
)

// 多键写只接受同一独享主库。跟踪读可投递至各自的原始连接。
func (d *Router) pipelineSplit(parent *Request, sub []Request) bool {
	if len(sub) < 2 || len(sub) > maxDedicatedCommands || parent.ACLIdentity != nil || parent.readRule != nil ||
		parent.cacheNext != "" || parent.tracking != nil && parent.writes != nil {
		return false
	}
	var refs [maxDedicatedCommands]*Request
	for i := range sub {
		refs[i] = &sub[i]
	}
	return d.sendDedicated(refs[:len(sub)], parent.tracking != nil && parent.IsReadOnly())
}

// 仅在当前读循环内持有。同一条连接只有一个解码者，不能由后来的
// 命令接管一条已经发送却尚未收到应答的连接。
type dedicatedTarget struct {
	backend   *BackendConn
	link      *dedicatedConn
	tracked   *trackingLink
	timer     *time.Timer
	count     int
	rejection *redis.Resp
	err       error
}

// 返回 false 时所有试探引用均已归还，且尚未发送任何字节。
// 在途计数取自非阻塞快照，不能拿着一个 slot 等待另一个 slot 解锁。
func (d *Router) sendDedicated(sub []*Request, allowPeers bool) bool {
	var targets [maxSplitTargets]dedicatedTarget
	var owner [maxDedicatedCommands]uint8
	var pins [maxDedicatedCommands]*slotStripe
	groups := targets[:0]
	var bytes int64
	for i, r := range sub {
		bytes += r.inputSize()
		bc, pin, _, ok := d.aggregateTarget(r, r.Seed16(), r.Multi[1].Value)
		k := 0
		for k < len(groups) && groups[k].backend != bc {
			k++
		}
		if !ok || k == cap(groups) || k != 0 && !allowPeers || bytes > maxDedicatedBytes {
			if ok {
				pin.inflight.Add(-1)
			}
			for _, held := range pins[:i] {
				held.inflight.Add(-1)
			}
			return false
		}
		if k == len(groups) {
			groups = append(groups, dedicatedTarget{backend: bc})
		}
		groups[k].count++
		pins[i], owner[i] = pin, uint8(k)
	}
	if w := sub[0].writes; w != nil && len(groups) > 1 {
		for _, g := range groups {
			// 首次写入仍由普通路径独立建连和处理名额不足，不提前登记新主库。
			if !w.dirty[g.backend.addr] || w.links[g.backend.addr] == nil {
				for _, pin := range pins[:len(sub)] {
					pin.inflight.Add(-1)
				}
				return false
			}
		}
	}
	for i, r := range sub {
		if r.Batch != nil {
			r.Batch.Add(1)
		}
		r.SlotStripe = pins[i]
		if r.latency != nil {
			r.latency.slot = int(pins[i].slotID)
		}
		r.latency.enqueue()
	}
	// 准入后不能回退。切换连接前刷出前一段，保持实际发出顺序。
	sent := len(sub)
	for i, r := range sub {
		g := &groups[owner[i]]
		// A、B、A 交错时第二次访问 A 不再调用 beginWrite。若 B 已断开，
		// 不能沿用先前检查过的 A 继续写。仍须读取第一段已经发出的应答。
		if r.writes != nil && i > 0 && owner[i-1] != owner[i] && !r.writes.current(r) {
			r.writes.rejected = true
			sent = i
			break
		}
		if g.rejection != nil || g.err != nil {
			continue
		}
		if g.link == nil {
			var extra [maxDedicatedCommands - 1]*slotStripe
			deps := extra[:0]
			if r.writes != nil {
				for j := i + 1; j < len(sub); j++ {
					if owner[j] == owner[i] {
						deps = append(deps, pins[j])
					}
				}
			}
			g.begin(r, deps)
			if g.link == nil || g.err != nil {
				continue
			}
		}
		r.acceptCost(g.link)
		flush := i+1 == len(sub) || owner[i] != owner[i+1]
		if g.link.wire.enc.EncodeMultiBulk(r.Multi, flush) != nil {
			g.abort(r)
		}
	}
	for i, r := range sub {
		g := &groups[owner[i]]
		if i >= sent {
			g.backend.setResponse(r, barrierLost(), nil)
			continue
		}
		reply := g.receive(r)
		g.backend.setResponse(r, reply, g.err)
	}
	for i := range groups {
		groups[i].finish()
	}
	return true
}

func (g *dedicatedTarget) finish() {
	if g.timer != nil {
		g.timer.Stop()
	}
	if g.link != nil && g.err == nil {
		if g.tracked == nil {
			g.link.setWaiting(false)
		} else {
			g.link.touch()
		}
	}
}

func (g *dedicatedTarget) begin(r *Request, extra []*slotStripe) {
	if w := r.writes; w != nil {
		g.link, g.rejection = w.beginWrite(g.backend, r, extra)
		if g.rejection != nil {
			w.rejected = true
		}
		return
	}
	t := r.tracking
	l := t.links[g.backend.addr]
	if l == nil || !t.router.queryCurrent(r, t.version) {
		t.rejected = true
		g.rejection = topologyRetry()
		return
	}
	deadline := time.Now().Add(dedicatedIOTimeout)
	g.link, g.tracked = l.dedicatedConn, l
	if !l.arm(g.count, deadline) {
		g.abort(r)
		return
	}
	g.timer = time.NewTimer(time.Until(deadline))
}

// 一条连接异常只拒绝其尚未配对的回复。其他已经发出的命令仍须收齐。
func (g *dedicatedTarget) abort(r *Request) {
	g.link.stop("failed")
	g.err = ErrBackendConnReset
	if r.writes != nil {
		r.writes.rejected = true
	} else {
		r.tracking.rejected = true
	}
}

// 跟踪连接由读协程分流 Push，只有普通应答消耗本批的计数。
func (g *dedicatedTarget) receive(r *Request) *redis.Resp {
	if g.rejection != nil || g.err != nil {
		return g.rejection
	}
	if g.tracked != nil {
		if v := g.tracked.receive(g.timer.C); v != nil {
			return v
		}
	} else {
		budget := dedicatedReplyBudget
		if v, err := g.link.wire.readReply(&budget); err == nil {
			return v
		}
	}
	g.abort(r)
	return nil
}
