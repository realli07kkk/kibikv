package proxy

import (
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

// 预算约束当前在表中的有效载荷和条目结构。临时编码、连接持有的回复、
// map 桶和分配器碎片属于进程开销，不用这个数字估算 RSS。
type cacheBudget struct {
	maxBytes                                             int64
	salt                                                 [32]byte
	resident                                             atomic.Int64
	sequence, rejected, servedKeys, servedBytes, avoided atomic.Uint64
	closed, clearing                                     atomic.Bool
}

type CacheUsage struct {
	Entries     int64  `json:"entries"`
	MaxEntries  int    `json:"max_entries"`
	Resident    int64  `json:"resident_bytes"`
	Budget      int64  `json:"budget_bytes"`
	Rejected    uint64 `json:"budget_rejected"`
	ServedKeys  uint64 `json:"served_keys"`
	ServedBytes uint64 `json:"served_bytes"`
	Avoided     uint64 `json:"avoided_requests"`
}

func (c *HotKeyCache) usage() *CacheUsage {
	b := &c.budget
	return &CacheUsage{Entries: c.size.Int64(), MaxEntries: c.maxEntries, Resident: b.resident.Load(), Budget: b.maxBytes,
		Rejected: b.rejected.Load(), ServedKeys: b.servedKeys.Load(), ServedBytes: b.servedBytes.Load(), Avoided: b.avoided.Load()}
}

func residentCharge(e *hotKeyCacheEntry) int64 {
	const fixed = unsafe.Sizeof(hotKeyCacheEntry{}) + unsafe.Sizeof(redis.Resp{}) + unsafe.Sizeof(redis.RawBuffer{}) + unsafe.Sizeof(hotKeyCacheKey{}) + 2*unsafe.Sizeof(e)
	return int64(fixed) + int64(len(e.key.key)) + int64(cap(e.resp.Value)) + int64(cap(e.raw.Bytes()))
}

func (b *cacheBudget) reserve(delta int64) bool {
	if b.maxBytes == 0 || delta <= 0 {
		b.resident.Add(delta)
		return true
	}
	for {
		used := b.resident.Load()
		if delta > b.maxBytes-used {
			return false
		}
		if b.resident.CompareAndSwap(used, used+delta) {
			return true
		}
	}
}
func (c *HotKeyCache) accountRemoval(e *hotKeyCacheEntry) {
	c.size.Decr()
	c.budget.resident.Add(-e.charge)
}
func (c *HotKeyCache) removeEntryLocked(sh *hotKeyCacheShard, e *hotKeyCacheEntry) {
	sh.clock[e.clockIndex] = nil
	delete(sh.entries, e.key)
	c.accountRemoval(e)
	sh.maybeCompactClockLocked()
}
func (c *HotKeyCache) invalidateEntryLocked(sh *hotKeyCacheShard, e *hotKeyCacheEntry) {
	c.removeEntryLocked(sh, e)
	if e.rule != nil {
		e.rule.invalidations.Add(1)
	}
}

// 先预留增量再发布，重试淘汰时不嵌套持有分片锁。只对写入路径做全局计费。
func (c *HotKeyCache) publishEntry(e *hotKeyCacheEntry, t hotKeyCacheToken) {
	b := &c.budget
	sh := c.shard(e.key)
	reject := func(budget bool) {
		if budget {
			b.rejected.Add(1)
		}
		if e.rule != nil {
			e.rule.skipped.Add(1)
		}
		e.release()
	}
	if b.maxBytes > 0 && e.charge > b.maxBytes {
		reject(true)
		return
	}
	for attempt := 0; ; attempt++ {
		sh.mu.Lock()
		old := sh.entries[e.key]
		// 同键并发回源时，迟到的旧请求不能覆盖较晚发起的读取。
		// 每次淘汰后都要在分片锁内重新核对，拒绝时不改变已有条目和预算。
		newer := old != nil && old.slotVersion == e.slotVersion && old.capturedAt > e.capturedAt
		stale := t.ok && (newer || c.version.Int64() != t.cacheVersion || time.Now().UnixNano() >= e.expireAt)
		if b.closed.Load() || b.clearing.Load() || stale || e.rule != nil && c.dynamic(e.key) != e.rule {
			sh.mu.Unlock()
			reject(false)
			return
		}
		delta := e.charge
		if old != nil {
			delta -= old.charge
		}
		if !b.reserve(delta) {
			sh.mu.Unlock()
			// 单次回填最多淘汰 64 项，压力过大时跳过该次回填。
			if attempt >= 64 || !c.evictOne(sh) {
				reject(true)
				return
			}
			continue
		}
		if old == nil {
			c.size.Incr()
		} else {
			sh.clock[old.clockIndex] = nil
		}
		if e.rule != nil {
			e.rule.stores.Add(1)
		}
		e.sequence = b.sequence.Add(1)
		e.clockIndex = len(sh.clock)
		sh.entries[e.key] = e
		sh.clock = append(sh.clock, e)
		sh.maybeCompactClockLocked()
		sh.mu.Unlock()
		old.release()
		c.stores.Incr()
		if old == nil {
			c.evictOverflow(sh)
		}
		return
	}
}

// 只在 ACL 和读取资格复核通过后统计。整条 MGET 命中只计一次，不推算聚合子请求数。
func (c *HotKeyCache) served(e *hotKeyCacheEntry) {
	e.hits.Add(1)
	e.rule.countHit(e.resp)
	c.budget.servedKeys.Add(1)
	c.budget.servedBytes.Add(uint64(len(e.resp.Value)))
}
