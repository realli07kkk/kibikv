package engine

import (
	"context"
	"fmt"
	"sync"

	"github.com/realli07kkk/kibikv/tools/kibikv-bench/internal/keyspace"
	"github.com/realli07kkk/kibikv/tools/kibikv-bench/internal/resp"
)

// 预填充复用直连索引，同一条连接顺序写完一段编号，连接数不再按
// worker 数乘分片数增长。经代理写时将全局编号分段，交给不同入口。
type fillRange struct {
	target     int
	start, end uint64
	written    uint64
	err        error
}

func (cfg *Config) populate(ctx context.Context, rep *PrepopulateReport) error {
	workers := min(cfg.Workers, 16, int(cfg.Keyspace))
	var jobs []fillRange
	add := func(size uint64, parts int, target int) {
		for j := 0; j < parts; j++ {
			start := uint64(j) * size / uint64(parts)
			end := uint64(j+1) * size / uint64(parts)
			if start == end {
				continue
			}
			idx := target
			if idx < 0 {
				idx = j % len(cfg.Targets)
			}
			jobs = append(jobs, fillRange{target: idx, start: start, end: end})
		}
	}
	if len(cfg.directKeys) == 0 {
		add(cfg.Keyspace, workers, -1)
	} else {
		for i, ids := range cfg.directKeys {
			parts := (uint64(workers)*uint64(len(ids)) + cfg.Keyspace - 1) / cfg.Keyspace
			add(uint64(len(ids)), int(parts), i)
		}
	}
	pool := keyspace.NewValuePool(cfg.ValueSize, cfg.ValueMode)
	queue := make(chan *fillRange, len(jobs))
	for i := range jobs {
		queue <- &jobs[i]
	}
	close(queue)
	var wg sync.WaitGroup
	for range min(workers, len(jobs)) {
		wg.Go(func() {
			for j := range queue {
				if ctx.Err() != nil {
					return
				}
				j.err = cfg.fill(ctx, j, pool)
			}
		})
	}
	wg.Wait()
	var first error
	for _, j := range jobs {
		rep.KeysWritten += j.written
		if j.err != nil {
			rep.Errors++
			rep.ErrorTypes[string(resp.KindOf(j.err))]++
			if first == nil {
				first = fmt.Errorf("writing %s: %w", cfg.Targets[j.target], j.err)
			}
		}
	}
	if first != nil {
		return first
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if rep.KeysWritten != cfg.Keyspace {
		return fmt.Errorf("wrote %d of %d keys", rep.KeysWritten, cfg.Keyspace)
	}
	return nil
}

func (cfg *Config) fill(ctx context.Context, j *fillRange, pool *keyspace.ValuePool) error {
	c, err := resp.Dial(cfg.Targets[j.target], cfg.TargetOptions())
	if err != nil {
		return err
	}
	defer c.Close()
	var buf [64]byte
	depth := uint64(min(256, max(32, cfg.Pipeline)))
	for i := j.start; i < j.end; {
		if err := ctx.Err(); err != nil {
			return err
		}
		n := min(j.end-i, depth)
		for range n {
			id := cfg.keyID(j.target, i)
			c.AppendSet(keyspace.FormatKey(buf[:0], cfg.KeyPrefix, id), pool.Get(id))
			i++
		}
		if err := c.Flush(); err != nil {
			return err
		}
		c.SetReadDeadline()
		for range n {
			if err := c.ReadExpectOK(); err != nil {
				return err
			}
			j.written++
		}
	}
	return nil
}

// 全集压测用全局编号，单个分片只验证其子集。不能用同一个主库代查其他组。
func (cfg *Config) probeKeys() map[string][]string {
	ids := []uint64{0}
	if cfg.Keyspace > 2 {
		ids = append(ids, cfg.Keyspace/2)
	}
	if cfg.Keyspace > 1 {
		ids = append(ids, cfg.Keyspace-1)
	}
	byMaster := map[string][]string{}
	for _, i := range ids {
		if len(cfg.directKeys) == 1 {
			i = cfg.keyID(0, i)
		}
		key := keyspace.KeyString(cfg.KeyPrefix, i)
		owner := cfg.ShardMap.SlotToShard[keyspace.Slot([]byte(key))]
		addr := cfg.ShardMap.Shards[owner].Target
		byMaster[addr] = append(byMaster[addr], key)
	}
	// 首、中、末三个编号可能都在同一组，补足其余有测试键的主库。
	var buf [64]byte
	for i := uint64(1); len(byMaster) < len(cfg.ShardMap.Shards) && i < cfg.Keyspace; i++ {
		key := keyspace.FormatKey(buf[:0], cfg.KeyPrefix, i)
		owner := cfg.ShardMap.SlotToShard[keyspace.Slot(key)]
		addr := cfg.ShardMap.Shards[owner].Target
		if len(byMaster[addr]) == 0 {
			byMaster[addr] = []string{string(key)}
		}
	}
	return byMaster
}
