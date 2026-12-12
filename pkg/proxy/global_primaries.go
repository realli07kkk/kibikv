package proxy

import (
	"sync"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

// 按首个槽的顺序去重，避免同一主库因持有多个槽被重复读取。
type primaryTarget struct {
	slot    int
	address string
}
type primaryPlan struct {
	version uint64
	nodes   []primaryTarget
	owner   [MaxSlotNum]int
}

func (d *Router) planPrimaries() (*primaryPlan, *redis.Resp) {
	version, ok := d.stableVersion()
	if !ok {
		return nil, topologyRetry()
	}
	p := &primaryPlan{version: version}
	seen := make(map[string]int)
	groups := make(map[int]string)
	for id := range d.slots {
		st := d.slots[id].state.Load()
		if st.locked || st.migrateBC != nil || st.backendBC == nil {
			return nil, topologyRetry()
		}
		addr := st.backendBC.Addr()
		if st.backendID > 0 {
			if other, ok := groups[st.backendID]; ok && addr != other {
				return nil, topologyRetry()
			}
			groups[st.backendID] = addr
		}
		i, ok := seen[addr]
		if !ok {
			i = len(p.nodes)
			seen[addr] = i
			p.nodes = append(p.nodes, primaryTarget{id, addr})
		}
		p.owner[id] = i
	}
	if version != d.topoVersion.Load() {
		return nil, topologyRetry()
	}
	return p, nil
}

// 每次全局操作最多并发访问八个主库，等待已发请求全部结束后再决定是否返回结果。
// fn 只能写入自己的索引或并发安全的累加器。
func (p *primaryPlan) each(d *Router, r *Request, fn func(int, *primaryQuery) *redis.Resp) *redis.Resp {
	var wg sync.WaitGroup
	errs := make([]*redis.Resp, len(p.nodes))
	workers := min(8, len(p.nodes))
	read := func(i int) *redis.Resp {
		q, e := d.primaryQuery(r, p.nodes[i].slot, p.version)
		if e != nil {
			return e
		}
		defer q.release()
		return fn(i, q)
	}
	for worker := range workers {
		wg.Go(func() {
			for i := worker; i < len(p.nodes); i += workers {
				if errs[i] = read(i); errs[i] != nil {
					return
				}
			}
		})
	}
	wg.Wait()
	if !d.queryCurrent(r, p.version) {
		return topologyRetry()
	}
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}
