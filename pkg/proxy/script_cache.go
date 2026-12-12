package proxy

import (
	"crypto/sha1"
	"encoding/hex"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

func (d *Router) scriptCache(r *Request) *redis.Resp {
	a := r.Multi
	if len(a) < 3 {
		return redis.NewErrorf("ERR wrong number of arguments for 'SCRIPT' command")
	}
	load := streamTokenEqual(a[1].Value, "LOAD")
	switch {
	case load:
		if !d.config.ScriptLoadEnabled {
			return redis.NewErrorf("ERR SCRIPT LOAD is disabled")
		}
		if len(a) != 3 || len(a[2].Value) > 1<<20 {
			return redis.NewErrorf("ERR SCRIPT LOAD requires one script of at most 1 MiB")
		}
	case streamTokenEqual(a[1].Value, "EXISTS"):
		if len(a)-2 > 256 {
			return redis.NewErrorf("ERR too many script digests")
		}
		for _, v := range a[2:] {
			if len(v.Value) > 64 {
				return redis.NewErrorf("ERR script digest too long")
			}
		}
	default:
		return redis.NewErrorf("ERR unsupported SCRIPT subcommand")
	}
	if !d.beginGlobal() {
		return redis.NewErrorf("BUSY global query limit reached")
	}
	defer d.globalActive.Add(-1)
	p, e := d.planPrimaries()
	if e != nil {
		return e
	}
	if load {
		return p.loadScript(d, r)
	}
	return p.checkScripts(d, r)
}

func (p *primaryPlan) loadScript(d *Router, r *Request) *redis.Resp {
	script := r.Multi[2].Value
	if len(script) > (32<<20)/len(p.nodes) {
		return redis.NewErrorf("ERR SCRIPT LOAD exceeds fanout limit")
	}
	// 用户权限在执行时仍由各主库校验。额外预检可防止已知的权限差异导致部分加载。
	if r.ACLIdentity != nil {
		if e := p.each(d, r, func(_ int, q *primaryQuery) *redis.Resp { return q.authorize(r.Multi) }); e != nil {
			return e
		}
	}
	sum := sha1.Sum(script)
	digest := hex.EncodeToString(sum[:])
	e := p.each(d, r, func(_ int, q *primaryQuery) *redis.Resp {
		v, err := q.execute([][]*redis.Resp{r.Multi}, FlagWrite)
		if err != nil {
			return err
		}
		if !v[0].IsBulkBytes() || string(v[0].Value) != digest {
			return redis.NewErrorf("ERR SCRIPT LOAD digest mismatch")
		}
		return nil
	})
	if e != nil {
		// 脚本缓存只有逐节点语义，失败后禁止用全库 FLUSH 回滚或隐式重试。
		return redis.NewErrorf("ERR SCRIPT LOAD incomplete or unconfirmed, check SCRIPT EXISTS on stable primaries")
	}
	return bulkReply(digest)
}

func (p *primaryPlan) checkScripts(d *Router, r *Request) *redis.Resp {
	count := len(r.Multi) - 2
	present := make([][]bool, len(p.nodes))
	e := p.each(d, r, func(i int, q *primaryQuery) *redis.Resp {
		v := q.call(r.Multi)
		if v.IsError() {
			return v
		}
		if !v.IsArray() || len(v.Array) != count {
			return redis.NewErrorf("ERR invalid SCRIPT EXISTS reply")
		}
		present[i] = make([]bool, count)
		for j, x := range v.Array {
			if !x.IsInt() || len(x.Value) != 1 || x.Value[0] != '0' && x.Value[0] != '1' {
				return redis.NewErrorf("ERR invalid SCRIPT EXISTS result")
			}
			present[i][j] = x.Value[0] == '1'
		}
		return nil
	})
	if e != nil {
		return e
	}
	out := make([]*redis.Resp, count)
	for j := range count {
		found := int64(1)
		for i := range present {
			if !present[i][j] {
				found = 0
				break
			}
		}
		out[j] = intReply(found)
	}
	return redis.NewArray(out)
}
