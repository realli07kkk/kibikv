package proxy

import (
	"bytes"
	"cmp"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/realli07kkk/kibikv/pkg/utils/httpx"
)

const AutoCachePolicy = "auto-cache"

// 执行规则在所有节点匹配写入并触发广播。Targets 只约束实际读缓存的节点。
type AutoCacheSpec struct {
	RuleScope
	DB            *int32 `json:"db"`
	Prefix        string `json:"prefix"`
	Window        int64  `json:"window_seconds"`
	MinReads      uint64 `json:"min_reads"`
	MaxWrites     uint64 `json:"max_writes"`
	MinHitPercent uint64 `json:"min_hit_percent"`
	ValueLimit    int    `json:"max_value_bytes"`
	MaxKeys       int    `json:"max_keys"`
	TTL           int64  `json:"ttl_ms"`
	AcceptStale   bool   `json:"accept_stale"`
}

type AutoCacheStats struct {
	Keys          []CacheRuleStatus `json:"keys,omitempty"`
	Predicted     uint64            `json:"would_admit"`
	State         string            `json:"state"`
	Until         int64             `json:"lease_until_ms,omitempty"`
	Eligible      int               `json:"eligible"`
	Admitted      uint64            `json:"admitted"`
	Retired       uint64            `json:"retired"`
	SampledWrites uint64            `json:"writes"`
	TooLarge      uint64            `json:"too_large"`
	Hits          uint64            `json:"hits"`
	CheckedAt     int64             `json:"checked_at_ms"`
	Reasons       map[string]uint64 `json:"exit_reasons,omitempty"`
}

type autoSample struct {
	digest        [16]byte
	slot          int
	version       int64
	reads, writes uint64
	invalid       bool
}

type autoShard struct {
	sync.Mutex
	items map[[16]byte]*autoSample
}

type autoIndex map[[16]byte]*cacheRule

type autoRule struct {
	AutoCacheSpec
	target                                    bool
	shards                                    [16]autoShard
	active                                    atomic.Pointer[autoIndex]
	reads, writes, tooLarge, overflow, served atomic.Uint64
	// 评估和发布由 rules.mu 串行化，查询只读最近一次发布的快照。
	next     time.Time
	stats    AutoCacheStats
	observed uint64
	snapshot atomic.Pointer[RuleCounters]
}

type autoProgram struct {
	running atomic.Bool
	rules   []*autoRule
	cache   *HotKeyCache
	owner   *Router
	until   atomic.Int64
	timer   *time.Timer
}

func compileAutoCache(data []byte) (*autoProgram, error) {
	var rows []AutoCacheSpec
	if e := httpx.DecodeStrictJSON(data, &rows); e != nil {
		return nil, e
	}
	if len(rows) > 8 {
		return nil, fmt.Errorf("自动缓存最多配置 8 个范围")
	}
	p := &autoProgram{}
	seen := map[string]bool{}
	total := 0
	for _, r := range rows {
		if e := r.validate(seen); e != nil {
			return nil, e
		}
		if r.DB == nil || *r.DB < 0 || *r.DB > 65535 || len(r.Prefix) > 128 || strings.TrimSpace(r.Prefix) == "" {
			return nil, fmt.Errorf("自动缓存需要明确的 DB 和非空键前缀，前缀最多 128 字节")
		}
		if r.Window < 5 || r.Window > 60 || r.MinReads < 2 || r.MinReads > 1e9 || r.MaxWrites > r.MinReads/4 || r.MinHitPercent > 100 || r.ValueLimit <= 0 || r.ValueLimit > 65536 || r.MaxKeys < 1 || r.MaxKeys > 128 || r.TTL < 10 || r.TTL > 5000 {
			return nil, fmt.Errorf("自动缓存阈值无效，请核对窗口、读写、命中率、容量和 TTL")
		}
		if r.Mode == "enforce" && !r.AcceptStale {
			return nil, fmt.Errorf("执行自动缓存必须明确允许短时间旧读")
		}
		if !r.Disabled {
			total += r.MaxKeys
			if total > 128 {
				return nil, fmt.Errorf("有效自动规则合计最多 128 个键")
			}
			for _, x := range p.rules {
				if *r.DB == *x.DB && (strings.HasPrefix(r.Prefix, x.Prefix) || strings.HasPrefix(x.Prefix, r.Prefix)) {
					return nil, fmt.Errorf("同 DB 自动缓存前缀不能重叠")
				}
			}
			p.rules = append(p.rules, &autoRule{AutoCacheSpec: r})
		}
	}
	return p, nil
}

