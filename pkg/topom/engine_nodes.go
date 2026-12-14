package topom

import (
	stdcontext "context"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/utils/redis"
)

// 管理请求用 Group 和组内序号定位，地址、角色仅由本次拓扑快照决定。
type engineNode struct {
	Group   int    `json:"group"`
	Index   int    `json:"index"`
	Address string `json:"address"`
	Role    string `json:"role"`
}

func engineNodes(snap *topoSnapshot) []engineNode {
	var nodes []engineNode
	for _, gid := range slices.Sorted(maps.Keys(snap.group)) {
		g := snap.group[gid]
		if g == nil {
			continue
		}
		for i, server := range g.Servers {
			if server == nil || server.Addr == "" {
				continue
			}
			role := "replica"
			if i == 0 {
				role = "primary"
			}
			nodes = append(nodes, engineNode{gid, i, server.Addr, role})
		}
	}
	return nodes
}

func (s *Topom) openEngineNode(ctx stdcontext.Context, n engineNode) (*redis.Client, map[string]string, string) {
	c, e := s.engineClient(ctx, n.Address, 3*time.Second)
	if e != nil {
		return nil, nil, diagnosticFailure(e)
	}
	info, e := c.Info()
	if e != nil {
		c.Close()
		return nil, nil, diagnosticFailure(e)
	}
	replica := info["role"] == "slave" || info["role"] == "replica"
	if info["server_name"] != "valkey" || info["run_id"] == "" || info["loading"] != "0" ||
		n.Index == 0 && !capacityPrimary(info) || n.Index != 0 && !replica {
		c.Close()
		return nil, nil, "role_mismatch"
	}
	return c, info, "ok"
}

// 等待所有已开始的回调退出，超时后不派发新节点。每个下标只由一个工作协程处理。
func engineParallel(ctx stdcontext.Context, count, parallelism int, fn func(int)) {
	var wg sync.WaitGroup
	jobs := make(chan int, count)
	for i := range count {
		jobs <- i
	}
	close(jobs)
	for range min(count, parallelism) {
		wg.Go(func() {
			for i := range jobs {
				if ctx.Err() != nil {
					return
				}
				fn(i)
			}
		})
	}
	wg.Wait()
}

// 由各模块独立串行化，先将明确的目标和回滚依据写入同一个协调器记录。
// 写结果未知时只允许读回完全一致的版本继续下发。
func (s *Topom) saveEngineVersion(h *models.PolicyHistory, topology string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, e := s.newContext(); e != nil {
		return e
	}
	if topologyDigest(s.topo.Load()) != topology {
		return fmt.Errorf("topology changed, refresh first")
	}
	if b, e := s.store.SavePolicy(h); e != nil && (b == nil || s.confirmTarget(s.store.PolicyPath(h.Kind), b, e) != nil) {
		return fmt.Errorf("engine revision not confirmed, refresh first")
	}
	return nil
}
