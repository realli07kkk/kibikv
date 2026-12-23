package proxy

import (
	"math"
	"math/rand/v2"
	"strconv"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

func (d *Router) globalDBSize(r *Request) *redis.Resp {
	if len(r.Multi) != 1 {
		return redis.NewErrorf("ERR wrong number of arguments for 'dbsize' command")
	}
	if !d.beginGlobal() {
		return redis.NewErrorf("BUSY global query limit reached")
	}
	defer d.globalActive.Add(-1)
	plan, e := d.planPrimaries()
	if e != nil {
		return e
	}
	_, sum, e := plan.ownedSizes(d, r)
	if e != nil {
		return e
	}
	return redis.NewInt(strconv.AppendInt(nil, sum, 10))
}

func (plan *primaryPlan) ownedSizes(d *Router, r *Request) ([]int64, int64, *redis.Resp) {
	totals := make([]int64, len(plan.nodes))
	args := queryArgs("SLOTSINFO")
	if err := plan.each(d, r, func(i int, q *primaryQuery) *redis.Resp {
		if err := q.authorize(r.Multi); err != nil {
			return err
		}
		v := q.call(args)
		if v.IsError() {
			return v
		}
		n, ok := plan.ownedSize(i, v)
		if !ok {
			return redis.NewErrorf("ERR invalid SLOTSINFO reply or size overflow")
		}
		totals[i] = n
		return nil
	}); err != nil {
		return nil, 0, err
	}
	var sum int64
	for _, n := range totals {
		if math.MaxInt64-sum < n {
			return nil, 0, redis.NewErrorf("ERR %s overflow", r.OpStr)
		}
		sum += n
	}
	return totals, sum, nil
}

// 只计算本主库所拥有的 slot。跳过迁移后尚未清理的异地键，拒绝同一回复中的重复 slot。
func (p *primaryPlan) ownedSize(owner int, v *redis.Resp) (int64, bool) {
	if !v.IsArray() || v.Array == nil || len(v.Array) > MaxSlotNum {
		return 0, false
	}
	var seen [MaxSlotNum]bool
	var sum int64
	for _, row := range v.Array {
		if !row.IsArray() || len(row.Array) != 2 || !row.Array[0].IsInt() || !row.Array[1].IsInt() {
			return 0, false
		}
		id, ok := decimalUint(row.Array[0].Value)
		count, valid := decimalUint(row.Array[1].Value)
		if !ok || id >= MaxSlotNum || seen[id] || !valid || count > math.MaxInt64 {
			return 0, false
		}
		seen[id] = true
		if p.owner[id] != owner {
			continue
		}
		if math.MaxInt64-sum < int64(count) {
			return 0, false
		}
		sum += int64(count)
	}
	return sum, true
}

func (d *Router) globalRandomKey(r *Request) *redis.Resp {
	if len(r.Multi) != 1 {
		return redis.NewErrorf("ERR wrong number of arguments for 'randomkey' command")
	}
	if !d.beginGlobal() {
		return redis.NewErrorf("BUSY global query limit reached")
	}
	defer d.globalActive.Add(-1)
	p, e := d.planPrimaries()
	if e != nil {
		return e
	}
	totals, sum, e := p.ownedSizes(d, r)
	if e != nil {
		return e
	}
	if sum == 0 {
		return redis.NewBulkBytes(nil)
	}
	// 先按归属 slot 的键数加权，再由主库采样。不能把非归属的物理残留键返回给客户端。
	ticket := rand.Int64N(sum)
	for i, n := range totals {
		if ticket >= n {
			ticket -= n
			continue
		}
		q, e := d.primaryQuery(r, p.nodes[i].slot, p.version)
		if e != nil {
			return e
		}
		defer q.release()
		for range 4 {
			v := q.call(r.Multi)
			if v.IsError() {
				return v
			}
			if !v.IsBulkBytes() || len(v.Value) > 4<<20 {
				return redis.NewErrorf("ERR invalid or oversized RANDOMKEY reply")
			}
			if v.Value == nil || p.owner[Hash(v.Value)%MaxSlotNum] != i {
				continue
			}
			if e := q.authorize([]*redis.Resp{redis.NewBulkBytes([]byte("TYPE")), v}); e != nil {
				return redis.NewErrorf("NOPERM sampled key not accessible")
			}
			if !d.queryCurrent(r, p.version) {
				return topologyRetry()
			}
			return v
		}
		break
	}
	return redis.NewErrorf("TRYAGAIN no owned key sampled")
}