func (p *autoProgram) install(d *Router, token string) {
	c := d.hotKeyCache
	c.rules.mu.Lock()
	defer c.rules.mu.Unlock()
	if c.rules.closed {
		return
	}
	if old := c.auto.Load(); old != nil && old.timer != nil {
		old.timer.Stop()
	}
	now := time.Now()
	p.cache = c
	p.owner = d
	for _, r := range p.rules {
		r.target = r.applies(token)
		if r.RuleScope.active(now.Unix()) {
			p.running.Store(true)
		}
		r.next = now.Add(time.Duration(r.Window) * time.Second)
		r.stats.Reasons = make(map[string]uint64)
		r.report(p, now)
	}
	if len(p.rules) == 0 {
		c.auto.Store(nil)
	} else {
		c.auto.Store(p)
		p.schedule()
	}
	c.rules.generation.Add(1)
	c.version.Incr()
	c.sweepAuto(true)
}

func (p *autoProgram) schedule() {
	p.timer = time.AfterFunc(time.Second, func() {
		c := p.cache
		c.rules.mu.Lock()
		defer c.rules.mu.Unlock()
		if c.rules.closed || c.auto.Load() != p {
			return
		}
		p.evaluate(time.Now())
		p.schedule()
	})
}
func (p *autoProgram) counters() []RuleCounters {
	var out []RuleCounters
	for _, r := range p.rules {
		if v := r.snapshot.Load(); v != nil {
			out = append(out, *v)
		}
	}
	return out
}

func (p *autoProgram) match(db int32, key []byte, now int64) *autoRule {
	if p == nil || len(key) > 512 || len(key) == 0 {
		return nil
	}
	for _, r := range p.rules {
		if *r.DB == db && r.RuleScope.active(now) && bytes.HasPrefix(key, []byte(r.Prefix)) {
			return r
		}
	}
	return nil
}

func (c *HotKeyCache) automaticEnabled() bool {
	if p := c.auto.Load(); p != nil {
		return p.running.Load()
	}
	return false
}

func (c *HotKeyCache) autoMatch(db int32, key []byte) *autoRule {
	if p := c.auto.Load(); p != nil {
		return p.match(db, key, time.Now().Unix())
	}
	return nil
}

func (c *HotKeyCache) autoRuleFor(k hotKeyCacheKey) *cacheRule {
	p := c.auto.Load()
	if p == nil {
		return nil
	}
	now := time.Now()
	if p.until.Load() <= now.UnixMilli() || c.autoBlocked.Load() > now.UnixMilli() {
		return nil
	}
	r := p.match(k.database, []byte(k.key), now.Unix())
	if r == nil {
		return nil
	}
	if idx := r.active.Load(); idx != nil {
		a := (*idx)[trafficDigest(c.budget.salt, []byte(k.key))]
		if a != nil && a.slotGeneration == p.owner.slotVersions[a.meta.Slot].Int64() && now.Before(a.end) {
			return a
		}
	}
	return nil
}

