package proxy

import (
	"bytes"
	"errors"
	"math"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

func (c *Config) crossSlotAllowed(op string) bool {
	switch op {
	case "ZINTER", "ZUNION", "ZDIFF", "ZINTERCARD":
		return c.CrossSlotZSetsEnabled
	case "LCS":
		return c.CrossSlotLCSEnabled
	case "TOUCH":
		return c.CrossSlotTouchEnabled
	case "SUNION", "SDIFF", "SINTER", "SINTERCARD":
		return c.CrossSlotSetsEnabled
	}
	return false
}

type crossNode struct {
	addr string
	keys []*redis.Resp
	wire *dedicatedConn
}
type crossQuery struct {
	d         *Router
	r         *Request
	version   uint64
	deadline  time.Time
	remaining int
	steps     int
	nodes     []*crossNode
	byKey     []*crossNode
	stripes   []*slotStripe
}

func (s *Session) crossSlot(r *Request, d *Router, keys []*redis.Resp) *redis.Resp {
	c := d.config
	if len(keys) > c.CrossSlotMaxKeys || r.inputSize() > 1<<20 {
		return redis.NewErrorf("ERR cross-slot key or request size limit exceeded")
	}
	if r.requiresReplica() {
		r.readRule.rejected.Add(1)
		return redis.NewErrorf("TRYAGAIN cross-slot requests require primaries")
	}
	if d.crossActive.Add(1) > int32(c.CrossSlotConcurrency) {
		d.crossActive.Add(-1)
		return redis.NewErrorf("BUSY cross-slot concurrency limit reached")
	}
	defer d.crossActive.Add(-1)
	timeout := c.CrossSlotTimeout.Duration()
	if c.ProxyEngine == EngineReactor && r.UnixNano > 0 {
		// Reactor 可能在提交慢路径之前已经等待过前序命令，不能重新分配完整预算。
		timeout -= time.Duration(max(0, redis.NowUnixNano()-r.UnixNano))
		if timeout <= 0 {
			return redis.NewErrorf("TRYAGAIN earlier commands still pending")
		}
	}
	x := crossQuery{d: d, r: r, deadline: time.Now().Add(timeout), remaining: c.CrossSlotMaxBytes.AsInt()}
	// 独享连接不沿用共享池的命令队列。先等同一会话的前序写完成，
	// 等待计入总超时，并且此时尚未持有 slot 或建立连接。
	if !s.waitForPrevious(x.deadline) {
		return redis.NewErrorf("TRYAGAIN earlier commands still pending")
	}
	defer x.close()
	if e := x.prepare(keys); e != nil {
		return e
	}
	if r.readRule != nil {
		readDecision{rule: r.readRule, fallback: r.readRule.Route != "primary_only" && !r.stickPrimary}.commit(r)
	}
	var v *redis.Resp
	switch r.OpStr {
	case "ZINTER", "ZUNION", "ZDIFF", "ZINTERCARD":
		v = x.zsets(keys)
	case "LCS":
		v = x.lcs(keys)
	case "TOUCH":
		v = x.touch()
	default:
		v = x.sets(keys)
	}
	if e := x.check(); e != nil {
		return e
	}
	return v
}

func (x *crossQuery) check() *redis.Resp {
	if !time.Now().Before(x.deadline) {
		return redis.NewErrorf("ERR cross-slot operation timed out")
	}
	if !x.d.queryCurrent(x.r, x.version) {
		return topologyRetry()
	}
	return nil
}

func (x *crossQuery) close() {
	for _, n := range x.nodes {
		if n.wire != nil {
			n.wire.close()
		}
	}
	for _, f := range x.stripes {
		f.inflight.Add(-1)
	}
}

// 只保护请求涉及的 slot。持有另一个 slot 的屏障时绝不等待解锁。
func (x *crossQuery) plan(keys []*redis.Resp) *redis.Resp {
	if !x.d.mu.TryRLock() {
		return topologyRetry()
	}
	defer x.d.mu.RUnlock()
	if x.d.closed {
		return topologyRetry()
	}
	x.version = x.d.topoVersion.Load()
	nodes := make(map[string]*crossNode)
	for _, key := range keys {
		id := Hash(key.Value) % MaxSlotNum
		st, f, ok := x.d.slots[id].tryAcquireRoutingSnapshot(x.r)
		if !ok {
			return topologyRetry()
		}
		x.stripes = append(x.stripes, f)
		if st.migrateBC != nil || st.backendBC == nil {
			return topologyRetry()
		}
		addr := st.backendBC.Addr()
		n := nodes[addr]
		if n == nil {
			if len(nodes) >= x.d.config.CrossSlotMaxPrimaries {
				return redis.NewErrorf("ERR cross-slot primary limit exceeded")
			}
			n = &crossNode{addr: addr}
			nodes[addr] = n
			x.nodes = append(x.nodes, n)
		}
		n.keys = append(n.keys, key)
		x.byKey = append(x.byKey, n)
	}
	return nil
}

func (x *crossQuery) prepare(keys []*redis.Resp) *redis.Resp {
	if e := x.plan(keys); e != nil {
		return e
	}
	// 拨号和所有网络等待均在释放路由读锁后。
	if x.parallelLCS() {
		return x.prepareLCS()
	}
	for _, n := range x.nodes {
		if e := x.check(); e != nil {
			return e
		}
		if v := x.d.authorizeQuery(n.addr, x.r, x.version, x.deadline); v != nil {
			return v
		}
		w, e := x.d.openDedicated(x.r, n.addr, dedicatedPinned, x.version, dedicatedCross, x.deadline)
		if e != nil {
			return e
		}
		n.wire = w
	}
	return nil
}

func crossBudgetError() *redis.Resp { return redis.NewErrorf("ERR cross-slot memory budget exceeded") }
func (x *crossQuery) take(n int) bool {
	if n < 0 || n > x.remaining {
		return false
	}
	x.remaining -= n
	return true
}
func (x *crossQuery) beginCall() *redis.Resp {
	if e := x.check(); e != nil {
		return e
	}
	x.steps++
	if x.steps > 512 {
		return redis.NewErrorf("ERR cross-slot page limit exceeded")
	}
	return nil
}

func (x *crossQuery) call(n *crossNode, a []*redis.Resp) *redis.Resp {
	if fail := x.beginCall(); fail != nil {
		return fail
	}
	return crossReply(n.wire.call(a, &x.remaining))
}

func crossReply(v *redis.Resp, e error) *redis.Resp {
	if errors.Is(e, redis.ErrReplyBudget) {
		return crossBudgetError()
	}
	if e != nil {
		return redis.NewErrorf("ERR cross-slot primary query failed")
	}
	if v.IsError() && bytes.HasPrefix(v.Value, []byte("NOPERM")) {
		return redis.NewErrorf("NOPERM cross-slot query denied")
	}
	return v
}

// 分页读取一个输入，保留二进制成员。调用者须按成员去重，避免游标扫描重复计入。
func (x *crossQuery) scan(index int, key *redis.Resp, command string, visit func([]*redis.Resp) *redis.Resp) *redis.Resp {
	a := []*redis.Resp{bulkReply(command), key, bulkReply("0"), bulkReply("COUNT"), bulkReply("256")}
	for {
		v := x.call(x.byKey[index], a)
		if v.IsError() {
			return v
		}
		if !v.IsArray() || len(v.Array) != 2 || !v.Array[0].IsBulkBytes() || !v.Array[1].IsArray() || v.Array[1].Array == nil {
			return redis.NewErrorf("ERR invalid cross-slot scan response")
		}
		cur := v.Array[0]
		pos, ok := decimalUint(cur.Value)
		if !ok || pos != 0 && bytes.Equal(cur.Value, a[2].Value) {
			return redis.NewErrorf("ERR invalid cross-slot cursor")
		}
		if e := visit(v.Array[1].Array); e != nil {
			return e
		}
		if pos == 0 {
			return nil
		}
		a[2] = cur
	}
}

func (x *crossQuery) touch() *redis.Resp {
	var total int64
	for _, n := range x.nodes {
		v := x.call(n, append(queryArgs("TOUCH"), n.keys...))
		if v.IsError() {
			return v
		}
		val, ok := decimalUint(v.Value)
		if !v.IsInt() || !ok || val > uint64(len(n.keys)) {
			return redis.NewErrorf("ERR invalid TOUCH reply")
		}
		total += int64(val)
	}
	return intReply(total)
}

func cardLimit(opts []*redis.Resp) (int64, *redis.Resp) {
	if len(opts) == 0 {
		return 0, nil
	}
	if len(opts) == 2 && streamTokenEqual(opts[0].Value, "LIMIT") {
		n, ok := decimalUint(opts[1].Value)
		if ok && n <= math.MaxInt64 {
			return int64(n), nil
		}
	}
	return 0, redis.NewErrorf("ERR invalid cardinality limit")
}

func (x *crossQuery) sets(keys []*redis.Resp) *redis.Resp {
	op := x.r.OpStr
	var limit int64
	if op == "SINTERCARD" {
		n, e := cardLimit(x.r.Multi[2+len(keys):])
		if e != nil {
			return e
		}
		limit = n
	}
	var result map[string]struct{}
inputs:
	for i, k := range keys {
		// 重复键复用第一次的观察。差集再次遇见首键时应清空，其他新键仍须检查类型。
		for j, prev := range keys[:i] {
			if bytes.Equal(prev.Value, k.Value) {
				if j == 0 && op == "SDIFF" {
					clear(result)
				}
				continue inputs
			}
		}
		members := map[string]struct{}{}
		if e := x.scan(i, k, "SSCAN", func(items []*redis.Resp) *redis.Resp {
			for _, m := range items {
				if !m.IsBulkBytes() || m.Value == nil {
					return redis.NewErrorf("ERR invalid SSCAN member")
				}
				// 成员拷贝、哈希表和合并后的键索引一起计费，重复项仍消耗读取预算。
				if !x.take(160 + len(m.Value)) {
					return crossBudgetError()
				}
				members[string(m.Value)] = struct{}{}
			}
			return nil
		}); e != nil {
			return e
		}
		switch {
		case i == 0:
			result = members
		case op == "SUNION":
			for k := range members {
				result[k] = struct{}{}
			}
		case op == "SDIFF":
			for k := range members {
				delete(result, k)
			}
		default:
			for k := range result {
				if _, ok := members[k]; !ok {
					delete(result, k)
				}
			}
		}
	}
	if op == "SINTERCARD" {
		count := int64(len(result))
		if limit > 0 {
			count = min(count, limit)
		}
		return intReply(count)
	}
	if len(result) > x.d.config.CrossSlotMaxResults {
		return redis.NewErrorf("ERR cross-slot result limit exceeded")
	}
	if !x.take(96 * len(result)) {
		return crossBudgetError()
	}
	out := make([]*redis.Resp, 0, len(result))
	for member := range result {
		if !x.take(len(member)) {
			return crossBudgetError()
		}
		out = append(out, bulkReply(member))
	}
	if x.r != nil && x.r.resp3 {
		return &redis.Resp{Type: redis.TypeSet, Array: out}
	}
	return redis.NewArray(out)
}
