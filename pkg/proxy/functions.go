package proxy

import (
	"bytes"
	"crypto/sha256"
	"slices"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

const dedicatedFunctions = "function_query"

func functionReadEnabled(c *Config) bool { return c.FunctionReadEnabled || c.FunctionCallEnabled }

// 函数库不属于 slot 数据。不能假设迁移源、目标和副本都已安装同一版本。
// 零键调用固定使用 slot 0，绝不把函数参数当成路由键。
func (d *Router) callFunction(r *Request, k checkedKeys) error {
	if len(r.Multi[1].Value) == 0 || len(r.Multi[1].Value) > 1024 {
		r.Resp = redis.NewErrorf("ERR invalid function name")
		return nil
	}
	if r.requiresReplica() {
		r.readRule.rejected.Add(1)
		return errNoReplica
	}
	id := int(Hash(k.first()) % MaxSlotNum)
	_, v, ok := d.stablePrimary(id)
	if !ok {
		r.Resp = topologyRetry()
		return nil
	}
	q, e := d.primaryQuery(r, id, v)
	if e != nil {
		r.Resp = e
		return nil
	}
	return d.handleRequestWithHotKeyCacheInvalidation(r, func() error {
		if !d.beginScript(id, r) {
			q.release()
			return errSlotLocked
		}
		r.SlotStripe = q.stripe
		if r.latency != nil {
			r.latency.slot = id
		}
		r.mirrorRouted = true
		q.backend.PushBack(r)
		return nil
	})
}

func parseFunctionQuery(a []*redis.Resp) (cmd []*redis.Resp, target string, stats bool) {
	if len(a) < 2 || len(a) > 6 {
		return nil, "", false
	}
	if len(a) >= 4 && streamTokenEqual(a[len(a)-2].Value, "ON") {
		v := a[len(a)-1].Value
		if len(v) == 0 || len(v) > 512 {
			return nil, "", false
		}
		target = string(v)
		a = a[:len(a)-2]
	}
	if len(a) == 2 && streamTokenEqual(a[1].Value, "STATS") {
		return a, target, true
	}
	if streamTokenEqual(a[1].Value, "LIST") && (len(a) == 2 || len(a) == 4 && streamTokenEqual(a[2].Value, "LIBRARYNAME") && len(a[3].Value) <= 512) {
		return a, target, false
	}
	return nil, "", false
}

func (d *Router) functionStatus(r *Request) *redis.Resp {
	cmd, target, stats := parseFunctionQuery(r.Multi)
	if cmd == nil {
		return redis.NewErrorf("ERR only FUNCTION LIST [LIBRARYNAME pattern] and STATS [ON primary] are supported")
	}
	if !d.beginGlobal() {
		return redis.NewErrorf("BUSY too many global queries")
	}
	defer d.globalActive.Add(-1)
	p, fail := d.planPrimaries()
	if fail != nil {
		return fail
	}
	deadline := time.Now().Add(dedicatedIOTimeout)
	budget := 8 << 20
	var first *redis.Resp
	var fingerprint [32]byte
	longest := int64(-1)
	for _, node := range p.nodes {
		if target != "" && target != node.address {
			continue
		}
		l, fail := d.openDedicated(r, node.address, dedicatedAllSlots, p.version, dedicatedFunctions, deadline)
		if fail != nil {
			return fail
		}
		v, err := l.call(cmd, &budget)
		l.close()
		if err != nil {
			return redis.NewErrorf("ERR FUNCTION query failed or exceeded budget")
		}
		if v.IsError() {
			return v
		}
		var compare *redis.Resp
		duration := int64(-1)
		if stats {
			var ok bool
			duration, ok = cleanFunctionStats(v)
			if !ok {
				return redis.NewErrorf("ERR invalid FUNCTION STATS response")
			}
			compare = v.Array[3]
		} else {
			if !sortFunctionList(v) {
				return redis.NewErrorf("ERR invalid FUNCTION LIST response")
			}
			compare = v
		}
		// LIST 顺序无保证。只比较规范化后的可见元数据，不请求或缓存函数源码。
		encoded, e := redis.EncodeToBytes(compare)
		if e != nil {
			return redis.NewErrorf("ERR malformed FUNCTION metadata")
		}
		sum := sha256.Sum256(encoded)
		if first == nil {
			first = v
			fingerprint = sum
		} else if fingerprint != sum {
			return redis.NewErrorf("TRYAGAIN inconsistent FUNCTION metadata, query each primary with ON")
		}
		if stats && duration > longest {
			first.Array[1] = v.Array[1]
			longest = duration
		}
	}
	if !d.queryCurrent(r, p.version) {
		return topologyRetry()
	}
	if first == nil {
		return redis.NewErrorf("ERR unknown primary")
	}
	return first
}

func functionFields(v *redis.Resp, fields ...string) bool {
	if v == nil || (!v.IsArray() && v.Type != redis.TypeMap) || len(v.Array) != 2*len(fields) {
		return false
	}
	for i, k := range fields {
		if !v.Array[2*i].IsBulkBytes() || string(v.Array[2*i].Value) != k {
			return false
		}
	}
	return true
}
func functionNameLess(a, b *redis.Resp) int { return bytes.Compare(a.Array[1].Value, b.Array[1].Value) }
func functionNull(v *redis.Resp) bool {
	return v.Type == redis.TypeNull || v.IsBulkBytes() && v.Value == nil
}

func sortFunctionList(v *redis.Resp) bool {
	if !v.IsArray() || v.Array == nil {
		return false
	}
	for _, lib := range v.Array {
		if !functionFields(lib, "library_name", "engine", "functions") || !lib.Array[1].IsBulkBytes() || !lib.Array[3].IsBulkBytes() || !lib.Array[5].IsArray() {
			return false
		}
		functions := lib.Array[5].Array
		for _, fn := range functions {
			if !functionFields(fn, "name", "description", "flags") || !fn.Array[1].IsBulkBytes() || (!fn.Array[3].IsBulkBytes() && !functionNull(fn.Array[3])) {
				return false
			}
			flags := fn.Array[5]
			if !flags.IsArray() && flags.Type != redis.TypeSet {
				return false
			}
			for _, flag := range flags.Array {
				if !flag.IsString() {
					return false
				}
			}
			slices.SortFunc(flags.Array, func(a, b *redis.Resp) int { return bytes.Compare(a.Value, b.Value) })
		}
		slices.SortFunc(functions, functionNameLess)
	}
	slices.SortFunc(v.Array, functionNameLess)
	return true
}

func cleanFunctionStats(v *redis.Resp) (int64, bool) {
	if !functionFields(v, "running_script", "engines") {
		return -1, false
	}
	engines := v.Array[3]
	if (!engines.IsArray() && engines.Type != redis.TypeMap) || len(engines.Array)%2 != 0 {
		return -1, false
	}
	type pair struct{ name, stats *redis.Resp }
	pairs := make([]pair, 0, len(engines.Array)/2)
	for i := 0; i < len(engines.Array); i += 2 {
		name, data := engines.Array[i], engines.Array[i+1]
		if !name.IsBulkBytes() || !functionFields(data, "libraries_count", "functions_count") || !data.Array[1].IsInt() || !data.Array[3].IsInt() {
			return -1, false
		}
		pairs = append(pairs, pair{name, data})
	}
	slices.SortFunc(pairs, func(a, b pair) int { return bytes.Compare(a.name.Value, b.name.Value) })
	for i, item := range pairs {
		engines.Array[2*i], engines.Array[2*i+1] = item.name, item.stats
	}
	active := v.Array[1]
	if functionNull(active) {
		return -1, true
	}
	if !functionFields(active, "name", "command", "duration_ms") || !active.Array[1].IsBulkBytes() || !active.Array[3].IsArray() || !active.Array[5].IsInt() {
		return -1, false
	}
	// 主库原始回复中包含另一个客户端的键和值。保留字段形态但不暴露 argv。
	active.Array[3] = redis.NewArray([]*redis.Resp{})
	duration, e := redis.Btoi64(active.Array[5].Value)
	return duration, e == nil && duration >= 0
}