func (p *autoProgram) record(db int32, key []byte, size int, write bool) {
	rule := p.match(db, key, time.Now().Unix())
	if rule == nil || !rule.target || p.cache.isConfigured(key) {
		return
	}
	if idx := p.cache.rules.active.Load(); idx != nil && (*idx)[hotKeyCacheKey{db, string(key)}] != nil {
		return
	}
	slot := int(Hash(key) % MaxSlotNum)
	version := p.owner.slotVersions[slot].Int64()
	if !p.owner.hotKeyCacheSlotStable(slot) {
		return
	}
	id := trafficDigest(p.cache.budget.salt, key)
	sh := &rule.shards[id[0]&15]
	sh.Lock()
	defer sh.Unlock()
	v := sh.items[id]
	if v == nil {
		if len(sh.items) >= 128 {
			rule.overflow.Add(1)
			return
		}
		if sh.items == nil {
			sh.items = make(map[[16]byte]*autoSample)
		}
		v = &autoSample{digest: id, slot: slot, version: version}
		sh.items[id] = v
	}
	if v.version != version {
		v.invalid = true
	}
	switch {
	case write:
		v.writes++
		rule.writes.Add(1)
	case size < 0:
		v.invalid = true
	case size > min(rule.ValueLimit, p.cache.maxValueSize):
		v.invalid = true
		rule.tooLarge.Add(1)
	default:
		v.reads++
		rule.reads.Add(1)
	}
}

func (d *Router) finishAutoRead(r *Request) {
	if d == nil || d.hotKeyCache == nil || r.rawRequest || r.Resp == nil || r.Err != nil || r.Resp.IsError() || r.OpStr != "GET" && r.OpStr != "MGET" {
		return
	}
	p := d.hotKeyCache.auto.Load()
	if p == nil || !p.running.Load() || r.cacheGeneration != d.hotKeyCache.rules.generation.Load() {
		return
	}
	for i := 1; i < len(r.Multi); i++ {
		v := r.Resp
		if r.OpStr == "MGET" {
			if !v.IsArray() || i > len(v.Array) {
				return
			}
			v = v.Array[i-1]
		}
		size := -1
		if v != nil && v.IsBulkBytes() && v.Value != nil {
			size = len(v.Value)
		}
		p.record(r.Database, r.Multi[i].Value, size, false)
	}
}

func (r *autoRule) state(p *autoProgram, now time.Time) string {
	switch {
	case !r.RuleScope.active(now.Unix()):
		return "inactive"
	case !r.target:
		return "outside"
	case r.Mode == "observe":
		return "observe"
	case int(*r.DB) >= int(p.owner.config.BackendNumberDatabases) || p.cache.maxValueSize < 1 || p.cache.maxEntries < 1:
		return "unavailable"
	case p.until.Load() <= now.UnixMilli() || p.cache.autoBlocked.Load() > now.UnixMilli() || !p.owner.hotKeyCacheBroadcast.Enabled():
		return "waiting"
	default:
		return "active"
	}
}
func (r *autoRule) report(p *autoProgram, now time.Time) {
	s := r.stats
	s.Reasons = make(map[string]uint64)
	for k, v := range r.stats.Reasons {
		s.Reasons[k] = v
	}
	s.State = r.state(p, now)
	s.Until = p.until.Load()
	s.CheckedAt = now.UnixMilli()
	s.SampledWrites = r.writes.Load()
	s.Hits = r.served.Load()
	s.TooLarge = r.tooLarge.Load()
	s.Predicted = r.observed
	if idx := r.active.Load(); idx != nil {
		s.Eligible = len(*idx)
		for _, k := range *idx {
			s.Keys = append(s.Keys, k.snapshot("automatic"))
		}
		slices.SortFunc(s.Keys, func(a, b CacheRuleStatus) int { return cmp.Compare(a.Fingerprint, b.Fingerprint) })
	}
	r.snapshot.Store(&RuleCounters{ID: r.ID, Matched: r.reads.Load(), Saturated: r.overflow.Load(), Automatic: &s})
}

// 换下每个分片的计数表后再排序和检查 slot，避免请求线程等待整个窗口的评估。
func (r *autoRule) drain() map[[16]byte]*autoSample {
	window := map[[16]byte]*autoSample{}
	for i := range r.shards {
		sh := &r.shards[i]
		sh.Lock()
		m := sh.items
		sh.items = nil
		sh.Unlock()
		for k, v := range m {
			window[k] = v
		}
	}
	return window
}
func (r *autoRule) retire(reason string) {
	r.stats.Retired++
	r.stats.Reasons[reason]++
}

