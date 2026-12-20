package proxy

import (
	"cmp"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

const MaxTemporaryCacheRules = 128

// 管理请求中的原始键只在目标 Proxy 存活的临时规则内留存，不进入配置、Stats 或历史记录。
type CacheRuleChange struct {
	ConfirmClear     bool   `json:"confirm_clear,omitempty"`
	EntryID          string `json:"entry_id,omitempty"`
	Ticket           []byte `json:"ticket,omitempty"`
	Operation        string `json:"operation"`
	ID               string `json:"id"`
	ExpectedRevision string `json:"expected_revision"`
	DB               int32  `json:"db"`
	Key              []byte `json:"key_base64,omitempty"`
	Fingerprint      string `json:"fingerprint,omitempty"`
	TTLMS            int64  `json:"ttl_ms,omitempty"`
	ExpiresMS        int64  `json:"expires_ms,omitempty"`
	AcceptStale      bool   `json:"accept_stale"`
}

func (u CacheRuleChange) Validate(now time.Time) error {
	if u.clearing() {
		return u.validateClear()
	}
	if u.ConfirmClear || u.EntryID != "" {
		return fmt.Errorf("清理参数只适用于清理操作")
	}
	if id, e := hex.DecodeString(u.ID); e != nil || len(id) != 16 {
		return fmt.Errorf("invalid rule id")
	}
	if u.ExpectedRevision == "" {
		return fmt.Errorf("expected_revision required")
	}
	switch u.Operation {
	case "revoke":
		return nil
	case "add", "renew", "expand":
		if len(u.Ticket) > 640 {
			return fmt.Errorf("invalid ticket")
		}
		if !u.AcceptStale {
			return fmt.Errorf("explicit stale read acceptance required")
		}
		if (u.Operation != "renew" && len(u.Key) == 0) || len(u.Key) > 512 || u.DB < 0 {
			return fmt.Errorf("invalid database or key length")
		}
		if u.TTLMS < 10 || u.TTLMS > 5000 || u.ExpiresMS <= now.UnixMilli() || u.ExpiresMS > now.Add(time.Hour).UnixMilli() {
			return fmt.Errorf("invalid cache TTL or rule deadline")
		}
		if u.Fingerprint != "" {
			if b, e := hex.DecodeString(u.Fingerprint); e != nil || len(b) != 16 {
				return fmt.Errorf("invalid fingerprint")
			}
		}
		return nil
	default:
		return fmt.Errorf("operation must be add, expand, renew or revoke")
	}
}

type CacheRuleStatus struct {
	ID            string `json:"id"`
	DB            int32  `json:"db"`
	Slot          int    `json:"slot"`
	Fingerprint   string `json:"fingerprint,omitempty"`
	TTLMS         int64  `json:"ttl_ms"`
	StartedMS     int64  `json:"started_ms"`
	ExpiresMS     int64  `json:"expires_ms"`
	Status        string `json:"status"`
	Hits          uint64 `json:"hits"`
	Misses        uint64 `json:"misses"`
	Stores        uint64 `json:"stores"`
	Invalidations uint64 `json:"invalidations"`
	HitBytes      uint64 `json:"hit_bytes"`
	Skipped       uint64 `json:"skipped"`
}

// 每轮管理查询用临时盐比较 DB 与键，不在统计或历史中保留指纹凭据。
type CacheRuleProof struct {
	Digest string `json:"digest"`
	Ticket []byte `json:"ticket,omitempty"`
}

type CacheRulesView struct {
	Usage     *CacheUsage               `json:"usage,omitempty"`
	Cleared   *CacheClearResult         `json:"cleared,omitempty"`
	Proofs    map[string]CacheRuleProof `json:"proofs,omitempty"`
	Rollout   bool                      `json:"rollout,omitempty"`
	Revision  string                    `json:"revision"`
	Broadcast bool                      `json:"broadcast"`
	MaxBytes  int                       `json:"max_bytes"`
	Databases int                       `json:"databases"`
	Rules     []CacheRuleStatus         `json:"rules"`
	History   []CacheRuleStatus         `json:"history"`
}

type cacheRule struct {
	auto           *autoRule
	slotGeneration int64
	windowHits     uint64
	meta           CacheRuleStatus
	end            time.Time
	*cacheRuleCounters
	ticket []byte
}

type cacheRuleCounters struct {
	hits, misses, stores, invalidations, bytes, skipped atomic.Uint64
}

func (r *cacheRule) snapshot(state string) CacheRuleStatus {
	s := r.meta
	s.Status = state
	s.Hits = r.hits.Load()
	s.Misses = r.misses.Load()
	s.Stores = r.stores.Load()
	s.Invalidations = r.invalidations.Load()
	s.HitBytes = r.bytes.Load()
	s.Skipped = r.skipped.Load()
	return s
}

func (r *cacheRule) countHit(resp *redis.Resp) {
	if r != nil {
		r.hits.Add(1)
		if r.auto != nil {
			r.auto.served.Add(1)
		}
		r.bytes.Add(uint64(len(resp.Value)))
	}
}

type cacheRuleIndex map[hotKeyCacheKey]*cacheRule

type cacheRuleBook struct {
	mu         sync.Mutex
	active     atomic.Pointer[cacheRuleIndex]
	generation atomic.Uint64
	revision   string
	timer      *time.Timer
	closed     bool
	history    []CacheRuleStatus
}

// 读路径只查不可变索引。过期时钟检查独立于清理定时器，延迟调度不能延长规则寿命。
func (c *HotKeyCache) dynamic(k hotKeyCacheKey) *cacheRule {
	if table := c.rules.active.Load(); table != nil {
		if rule := (*table)[k]; rule != nil && time.Now().Before(rule.end) {
			return rule
		}
	}
	return c.autoRuleFor(k)
}

// 纯静态配置下，未命中名单的长键不需要复制为字符串。
func (c *HotKeyCache) dynamicKey(db int32, key []byte) *cacheRule {
	if c.rules.active.Load() == nil && c.auto.Load() == nil {
		return nil
	}
	return c.dynamic(hotKeyCacheKey{db, string(key)})
}

func (c *HotKeyCache) configured(db int32, key []byte) bool {
	if r := c.autoMatch(db, key); r != nil && r.Mode == "enforce" {
		return true
	}
	return c.isConfigured(key) || c.dynamicKey(db, key) != nil
}

func (c *HotKeyCache) ruleIndex() cacheRuleIndex {
	if table := c.rules.active.Load(); table != nil {
		return *table
	}
	return nil
}

func (c *HotKeyCache) recordRetired(rule *cacheRule, state string) {
	h := append(c.rules.history, rule.snapshot(state))
	if len(h) > 64 {
		h = h[len(h)-64:]
	}
	c.rules.history = h
}

// 持有 rules.mu。先撤下索引再清缓存。旧回填令牌还会在分片写锁内复核身份。
func (c *HotKeyCache) publishRulesLocked(next cacheRuleIndex) {
	old := c.ruleIndex()
	if c.rules.timer != nil {
		c.rules.timer.Stop()
		c.rules.timer = nil
	}
	if len(next) == 0 {
		c.rules.active.Store(nil)
	} else {
		c.rules.active.Store(&next)
	}
	c.rules.revision = rand.Text()
	c.rules.generation.Add(1)
	c.version.Incr()
	// 手动规则接管同键时立即清除原自动值，撤销后也不能复用它。
	if c.auto.Load() != nil {
		for key := range next {
			if old[key] != nil {
				continue
			}
			sh := c.shard(key)
			sh.mu.Lock()
			if e := sh.entries[key]; e != nil && e.rule != nil && e.rule.auto != nil {
				c.invalidateEntryLocked(sh, e)
				e.release()
			}
			sh.mu.Unlock()
		}
	}
	for key, r := range old {
		if next[key] == r {
			continue
		}
		sh := c.shard(key)
		sh.mu.Lock()
		e := sh.entries[key]
		if e != nil && e.rule == r {
			c.removeEntryLocked(sh, e)
		} else {
			e = nil
		}
		// 时钟环上的陈旧引用也不应使已撤销的键或值继续留存。
		clear(sh.clock[:cap(sh.clock)])
		sh.rebuildClockLocked()
		sh.mu.Unlock()
		e.release()
	}
	var earliest time.Time
	for _, r := range next {
		if earliest.IsZero() || r.end.Before(earliest) {
			earliest = r.end
		}
	}
	if !earliest.IsZero() {
		c.rules.timer = time.AfterFunc(time.Until(earliest), func() {
			c.rules.mu.Lock()
			defer c.rules.mu.Unlock()
			c.expireRulesLocked(time.Now())
		})
	}
}

func (c *HotKeyCache) expireRulesLocked(now time.Time) {
	var next cacheRuleIndex
	for k, r := range c.ruleIndex() {
		if now.Before(r.end) {
			continue
		}
		if next == nil {
			next = maps.Clone(c.ruleIndex())
		}
		delete(next, k)
		c.recordRetired(r, "expired")
	}
	if next != nil {
		c.publishRulesLocked(next)
	}
}

func (c *HotKeyCache) closeRules() {
	if c == nil {
		return
	}
	c.rules.mu.Lock()
	defer c.rules.mu.Unlock()
	c.rules.closed = true
	if old := c.auto.Swap(nil); old != nil && old.timer != nil {
		old.timer.Stop()
	}
	c.budget.closed.Store(true)
	if c.size.Int64() > 0 {
		c.clearValues(CacheRuleChange{Operation: "clear_all"})
	}
	if len(c.ruleIndex()) > 0 {
		c.publishRulesLocked(nil)
	}
}

func (d *Router) cacheRules(change *CacheRuleChange) (CacheRulesView, error) {
	return d.cacheRulesWithProof(change, nil)
}

func (d *Router) cacheRulesWithProof(change *CacheRuleChange, salt *[32]byte) (CacheRulesView, error) {
	c := d.hotKeyCache
	c.rules.mu.Lock()
	defer c.rules.mu.Unlock()
	var v CacheRulesView
	if c.rules.closed {
		return v, fmt.Errorf("cache closed")
	}
	now := time.Now()
	c.expireRulesLocked(now)
	if c.rules.revision == "" {
		c.rules.revision = rand.Text()
	}
	v.MaxBytes = min(c.maxValueSize, 64<<10)
	v.Databases = int(d.config.BackendNumberDatabases)
	if change != nil {
		u := *change
		if err := u.Validate(now); err != nil {
			return v, err
		}
		if u.ExpectedRevision != c.rules.revision {
			return v, fmt.Errorf("cache rules changed, refresh before retrying")
		}
		if u.clearing() {
			if u.Operation != "clear_all" && int(u.DB) >= v.Databases {
				return v, fmt.Errorf("invalid database")
			}
			v.Cleared = c.clearValues(u)
			c.rules.revision = rand.Text()
		} else {
			next := maps.Clone(c.ruleIndex())
			if next == nil {
				next = make(cacheRuleIndex)
			}
			switch u.Operation {
			case "renew":
				found := false
				for k, r := range next {
					if r.meta.ID != u.ID {
						continue
					}
					if r.meta.DB != u.DB || !d.hotKeyCacheSlotStable(r.meta.Slot) {
						return v, fmt.Errorf("slot is unstable or DB mismatch")
					}
					meta := r.meta
					meta.TTLMS = u.TTLMS
					meta.ExpiresMS = u.ExpiresMS
					// 新身份使旧值及在途回填立即失效。命中等累计计数保持连续。
					next[k] = &cacheRule{meta: meta, end: now.Add(time.UnixMilli(u.ExpiresMS).Sub(now)), cacheRuleCounters: r.cacheRuleCounters, ticket: r.ticket}
					found = true
				}
				if !found {
					return v, fmt.Errorf("rule expired or missing")
				}
			case "add", "expand":
				if int(u.DB) >= v.Databases || v.MaxBytes <= 0 || c.maxEntries <= 0 {
					return v, fmt.Errorf("database or cache capacity unavailable")
				}
				if len(next) >= min(MaxTemporaryCacheRules, c.maxEntries) {
					return v, fmt.Errorf("too many temporary cache rules")
				}
				k := hotKeyCacheKey{u.DB, string(u.Key)}
				if c.isConfigured(u.Key) || next[k] != nil {
					return v, fmt.Errorf("key already configured")
				}
				for _, r := range next {
					if r.meta.ID == u.ID {
						return v, fmt.Errorf("duplicate rule id")
					}
				}
				for _, r := range c.rules.history {
					if r.ID == u.ID && !(u.Operation == "expand" && r.Status == "revoked" && r.DB == u.DB && r.Slot == int(Hash(u.Key)%MaxSlotNum)) {
						return v, fmt.Errorf("retired rule id")
					}
				}
				slot := int(Hash(u.Key) % MaxSlotNum)
				if !d.hotKeyCacheSlotStable(slot) {
					return v, fmt.Errorf("slot is unstable")
				}
				// 同时限制本进程的单调时钟截止点和收到的绝对截止时间。
				end := now.Add(time.UnixMilli(u.ExpiresMS).Sub(now))
				next[k] = &cacheRule{cacheRuleCounters: new(cacheRuleCounters), ticket: slices.Clone(u.Ticket), meta: CacheRuleStatus{ID: u.ID, DB: u.DB, Slot: slot, Fingerprint: u.Fingerprint, TTLMS: u.TTLMS, StartedMS: now.UnixMilli(), ExpiresMS: u.ExpiresMS}, end: end}
			case "revoke":
				for k, r := range next {
					if r.meta.ID == u.ID {
						c.recordRetired(r, "revoked")
						delete(next, k)
					}
				}
			}
			c.publishRulesLocked(next)
		}
	}
	v.Usage = c.usage()
	v.Revision = c.rules.revision
	v.Broadcast = d.hotKeyCacheBroadcast.Enabled()
	v.History = slices.Clone(c.rules.history)
	v.Rollout = true
	if salt != nil {
		v.Proofs = make(map[string]CacheRuleProof)
	}
	for k, r := range c.ruleIndex() {
		if salt != nil {
			v.Proofs[r.meta.ID] = CacheRuleProof{Digest: TrafficFingerprint(*salt, []byte(k.key)), Ticket: slices.Clone(r.ticket)}
		}
		v.Rules = append(v.Rules, r.snapshot("active"))
	}
	slices.SortFunc(v.Rules, func(a, b CacheRuleStatus) int { return cmp.Compare(a.ID, b.ID) })
	return v, nil
}

// 处理在原始帧通过检查之后或写请求执行期间才启用的规则。
// 普通稳定态写由现有逐键失效路径处理；这里仅覆盖跨规则切换的写。
func (d *Router) beginCacheWrite(r *Request) {
	if d != nil && d.hotKeyCache != nil && (!r.IsReadOnly() || d.hotKeyCache.auto.Load() != nil) {
		r.cacheGeneration = d.hotKeyCache.rules.generation.Load()
	}
}

func (d *Router) finishCacheWrite(r *Request) {
	if r.IsReadOnly() {
		if d != nil && d.hotKeyCache != nil && d.hotKeyCache.auto.Load() != nil {
			d.finishAutoRead(r)
		}
		return
	}
	if !r.mirrorRouted || d == nil || d.hotKeyCache == nil {
		return
	}
	c := d.hotKeyCache
	if !r.rawRequest && r.cacheGeneration == c.rules.generation.Load() {
		return
	}
	if c.automaticEnabled() {
		c.invalidateDatabase(r.Database)
		return
	}
	for k := range c.ruleIndex() {
		if k.database == r.Database {
			c.invalidateKey(k.database, []byte(k.key))
		}
	}
}

func (d *Router) validCachedHit(t hotKeyCacheToken, expires int64) bool {
	c := d.hotKeyCache
	return time.Now().UnixNano() < expires && c.dynamic(hotKeyCacheKey{t.database, t.key}) == t.rule &&
		d.slotVersions[t.slot].Int64() == t.slotVersion && d.hotKeyCacheSlotStable(t.slot) && c.version.Int64() == t.cacheVersion
}

// 只有可能命中、回填或观察的 GET 需要参数树。写请求始终保留失效检查。
func (d *Router) cacheNeedsDecode(db int32, op string, flag OpFlag, key []byte) bool {
	if !d.hotKeyCacheEnabled() {
		return false
	}
	c := d.hotKeyCache
	if !flag.IsReadOnly() {
		return true
	}
	return op == "GET" && (key == nil || c.isConfigured(key) || c.autoMatch(db, key) != nil || c.dynamicKey(db, key) != nil)
}
