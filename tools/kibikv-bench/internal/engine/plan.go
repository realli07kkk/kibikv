package engine

import (
	"context"
	"fmt"

	"github.com/realli07kkk/kibikv/tools/kibikv-bench/internal/keyspace"
)

// DirectConfig 在计时前按真实 slot 表给键编号分组。一个连接始终只访问一个主库，
// 预热和测量共享只读索引，避免在请求路径按分片反复抽签、重算 CRC32。
func DirectConfig(ctx context.Context, base Config, sm keyspace.ShardMap) (Config, error) {
	cfg := base.WithDefaults()
	backend := cfg.BackendOptions()
	cfg.Username, cfg.Password, cfg.TLS = backend.Username, backend.Password, backend.TLS
	cfg.ShardMap = sm
	cfg.Targets = make([]string, len(sm.Shards))
	for i, shard := range sm.Shards {
		cfg.Targets[i] = shard.Target
	}
	cfg.Masters = cfg.Targets
	if len(sm.Shards) < 2 {
		return cfg, nil
	}
	cfg.directKeys = make([][]uint64, len(sm.Shards))
	for i, count := range sm.SlotsPer {
		cfg.directKeys[i] = make([]uint64, 0, cfg.Keyspace*uint64(count)/keyspace.MaxSlotNum+64)
	}
	var buf [64]byte
	for id := uint64(0); id < cfg.Keyspace; id++ {
		if id%4096 == 0 && ctx.Err() != nil {
			return cfg, ctx.Err()
		}
		s := keyspace.Slot(keyspace.FormatKey(buf[:0], cfg.KeyPrefix, id))
		i := sm.SlotToShard[s]
		cfg.directKeys[i] = append(cfg.directKeys[i], id)
	}
	for i, ids := range cfg.directKeys {
		if len(ids) == 0 {
			return cfg, fmt.Errorf("no generated key belongs to %s, check --keyspace and --key-prefix", sm.Shards[i].Label)
		}
	}
	return cfg, nil
}

// SingleShard 使用同一个全局键空间的子集，顺序压测也不向无关 slot 写入。
func (c Config) SingleShard(i int) Config {
	if len(c.directKeys) == 0 {
		return c
	}
	c.directKeys = c.directKeys[i : i+1]
	c.Keyspace = uint64(len(c.directKeys[0]))
	c.Targets = c.Targets[i : i+1]
	c.Masters = c.Targets
	c.ShardMap.Shards = c.ShardMap.Shards[i : i+1]
	c.ShardMap.SlotsPer = c.ShardMap.SlotsPer[i : i+1]
	for slot, owner := range c.ShardMap.SlotToShard {
		if owner == i {
			c.ShardMap.SlotToShard[slot] = 0
		} else {
			c.ShardMap.SlotToShard[slot] = -1
		}
	}
	return c
}

func (c *Config) keyID(target int, index uint64) uint64 {
	if len(c.directKeys) > 0 {
		return c.directKeys[target][index]
	}
	return index
}

type connectionPlan struct {
	target   int
	requests uint64
}

// 固定请求数预先分给每个目标，再分给各连接。避免快节点抢完共享预算，或
// 仅第一个连接拿到最后一小批请求。按时长压测时仍由每个连接独立跑满。
func (c *Config) planConnections() ([]connectionPlan, error) {
	n := len(c.Targets)
	total := c.Workers * c.ConnsPerWorker
	if n == 0 {
		return nil, fmt.Errorf("at least one target address is required")
	}
	if total < n || (c.Requests > 0 && c.Requests < uint64(n)) {
		return nil, fmt.Errorf("%d targets require at least %d connections and requests (workers × conns=%d, requests=%d)", n, n, total, c.Requests)
	}
	counts := make([]int, n)
	weights := make([]int, n)
	for i := range counts {
		counts[i] = 1
		weights[i] = 1
		if len(c.directKeys) > 0 {
			weights[i] = len(c.directKeys[i])
		}
	}
	// 先保证小分片有连接，再按键数分配剩余并发。
	for next := n; next < total; next++ {
		best := 0
		for i := 1; i < n; i++ {
			if weights[i]*(2*counts[best]+1) > weights[best]*(2*counts[i]+1) {
				best = i
			}
		}
		counts[best]++
	}
	plans := make([]connectionPlan, 0, total)
	var cumulative, totalWeight uint64
	for _, w := range weights {
		totalWeight += uint64(w)
	}
	var allocated uint64
	for i, count := range counts {
		var budget uint64
		if c.Requests > 0 {
			cumulative += uint64(weights[i])
			remaining := c.Requests - uint64(n)
			end := remaining/totalWeight*cumulative + remaining%totalWeight*cumulative/totalWeight
			budget = 1 + end - allocated
			allocated = end
		}
		for j := 0; j < count; j++ {
			req := budget / uint64(count)
			if uint64(j) < budget%uint64(count) {
				req++
			}
			plans = append(plans, connectionPlan{target: i, requests: req})
		}
	}
	return plans, nil
}