func (p *autoProgram) evaluate(now time.Time) {
	changed := false
	running := false
	for _, r := range p.rules {
		if r.RuleScope.active(now.Unix()) {
			running = true
		}
		state := r.state(p, now)
		idx := r.active.Load()
		if state != "active" && idx != nil {
			for range *idx {
				r.retire(state)
			}
			r.active.Store(nil)
			changed = true
		}
		if !now.Before(r.next) {
			r.next = now.Add(time.Duration(r.Window) * time.Second)
			window := r.drain()
			if state == "active" || state == "observe" {
				changed = r.selectKeys(p, window, now, state == "observe") || changed
			}
		}
		r.report(p, now)
	}
	if p.running.Swap(running) != running {
		changed = true
	}
	if changed {
		p.cache.rules.generation.Add(1)
		p.cache.version.Incr()
		p.cache.sweepAuto(false)
	}
}

func (r *autoRule) selectKeys(p *autoProgram, w map[[16]byte]*autoSample, now time.Time, observe bool) bool {
	var candidates []*autoSample
	next := make(autoIndex)
	changed := false
	if idx := r.active.Load(); idx != nil {
		for id, old := range *idx {
			v := w[id]
			delete(w, id)
			hits := old.hits.Load()
			n := hits - old.windowHits
			old.windowHits = hits
			reason := ""
			switch {
			case !p.owner.hotKeyCacheSlotStable(old.meta.Slot) || p.owner.slotVersions[old.meta.Slot].Int64() != old.slotGeneration:
				reason = "slot"
			case v == nil:
				reason = "cold"
			case v.invalid:
				reason = "value"
			case v.writes > r.MaxWrites:
				reason = "writes"
			case v.reads*2 < r.MinReads:
				reason = "cold"
			case n*100 < v.reads*r.MinHitPercent:
				reason = "hit_rate"
			default:
				next[id] = old
				continue
			}
			changed = true
			r.retire(reason)
		}
	}
	for _, v := range w {
		if v.invalid || v.reads < r.MinReads || v.writes > r.MaxWrites || p.owner.slotVersions[v.slot].Int64() != v.version || !p.owner.hotKeyCacheSlotStable(v.slot) {
			continue
		}
		candidates = append(candidates, v)
	}
	slices.SortFunc(candidates, func(a, b *autoSample) int {
		if n := cmp.Compare(b.reads, a.reads); n != 0 {
			return n
		}
		return bytes.Compare(a.digest[:], b.digest[:])
	})
	capacity := min(r.MaxKeys, p.cache.maxEntries)
	if observe {
		r.observed += uint64(min(len(candidates), capacity))
		return false
	}
	for _, v := range candidates {
		if len(next) >= capacity {
			break
		}
		// 用于过期比较的纳秒值不得溢出。
		end := time.Unix(1<<33, 0)
		if r.ExpiresAt > 0 && r.ExpiresAt < end.Unix() {
			end = time.Unix(r.ExpiresAt, 0)
		}
		fingerprint := hex.EncodeToString(v.digest[:])
		next[v.digest] = &cacheRule{auto: r, slotGeneration: v.version, end: end, cacheRuleCounters: new(cacheRuleCounters),
			meta: CacheRuleStatus{ID: "auto:" + r.ID, Fingerprint: fingerprint, DB: *r.DB, Slot: v.slot, TTLMS: r.TTL, StartedMS: now.UnixMilli(), ExpiresMS: end.UnixMilli()}}
		changed = true
		r.stats.Admitted++
	}
	if changed {
		if len(next) == 0 {
			r.active.Store(nil)
		} else {
			r.active.Store(&next)
		}
	}
	return changed
}

// 自动索引只持有加盐指纹。按规则指针清除已退出的实际值，不清静态或手动缓存。
func (c *HotKeyCache) sweepAuto(all bool) {
	for i := range c.shards {
		sh := &c.shards[i]
		sh.mu.Lock()
		for k, e := range sh.entries {
			if e.rule != nil && e.rule.auto != nil && (all || c.autoRuleFor(k) != e.rule) {
				c.invalidateEntryLocked(sh, e)
				c.invalidations.Incr()
				e.release()
			}
		}
		sh.mu.Unlock()
	}
}
