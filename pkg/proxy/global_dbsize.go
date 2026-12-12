package proxy

import (
	"math"
	"strconv"

	"github.com/CodisLabs/codis/pkg/proxy/redis"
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
		return err
	}
	var sum int64
	for _, n := range totals {
		if math.MaxInt64-sum < n {
			return redis.NewErrorf("ERR DBSIZE overflow")
		}
		sum += n
	}
	return redis.NewInt(strconv.AppendInt(nil, sum, 10))
}

// 只计算本主库所拥有的槽。跳过迁移后尚未清理的异地键，拒绝同一回复中的重复槽。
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
