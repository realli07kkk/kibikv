package proxy

import (
	"fmt"
	"strconv"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

// 关闭多键聚合时，后端始终逐键执行。稳定主库按连接交接，
// 一条连接时只传递父请求。每个涉及的 slot 保留一份引用，直至所属批次完成。
func (d *Router) forwardSplit(r *Request, n, fields int) error {
	if d.tryPackedSplit(r, n, fields, nil) {
		return nil
	}
	sub, err := d.dispatchSplit(r, n, fields)
	if err != nil {
		return err
	}
	r.mirrorRouted = true
	r.Coalesce = func() error {
		var replies splitReplies
		for i := range sub {
			if sub[i].Err != nil {
				return sub[i].Err
			}
			if err := replies.accept(r.OpStr, i, len(sub), sub[i].Resp); err != nil {
				return err
			}
		}
		r.Resp = replies.result(r.OpStr)
		return nil
	}
	return nil
}

const (
	maxSplitTargets = 8
	maxSplitKeys    = 128
)

type splitTarget struct {
	bc       *BackendConn
	first    *slotStripe
	extra    []*slotStripe
	extraLen int
	count    int
}

func (g *splitTarget) push(r *Request, batch *sharedBatch) {
	r.SlotStripe, r.aggFences = g.first, g.extra
	r.splitCount = uint8(g.count)
	if batch != nil {
		batch.add(r, g.bc)
		return
	}
	if r.writes != nil || r.tracking != nil {
		if r.Batch != nil {
			r.Batch.Add(1)
		}
		link := dedicatedTarget{backend: g.bc, count: g.count}
		link.begin(r, g.extra)
		defer link.finish()
		if link.link != nil && link.err == nil {
			r.acceptCost(link.link)
			if r.encodeSplit(link.link.wire.enc, true) != nil {
				link.abort(r)
			}
		}
		// 断流已由独享连接处理，不能关闭旁路的共享连接。
		_ = g.bc.readSplit(r, nil, &link)
		return
	}
	g.bc.PushBack(r)
}

func (d *Router) tryPackedSplit(r *Request, n, fields int, batch *sharedBatch) bool {
	dedicated := r.writes != nil || r.tracking != nil
	if n < 2 || n > maxSplitKeys || r.resp3 && !dedicated || r.ACLIdentity != nil || r.cacheNext != "" ||
		r.writes != nil && (r.IsReadOnly() || r.tracking != nil) ||
		r.readRule != nil || r.latency != nil || d.config == nil || d.multikeyAggregateEnabled() || d.config.BackendMaxPipeline < n {
		return false
	}
	// 额外的帧头和命令名同样占用后端缓冲。只对小请求共用队列项。
	if r.splitWireSize(n) > maxDedicatedBytes {
		return false
	}
	var bySlot [MaxSlotNum]uint8 // 0 表示尚未选址，其余是组下标加 1。
	var byKey [maxSplitKeys]uint8
	var ids [maxSplitKeys]uint16
	otherSlots := ids[:0]
	var targets [maxSplitTargets]splitTarget
	groups := targets[:0]
	for i := range n {
		id := Hash(r.Multi[1+i*fields].Value) % MaxSlotNum
		if bySlot[id] == 0 {
			slot := &d.slots[id]
			st, pin, ok := slot.tryAcquireRoutingSnapshot(r)
			if !ok {
				goto fallback
			}
			if st.backendBC == nil || st.migrateBC != nil || !dedicated && !r.IsMasterOnly() && len(st.replicaGroups) != 0 {
				pin.inflight.Add(-1)
				goto fallback
			}
			bc := slot.primaryBackend(st, r)
			k := 0
			for k < len(groups) && groups[k].bc != bc {
				k++
			}
			if bc == nil || k == cap(groups) || dedicated && k != 0 {
				pin.inflight.Add(-1)
				goto fallback
			}
			if k == len(groups) {
				groups = append(groups, splitTarget{bc: bc, first: pin})
			} else {
				groups[k].extraLen++
				otherSlots = append(otherSlots, uint16(id))
			}
			bySlot[id] = uint8(k + 1)
		}
		j := bySlot[id] - 1
		groups[j].count++
		byKey[i] = j
	}
	if !dedicated {
		// 单独投递时目标太分散则逐键走。先取得全部连接名额再开始发送，不能部分回退。
		if batch == nil && len(groups)*2 > n {
			goto fallback
		}
		for i, g := range groups {
			if !g.bc.splitBusy.CompareAndSwap(false, true) {
				for _, prior := range groups[:i] {
					prior.bc.splitBusy.Store(false)
				}
				goto fallback
			}
		}
	}
	// 每 slot 的计数器地址固定，仅由 slot 号和本会话决定。全部试探成功后
	// 一次分配额外引用，在不同连接间划出互不重叠的范围。
	if len(otherSlots) > 0 {
		pins := make([]*slotStripe, len(otherSlots))
		for i, g := range groups {
			if g.extraLen != 0 {
				groups[i].extra, pins = pins[:0:g.extraLen], pins[g.extraLen:]
			}
		}
		for _, id := range otherSlots {
			g := &groups[bySlot[id]-1]
			g.extra = append(g.extra, d.slots[id].stripeFor(r))
		}
	}
	if len(groups) == 1 {
		groups[0].push(r, batch)
	} else {
		r.pushSplitGroups(groups, byKey[:n], fields, batch)
	}
	r.mirrorRouted = true
	return true

fallback:
	for _, g := range groups {
		g.first.inflight.Add(-1)
	}
	for _, id := range otherSlots {
		d.slots[id].stripeFor(r).inflight.Add(-1)
	}
	return false
}

func (r *Request) splitWireSize(n int) int64 {
	return r.inputSize() + int64(n-1)*(4+mirrorRespSize(r.Multi[0]))
}

func (r *Request) pushSplitGroups(groups []splitTarget, owners []uint8, width int, batch *sharedBatch) {
	sub := r.MakeSubRequest(len(groups))
	args := make([]*redis.Resp, len(groups)+width*len(owners))
	for i, g := range groups {
		n := 1 + g.count*width
		sub[i].Multi, args = args[:1:n], args[n:]
		sub[i].Multi[0] = r.Multi[0]
	}
	for i, k := range owners {
		start := 1 + i*width
		sub[k].Multi = append(sub[k].Multi, r.Multi[start:start+width]...)
	}
	for i := range groups {
		groups[i].push(&sub[i], batch)
	}
	order := append([]uint8(nil), owners...)
	r.Coalesce = func() error {
		var index [maxSplitTargets]uint8
		var replies splitReplies
		if r.OpStr == "MGET" {
			replies.values = make([]*redis.Resp, len(order))
		}
		for i, k := range order {
			part, offset := &sub[k], index[k]
			index[k]++
			if part.Err != nil {
				// 同一主库可能较早返回较后位置的错误，按原键序裁决。
				if part.splitErrorAt == offset {
					return part.Err
				}
				continue
			}
			switch r.OpStr {
			case "MGET":
				replies.values[i] = part.Resp.Array[offset]
			case "MSET":
				if i+1 == len(order) {
					replies.last = part.Resp
				}
			default:
				if offset == 0 {
					if err := replies.accept(r.OpStr, i, len(order), part.Resp); err != nil {
						return err
					}
				}
			}
		}
		r.Resp = replies.result(r.OpStr)
		return nil
	}
}

func (r *Request) encodeSplit(enc *redis.Encoder, flush bool) error {
	width := 1
	if r.OpStr == "MSET" {
		width = 2
	}
	return enc.EncodeSplit(r.Multi, width, flush)
}

// 保留第一个错误，同时继续收齐同批已发送的回复，避免后续请求读到前一批的数据。
// 只有收发失败会放弃连接。所有路径都只调用一次 setResponse。
func (bc *BackendConn) readSplit(r *Request, dec *redis.Decoder, dedicated *dedicatedTarget) error {
	err, first := bc.consumeSplit(r, dec, dedicated)
	if err != nil {
		bc.setResponse(r, nil, first)
	}
	return err
}

// 断流时把连接错误和首个业务错误分别交回调用方。共享连接要等旧写端退出再通知客户端。
func (bc *BackendConn) consumeSplit(r *Request, dec *redis.Decoder, dedicated *dedicatedTarget) (error, error) {
	if dedicated == nil && r.OpStr != "MGET" && bc.readAcknowledgements(r, dec) {
		return nil, nil
	}
	var replies splitReplies
	var first error
	// MGET 只保留子节点，MSET 只取最后的状态，其余只累计整数。
	var item redis.Resp
	if r.OpStr == "MGET" && dedicated == nil {
		nodes := make([]redis.Resp, r.splitCount)
		replies.values = make([]*redis.Resp, len(nodes))
		for i := range nodes {
			replies.values[i] = &nodes[i]
		}
	}
	for i := range int(r.splitCount) {
		v := &item
		var err error
		if dedicated != nil {
			v = dedicated.receive(r)
			err = dedicated.err
		} else {
			var single []*redis.Resp
			if replies.values != nil {
				single = replies.values[i : i+1 : i+1]
			}
			if err = dec.DecodeInto(&item, single); err != nil {
				err = bc.ioError(err)
			} else if item.IsError() {
				bc.observeErrorFrame(item.Value)
			}
		}
		if err != nil {
			if first == nil {
				first, r.splitErrorAt = err, uint8(i)
			}
			return err, first
		}
		if r.costUnits > 1 {
			r.costUnits--
			r.cost.stats.inflight.Add(-1)
		}
		if !r.accountResponse(v) && first == nil {
			first, r.splitErrorAt = errPipelineBytes, uint8(i)
		}
		if first == nil {
			first = replies.accept(r.OpStr, i, int(r.splitCount), v)
			if first != nil {
				r.splitErrorAt = uint8(i)
			}
		}
	}
	if first != nil {
		bc.setResponse(r, nil, first)
	} else {
		bc.setResponse(r, replies.result(r.OpStr), nil)
	}
	return nil, nil
}

func (bc *BackendConn) readAcknowledgements(r *Request, dec *redis.Decoder) bool {
	typ := redis.TypeInt
	if r.OpStr == "MSET" {
		typ = redis.TypeString
	}
	n := int(r.splitCount)
	total, size, ok := dec.TakeAcknowledgements(typ, n)
	if !ok {
		return false
	}
	// 仍按单帧计费。超过额度必须保留首个失败的键序，不能把整组当成一帧。
	if r.account != nil {
		for i := range n {
			if !r.account.reply(size) {
				r.splitErrorAt = uint8(i)
				bc.setResponse(r, nil, errPipelineBytes)
				return true
			}
		}
	}
	resp := RespOK
	if typ == redis.TypeInt {
		resp = redis.NewInt(strconv.AppendInt(nil, total, 10))
	}
	bc.setResponse(r, resp, nil)
	return true
}

// 普通拆分、同连接连续收发共用错误、重复键、求和和返回值语义。
type splitReplies struct {
	values []*redis.Resp
	last   *redis.Resp
	sum    int64
}

func (s *splitReplies) accept(op string, i, count int, v *redis.Resp) error {
	if v == nil {
		return ErrRespIsRequired
	}
	switch op {
	case "MGET":
		if !v.IsArray() || len(v.Array) != 1 {
			return fmt.Errorf("bad mget resp: %s array.len = %d", v.Type, len(v.Array))
		}
		if s.values == nil {
			s.values = make([]*redis.Resp, count)
		}
		s.values[i] = v.Array[0]
	case "MSET":
		if !v.IsString() {
			return fmt.Errorf("bad mset resp: %s value.len = %d", v.Type, len(v.Value))
		}
		s.last = v
	default:
		name := "del"
		if op == "EXISTS" {
			name = "exists"
		}
		if !v.IsInt() {
			return fmt.Errorf("bad %s resp: %s value.len = %d", name, v.Type, len(v.Value))
		}
		n, err := redis.Btoi64(v.Value)
		if err != nil {
			return fmt.Errorf("bad %s resp: %s value = %q", name, v.Type, v.Value)
		}
		s.sum += n
	}
	return nil
}

func (s *splitReplies) result(op string) *redis.Resp {
	switch op {
	case "MGET":
		return redis.NewArray(s.values)
	case "MSET":
		return s.last
	default:
		return redis.NewInt(strconv.AppendInt(nil, s.sum, 10))
	}
}
