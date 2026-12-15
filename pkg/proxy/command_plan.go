package proxy

import (
	"sync"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

// 只为需要解析动态布局的命令借用计划。GET、SET 和原始帧没有额外对象。
// 计划由一个前端请求持有，所有键均借用其 AST。回收前清空，不能跨请求保留证据或参数。
type commandPlan struct {
	waitingPlan
	valid bool
	err   *redis.Resp
}

var commandPlans = sync.Pool{New: func() any { return new(commandPlan) }}

func (r *Request) commandPlan() *commandPlan {
	if a := r.alloc; a != nil {
		if a.plan == nil {
			a.plan = commandPlans.Get().(*commandPlan)
			a.plan.parse(r)
		}
		return a.plan
	}
	p := new(commandPlan)
	p.parse(r)
	return p
}

func (p *commandPlan) parse(r *Request) {
	op, a := r.OpStr, r.Multi
	switch op {
	case "EXEC":
		p.keys, p.valid = execConditions(a)
		return
	case "BLMOVE", "BLMPOP", "BLPOP", "BRPOP", "BRPOPLPUSH", "BZMPOP", "BZPOPMAX", "BZPOPMIN", "XREAD", "XREADGROUP":
		p.waitingPlan, p.err = parseWaiting(op, a)
	case "RENAME", "RENAMENX", "MSETNX", "MSETEX", "SLOTSRESTORE", "BITOP", "RESTORE":
		p.keys, p.valid = guardedWriteKeys(op, a)
		return
	default:
		if spec, ok := checkedCommands[op]; ok {
			k, e := spec.resolve(op, a)
			p.keys, p.err = k.policyKeys(), e
		} else if isStreamCommand(op) {
			route, e := resolveStreamRoute(a, op)
			p.keys, p.err = requestKeys{stream: route.keys, n: len(route.keys)}, e
		} else {
			return
		}
	}
	p.valid = p.err == nil
}

func (p *commandPlan) checked() checkedKeys { return checkedKeys{args: p.keys.args, dest: p.keys.dest} }

func (r *Request) mayBlock() bool {
	switch r.OpStr {
	case "XREAD", "XREADGROUP":
		p := r.commandPlan()
		return p.valid && p.block
	default:
		return mayWait(r.OpStr, r.Multi)
	}
}

func (r *Request) streamRoute() (streamRoute, *redis.Resp) {
	p := r.commandPlan()
	if p.err != nil {
		return streamRoute{}, p.err
	}
	if r.OpStr == "XREAD" || r.OpStr == "XREADGROUP" {
		return streamReadRoute(r.OpStr, p.waitingPlan)
	}
	if p.keys.n == 0 {
		return streamRoute{}, redis.NewErrorf("ERR missing Stream key")
	}
	return streamRoute{hashKey: p.keys.at(0), keys: p.keys.stream}, nil
}
