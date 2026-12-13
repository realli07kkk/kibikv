package proxy

import (
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

func proxyTime(r *Request) *redis.Resp {
	if len(r.Multi) != 1 {
		return redis.NewErrorf("ERR wrong number of arguments for 'time' command")
	}
	now := time.Now()
	return redis.NewArray(queryArgs(strconv.FormatInt(now.Unix(), 10), strconv.Itoa(now.Nanosecond()/1000)))
}

func (s *Session) objectOrMemory(r *Request, d *Router) error {
	a := r.Multi
	object := r.OpStr == "OBJECT"
	if !object && (!d.config.MemoryExtensionsEnabled || len(a) >= 2 && streamTokenEqual(a[1].Value, "USAGE")) {
		return s.handleChecked(r, d, checkedCommands[r.OpStr])
	}
	if len(a) == 2 && streamTokenEqual(a[1].Value, "HELP") {
		if err := d.aclDryRunLocal(r); err != nil || r.Resp != nil {
			return err
		}
		if object {
			r.Resp = redis.NewArray(queryArgs("ENCODING <key>", "REFCOUNT <key>", "IDLETIME <key>", "FREQ <key>"))
		} else {
			r.Resp = redis.NewArray(queryArgs("USAGE <key> [SAMPLES <count>]", "STATS [primary-addr]", "DOCTOR <primary-addr>"))
		}
		return nil
	}
	if object {
		return s.handleChecked(r, d, checkedCommands[r.OpStr])
	}
	r.Resp = s.runGlobalQuery(r, d.memoryReport)
	return nil
}

func (d *Router) memoryReport(r *Request) *redis.Resp {
	a := r.Multi
	if len(a) < 2 || len(a) > 3 || !(streamTokenEqual(a[1].Value, "STATS") || len(a) == 3 && streamTokenEqual(a[1].Value, "DOCTOR")) {
		return redis.NewErrorf("ERR unsupported MEMORY arguments")
	}
	if !d.beginGlobal() {
		return redis.NewErrorf("BUSY global query limit reached")
	}
	defer d.globalActive.Add(-1)
	p, e := d.planPrimaries()
	if e != nil {
		return e
	}
	if len(a) == 3 {
		for _, node := range p.nodes {
			if node.address != string(a[2].Value) {
				continue
			}
			q, e := d.primaryQuery(r, node.slot, p.version)
			if e != nil {
				return e
			}
			defer q.release()
			values, fail := q.executeProtocol([][]*redis.Resp{a[:2]}, FlagMasterOnly, r.resp3)
			if fail != nil {
				return fail
			}
			v := values[0]
			if !d.queryCurrent(r, p.version) {
				return topologyRetry()
			}
			if mirrorRespSize(v) > 512<<10 {
				return redis.NewErrorf("ERR oversized MEMORY reply")
			}
			return v
		}
		return redis.NewErrorf("ERR unknown primary")
	}
	samples := make([]memorySample, len(p.nodes))
	if e := p.each(d, r, func(i int, q *primaryQuery) *redis.Resp {
		v := q.call(a)
		if v.IsError() {
			return v
		}
		if !samples[i].parse(v) {
			return redis.NewErrorf("ERR invalid MEMORY STATS reply")
		}
		return nil
	}); e != nil {
		return e
	}
	return sumMemory(samples)
}

// 只对可加的整数求和，峰值、碎片率和百分比仅在直查主库时提供。
var memoryFields = [...]string{
	"total.allocated", "startup.allocated", "replication.backlog", "clients.normal",
	"clients.slaves", "aof.buffer", "overhead.total", "keys.count", "dataset.bytes",
}

type memorySample [len(memoryFields)]int64

func (m *memorySample) parse(r *redis.Resp) bool {
	if !r.IsArray() || len(r.Array)%2 != 0 || mirrorRespSize(r) > 512<<10 {
		return false
	}
	var seen [len(memoryFields)]bool
	for i := 0; i < len(r.Array); i += 2 {
		k, v := r.Array[i], r.Array[i+1]
		if !k.IsBulkBytes() {
			return false
		}
		index := slices.Index(memoryFields[:], string(k.Value))
		if index < 0 {
			continue
		}
		if seen[index] || !v.IsInt() {
			return false
		}
		n, ok := decimalUint(v.Value)
		if !ok || n > math.MaxInt64 {
			return false
		}
		m[index] = int64(n)
		seen[index] = true
	}
	return !slices.Contains(seen[:], false)
}

func intReply(n int64) *redis.Resp { return redis.NewInt(strconv.AppendInt(nil, n, 10)) }
func sumMemory(samples []memorySample) *redis.Resp {
	var totals memorySample
	for _, m := range samples {
		for i, n := range m {
			if math.MaxInt64-totals[i] < n {
				return redis.NewErrorf("ERR MEMORY STATS overflow")
			}
			totals[i] += n
		}
	}
	out := []*redis.Resp{redis.NewBulkBytes([]byte("primary.count")), intReply(int64(len(samples)))}
	for i, name := range memoryFields {
		out = append(out, redis.NewBulkBytes([]byte(name)), intReply(totals[i]))
	}
	var avg int64
	if count := totals[slices.Index(memoryFields[:], "keys.count")]; count != 0 {
		avg = totals[slices.Index(memoryFields[:], "dataset.bytes")] / count
	}
	return redis.NewArray(append(out, redis.NewBulkBytes([]byte("keys.bytes-per-key")), intReply(avg)))
}
