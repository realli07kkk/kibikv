package proxy

import (
	"cmp"
	"container/heap"
	"crypto/rand"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

type CacheEntry struct {
	ID          string `json:"entry_id"`
	DB          int32  `json:"db"`
	Slot        int    `json:"slot"`
	Fingerprint string `json:"fingerprint"`
	RuleID      string `json:"rule_id,omitempty"`
	ValueBytes  int    `json:"value_bytes"`
	Charge      int64  `json:"resident_bytes"`
	RemainingMS int64  `json:"remaining_ms"`
	Hits        uint64 `json:"hits"`
}
type CachePage struct {
	Revision   string       `json:"revision"`
	CapturedAt int64        `json:"captured_at_ms"`
	Usage      *CacheUsage  `json:"usage"`
	Next       string       `json:"next,omitempty"`
	Entries    []CacheEntry `json:"entries"`
}

type CachePageQuery struct {
	Limit int
	DB    int
	Slot  int
	After uint64
}

func ParseCachePage(q url.Values) (CachePageQuery, error) {
	v := CachePageQuery{Limit: 50, DB: -1, Slot: -1}
	for k, d := range map[string]*int{"limit": &v.Limit, "db": &v.DB, "slot": &v.Slot} {
		if q.Has(k) {
			n, e := strconv.Atoi(q.Get(k))
			if e != nil || len(q[k]) != 1 || n < 0 {
				return v, fmt.Errorf("invalid %s", k)
			}
			*d = n
		}
	}
	if q.Has("after") {
		n, e := strconv.ParseUint(q.Get("after"), 10, 64)
		if e != nil || len(q["after"]) != 1 {
			return v, fmt.Errorf("invalid cursor")
		}
		v.After = n
	}
	if v.Limit < 1 || v.Limit > 128 || v.Slot >= MaxSlotNum || v.DB > 1<<31-1 {
		return v, fmt.Errorf("invalid cache page range")
	}
	return v, nil
}

func (q CachePageQuery) encode() string {
	v := url.Values{"limit": {strconv.Itoa(q.Limit)}, "after": {strconv.FormatUint(q.After, 10)}}
	if q.DB >= 0 {
		v.Set("db", strconv.Itoa(q.DB))
	}
	if q.Slot >= 0 {
		v.Set("slot", strconv.Itoa(q.Slot))
	}
	return v.Encode()
}

// 游标是本进程内每次填充的递增序号。只保留一页最小序号的指针。
// 离开分片读锁后不能再访问可能已归还给内存池的 raw。
type cacheEntryHeap []*hotKeyCacheEntry

func (h cacheEntryHeap) Len() int           { return len(h) }
func (h cacheEntryHeap) Less(i, j int) bool { return h[i].sequence > h[j].sequence }
func (h cacheEntryHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *cacheEntryHeap) Push(x any)        { *h = append(*h, x.(*hotKeyCacheEntry)) }
func (h *cacheEntryHeap) Pop() any          { n := len(*h) - 1; e := (*h)[n]; *h = (*h)[:n]; return e }

func (d *Router) cacheEntries(q CachePageQuery) (*CachePage, error) {
	if q.Limit <= 0 || q.Limit > 128 || q.Slot >= MaxSlotNum || q.DB >= int(d.config.BackendNumberDatabases) {
		return nil, fmt.Errorf("invalid cache query")
	}
	c := d.hotKeyCache
	c.rules.mu.Lock()
	defer c.rules.mu.Unlock()
	if c.rules.closed {
		return nil, fmt.Errorf("cache closed")
	}
	now := time.Now()
	c.expireRulesLocked(now)
	if c.rules.revision == "" {
		c.rules.revision = rand.Text()
	}
	out := &CachePage{Revision: c.rules.revision, CapturedAt: now.UnixMilli(), Entries: []CacheEntry{}}
	var count int
	h := make(cacheEntryHeap, 0, q.Limit)
	for i := range c.shards {
		sh := &c.shards[i]
		sh.mu.RLock()
		for k, e := range sh.entries {
			if e.sequence <= q.After || q.DB >= 0 && int(k.database) != q.DB || q.Slot >= 0 && int(e.slot) != q.Slot || now.UnixNano() >= e.expireAt || e.slotVersion != d.slotVersions[e.slot].Int64() {
				continue
			}
			count++
			if len(h) < q.Limit {
				heap.Push(&h, e)
			} else if e.sequence < h[0].sequence {
				h[0] = e
				heap.Fix(&h, 0)
			}
		}
		sh.mu.RUnlock()
	}
	slices.SortFunc(h, func(a, b *hotKeyCacheEntry) int { return cmp.Compare(a.sequence, b.sequence) })
	for _, e := range h {
		v := CacheEntry{ID: strconv.FormatUint(e.sequence, 10), DB: e.key.database, Slot: int(e.slot),
			Fingerprint: TrafficFingerprint(c.budget.salt, []byte(e.key.key)), ValueBytes: len(e.resp.Value), Charge: e.charge,
			RemainingMS: (e.expireAt - now.UnixNano() + int64(time.Millisecond) - 1) / int64(time.Millisecond), Hits: e.hits.Load()}
		if e.rule != nil {
			v.RuleID = e.rule.meta.ID
		}
		out.Entries = append(out.Entries, v)
	}
	if count > len(h) {
		out.Next = out.Entries[len(h)-1].ID
	}
	out.Usage = c.usage()
	return out, nil
}

func (s *apiServer) CacheEntries(w http.ResponseWriter, r *http.Request) {
	if e := s.verifyXAuth(r); e != nil {
		s.writeError(w, e)
		return
	}
	q, e := ParseCachePage(r.URL.Query())
	if e != nil {
		s.writeError(w, e)
		return
	}
	v, e := s.proxy.router.cacheEntries(q)
	if e != nil {
		s.writeError(w, e)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	s.writeJSON(w, v)
}

func (c *ApiClient) CacheEntries(q CachePageQuery) (*CachePage, error) {
	path := c.encodeURL("/api/proxy/cache-entries/%s", c.xauth)
	v := new(CachePage)
	return v, rpc.ApiGetJsonWithTimeout(path+"?"+q.encode(), v, c.timeout)
}

type CacheClearResult struct {
	Removed int64 `json:"removed"`
	Bytes   int64 `json:"bytes"`
}

func (u CacheRuleChange) clearing() bool {
	return u.Operation == "clear_all" || u.Operation == "clear_entry" || u.Operation == "clear_key"
}
func (u CacheRuleChange) validateClear() error {
	if !u.ConfirmClear || u.ExpectedRevision == "" || u.DB < 0 || u.ID != "" || u.TTLMS != 0 || u.AcceptStale || len(u.Ticket) != 0 || u.ExpiresMS != 0 || u.Fingerprint != "" {
		return fmt.Errorf("请确认清理范围和规则版本")
	}
	switch u.Operation {
	case "clear_all":
		if u.DB == 0 && len(u.Key) == 0 && u.EntryID == "" {
			return nil
		}
	case "clear_entry":
		if n, e := strconv.ParseUint(u.EntryID, 10, 64); e == nil && n > 0 && len(u.Key) == 0 {
			return nil
		}
	case "clear_key":
		if len(u.Key) > 0 && len(u.Key) <= 512 && u.EntryID == "" {
			return nil
		}
	}
	return fmt.Errorf("清理范围无效")
}

// 调用者持有 rules.mu。清理前后推进版本以取消在途回填，规则和累计统计不变。
func (c *HotKeyCache) clearValues(u CacheRuleChange) *CacheClearResult {
	result := new(CacheClearResult)
	c.budget.clearing.Store(true)
	defer c.budget.clearing.Store(false)
	c.version.Incr()
	defer c.version.Incr()
	seq, _ := strconv.ParseUint(u.EntryID, 10, 64)
	target := hotKeyCacheKey{database: u.DB, key: string(u.Key)}
	drop := func(sh *hotKeyCacheShard, e *hotKeyCacheEntry) {
		c.invalidateEntryLocked(sh, e)
		result.Removed++
		result.Bytes += e.charge
		e.release()
	}
	if u.Operation == "clear_key" {
		sh := c.shard(target)
		sh.mu.Lock()
		if e := sh.entries[target]; e != nil {
			drop(sh, e)
		}
		sh.mu.Unlock()
	} else {
		for i := range c.shards {
			sh := &c.shards[i]
			sh.mu.Lock()
			for k, e := range sh.entries {
				if u.Operation == "clear_all" || k.database == u.DB && seq == e.sequence {
					drop(sh, e)
				}
			}
			sh.mu.Unlock()
		}
	}
	c.invalidations.Add(result.Removed)
	return result
}
