// Copyright 2016 CodisLabs. All Rights Reserved.
// Licensed under the MIT (MIT-LICENSE.txt) license.

package proxy

import (
	"fmt"
	"strconv"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

// 会话已在 Request 上绑定身份、DB 和读策略。路由阶段只按原始参数位置工作，
// fields 是每项的字段数，MSET 为 2。MGET 有缓存命中时只处理未命中的下标。
func (d *Router) resolveMultiKey(r *Request, fields int, missed []int) *multiKeyPlan {
	if !d.multikeyAggregateEnabled() {
		return nil
	}
	n := (len(r.Multi) - 1) / fields
	if missed != nil {
		n = len(missed)
	}
	if n == 0 {
		return nil
	}
	plan := newMultiKeyPlan(d, r.Seed16())
	for j := range n {
		i := j
		if missed != nil {
			i = missed[j]
		}
		plan.add(i, r, r.Multi[1+i*fields].Value)
		if len(plan.failed) != 0 {
			// 尚未发送任何命令。先释放所有试探引用，再允许逐键回退。
			plan.release()
			return nil
		}
	}
	if r.cost != nil && len(r.Multi) > fields+1 {
		r.cost.plan(costAggregate, len(plan.groups))
	}
	return plan
}

// 只有一个目标且无需回填时，原命令直接接管全部 slot 引用，直到后端完成。
func (p *multiKeyPlan) forwardParent(r *Request) {
	g := p.groups[0]
	r.aggFences = g.fences[1:]
	r.SlotStripe = g.fences[0]
	g.fences = nil
	g.read.commit(r)
	g.bc.PushBack(r)
	r.mirrorRouted = true
}

func (p *multiKeyPlan) forwardGroups(r *Request, fields int) ([]Request, error) {
	sub := r.MakeSubRequest(len(p.groups))
	if err := p.dispatch(sub, func(dst *Request, idx []int) {
		dst.Multi = make([]*redis.Resp, 1, 1+fields*len(idx))
		dst.Multi[0] = r.Multi[0]
		for _, i := range idx {
			start := 1 + i*fields
			dst.Multi = append(dst.Multi, r.Multi[start:start+fields]...)
		}
	}); err != nil {
		return nil, err
	}
	r.mirrorRouted = true
	return sub, nil
}

func (d *Router) dispatchMGet(r *Request) error {
	n := len(r.Multi) - 1
	switch n {
	case 0:
		r.Resp = redis.NewErrorf("ERR wrong number of arguments for 'MGET' command")
		return nil
	case 1:
		return d.dispatch(r)
	}
	if plan := d.resolveMultiKey(r, 1, nil); plan != nil {
		return plan.fetch(r, nil, nil, true)
	}
	return d.forwardSplit(r, n, 1)
}

func (plan *multiKeyPlan) fetch(r *Request, values []*redis.Resp, tokens []hotKeyCacheToken, allowParent bool) error {
	if allowParent && len(plan.groups) == 1 {
		plan.forwardParent(r)
		return nil
	}
	if values == nil {
		values = make([]*redis.Resp, len(r.Multi)-1)
	}
	sub, err := plan.forwardGroups(r, 1)
	if err != nil {
		return err
	}
	r.Coalesce = func() error {
		for k, g := range plan.groups {
			res := &sub[k]
			if err := res.Err; err != nil {
				return err
			}
			resp := res.Resp
			switch {
			case resp == nil:
				return ErrRespIsRequired
			case resp.IsError():
				// 聚合后的 MGET 仍返回原始后端错误。
				r.Resp = resp
				return nil
			case !resp.IsArray() || len(resp.Array) != len(g.idx):
				return fmt.Errorf("bad mget resp: %s array.len = %d", resp.Type, len(resp.Array))
			}
			for j, i := range g.idx {
				values[i] = resp.Array[j]
				if tokens != nil {
					plan.d.hotKeyCacheStore(tokens[i], resp.Array[j])
				}
			}
		}
		r.Resp = redis.NewArray(values)
		return nil
	}
	return nil
}

func (d *Router) dispatchCount(r *Request) error {
	n := len(r.Multi) - 1
	switch n {
	case 0:
		r.Resp = redis.NewErrorf("ERR wrong number of arguments for '%s' command", r.OpStr)
		return nil
	case 1:
		return d.dispatch(r)
	}
	plan := d.resolveMultiKey(r, 1, nil)
	if plan == nil {
		return d.forwardSplit(r, n, 1)
	}
	if len(plan.groups) == 1 {
		plan.forwardParent(r)
		return nil
	}
	sub, err := plan.forwardGroups(r, 1)
	if err != nil {
		return err
	}
	name := r.OpStr
	if name == "EXISTS" {
		name = "exists"
	}
	r.Coalesce = func() error {
		var n int64
		for i := range sub {
			res := &sub[i]
			if err := res.Err; err != nil {
				return err
			}
			resp := res.Resp
			switch {
			case resp == nil:
				return ErrRespIsRequired
			case resp.IsError():
				r.Resp = resp
				return nil
			case !resp.IsInt():
				return fmt.Errorf("bad %s resp: %s value.len = %d", name, resp.Type, len(resp.Value))
			}
			v, err := redis.Btoi64(resp.Value)
			if err != nil {
				return fmt.Errorf("bad %s resp: %s value = %q", name, resp.Type, resp.Value)
			}
			n += v
		}
		r.Resp = redis.NewInt(strconv.AppendInt(nil, n, 10))
		return nil
	}
	return nil
}

func (d *Router) dispatchMSet(r *Request) error {
	n := len(r.Multi) - 1
	switch {
	case n == 0 || n%2 != 0:
		r.Resp = redis.NewErrorf("ERR wrong number of arguments for 'MSET' command")
		return nil
	case n == 2:
		return d.dispatch(r)
	}
	plan := d.resolveMultiKey(r, 2, nil)
	if plan == nil {
		return d.forwardSplit(r, n/2, 2)
	}
	if len(plan.groups) == 1 {
		plan.forwardParent(r)
		return nil
	}
	sub, err := plan.forwardGroups(r, 2)
	if err != nil {
		return err
	}
	r.Coalesce = func() error {
		var last *redis.Resp
		for i := range sub {
			res := &sub[i]
			if err := res.Err; err != nil {
				return err
			}
			resp := res.Resp
			switch {
			case resp == nil:
				return ErrRespIsRequired
			case resp.IsError():
				r.Resp = resp
				return nil
			case resp.IsString():
				last = resp
			default:
				return fmt.Errorf("bad mset resp: %s value.len = %d", resp.Type, len(resp.Value))
			}
		}
		r.Resp = last
		return nil
	}
	return nil
}

// 未合并的 MGET、MSET、DEL、UNLINK 和 EXISTS 仍逐键发出原命令。
// 参数指针一次性分配，各子切片限制容量，追加参数不会覆盖相邻请求。
func (d *Router) dispatchSplit(r *Request, n, fields int) ([]Request, error) {
	sub := r.MakeSubRequest(n)
	width := fields + 1
	argv := make([]*redis.Resp, n*width)
	prepare := func(i int) {
		start, end := i*width, (i+1)*width
		a := argv[start:end:end]
		a[0] = r.Multi[0]
		copy(a[1:], r.Multi[1+i*fields:1+(i+1)*fields])
		sub[i].Multi = a
	}
	// 独享连接须在首次写之前核对整批路由。共享队列可以边准备边发送。
	if (r.writes != nil || r.tracking != nil) && !d.multikeyAggregateEnabled() {
		for i := range sub {
			prepare(i)
		}
		if d.pipelineSplit(r, sub) {
			return sub, nil
		}
	}
	for i := range sub {
		if sub[i].Multi == nil {
			prepare(i)
		}
		if err := d.dispatchByHashKey(&sub[i], sub[i].Multi[1].Value); err != nil {
			return nil, err
		}
	}
	return sub, nil
}
