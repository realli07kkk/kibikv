package proxy

import (
	"bytes"
	"encoding/json"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

func TestCacheBudgetAccounting(t *testing.T) {
	c := newShardCacheForTest(t, 64, time.Hour)
	k := hotKeyTestKey(1)
	c.store(k, 1, []byte("a"), 0)
	first := c.usage().Resident
	if first < 1 || first >= 4096 {
		t.Fatal("small key held slab", first)
	}
	c.budget.maxBytes = first * 2
	c.store(hotKeyTestKey(2), 2, []byte("b"), 0)
	if v := c.usage(); v.Entries != 2 || v.Resident != first*2 {
		t.Fatal(v)
	}
	c.store(k, 1, []byte("slightly larger"), 0)
	v := c.usage()
	if v.Entries != 1 || v.Resident <= first || v.Resident > v.Budget || c.Stats().Evictions != 1 {
		t.Fatal(v, c.Stats())
	}
	c.store(k, 1, make([]byte, 1024), 0)
	if c.usage().Rejected != 1 || c.usage().Resident != v.Resident {
		t.Fatal("oversize evicted existing entry")
	}
	c.store(k, 1, []byte("z"), 0)
	if c.usage().Resident != first {
		t.Fatal(c.usage())
	}
	if _, ok := getResp(c, k, int64(time.Hour)); ok || c.usage().Resident != 0 {
		t.Fatal("expiry didn't release bytes")
	}
	c.store(k, 1, []byte("z"), 0)
	c.invalidateSlot(1)
	if c.usage().Resident != 0 {
		t.Fatal("slot invalidation", c.usage())
	}
	c.store(k, 1, []byte("z"), 0)
	c.invalidateDatabase(0)
	if c.usage().Resident != 0 {
		t.Fatal("DB invalidation")
	}
}

func TestCacheBudgetConcurrent(t *testing.T) {
	c := newShardCacheForTest(t, 10, time.Hour)
	c.budget.maxBytes = 2048
	var wg sync.WaitGroup
	for j := range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 1500 {
				k := hotKeyTestKey((i + j) % 23)
				switch (i + j) % 7 {
				case 0:
					c.invalidateKey(0, []byte(k.key))
				case 1:
					c.invalidateDatabase(0)
				case 2:
					if e, ok := c.acquireEntry(k, 0, 0); ok {
						e.release()
					}
				default:
					c.store(k, i%MaxSlotNum, make([]byte, i%80), 0)
				}
				if n := c.budget.resident.Load(); n < 0 || n > c.budget.maxBytes {
					t.Errorf("out of budget %d", n)
					return
				}
			}
		}()
	}
	wg.Wait()
	var used, count int64
	for i := range c.shards {
		sh := &c.shards[i]
		for _, e := range sh.entries {
			used += e.charge
			count++
		}
		for j, e := range sh.clock {
			if e != nil && (sh.entries[e.key] != e || e.clockIndex != j) {
				t.Fatal("retained an old entry")
			}
		}
	}
	if u := c.usage(); u.Resident != used || u.Entries != count {
		t.Fatal(u, used, count)
	}
}

func TestCachePageAndClear(t *testing.T) {
	cfg := newHotKeyCacheTestConfig("hot", "hot2")
	cfg.HotKeyCacheTTL.Set(time.Minute)
	cfg.BackendNumberDatabases = 2
	d := newHotKeyCacheTestRouter(t, cfg, hotKeyWireServer(t).Addr(), "hot", "hot2", "private-key")
	d.Start()
	defer d.Close()
	u := newTemporaryCacheRule(t, d, "private-key", 1, 1)
	u.TTLMS = 5000
	if _, e := d.cacheRules(&u); e != nil {
		t.Fatal(e)
	}
	tok := d.hotKeyCacheToken(0, []byte("hot"))
	for _, item := range []hotKeyCacheToken{tok, d.hotKeyCacheToken(1, u.Key), d.hotKeyCacheToken(0, []byte("hot2"))} {
		d.hotKeyCacheStore(item, redis.NewBulkBytes([]byte("private-value")))
	}
	query, _ := ParseCachePage(url.Values{"limit": {"1"}})
	page, e := d.cacheEntries(query)
	if e != nil || len(page.Entries) != 1 || page.Next == "" || page.Usage.Entries != 3 {
		t.Fatal(page, e)
	}
	first := page.Entries[0]
	if first.ID != page.Next || first.DB != 0 || first.RuleID != "" || first.RemainingMS <= 0 || first.RemainingMS > 60000 {
		t.Fatal(first)
	}
	q, e := ParseCachePage(url.Values{"after": {page.Next}, "db": {"1"}})
	if e != nil {
		t.Fatal(e)
	}
	other, e := d.cacheEntries(q)
	if e != nil || len(other.Entries) != 1 || other.Entries[0].RuleID != u.ID || other.Next != "" {
		t.Fatal(other, e)
	}
	if b, _ := json.Marshal(other); bytes.Contains(b, []byte("private-")) {
		t.Fatal("data leak", string(b))
	}
	for _, q := range []url.Values{{"limit": {"0"}}, {"limit": {"129"}}, {"after": {"-1"}}, {"slot": {"1024"}}, {"db": {"1", "2"}}} {
		if _, e := ParseCachePage(q); e == nil {
			t.Fatal(q)
		}
	}
	clear := CacheRuleChange{Operation: "clear_entry", ExpectedRevision: page.Revision, EntryID: first.ID, DB: first.DB}
	if _, e := d.cacheRules(&clear); e == nil {
		t.Fatal("unconfirmed deletion")
	}
	clear.ConfirmClear = true
	v, e := d.cacheRules(&clear)
	if e != nil || v.Cleared.Removed != 1 || v.Cleared.Bytes != first.Charge || len(v.Rules) != 1 || v.Usage.Entries != 2 {
		t.Fatal(v, e)
	}
	if _, e := d.cacheRules(&clear); e == nil {
		t.Fatal("clear replay")
	}
	d.hotKeyCacheStore(tok, redis.NewBulkBytes([]byte("late")))
	if _, _, ok := d.hotKeyCacheLookup(0, []byte("hot")); ok {
		t.Fatal("old static token filled after clear")
	}
	d.hotKeyCacheStore(d.hotKeyCacheToken(0, []byte("hot")), redis.NewBulkBytes([]byte("new")))
	clear.ExpectedRevision = v.Revision
	v, e = d.cacheRules(&clear)
	if e != nil || v.Cleared.Removed != 0 || v.Usage.Entries != 3 {
		t.Fatal("deleted refill", v, e)
	}
	clear = CacheRuleChange{Operation: "clear_key", DB: 1, Key: u.Key, ExpectedRevision: v.Revision, ConfirmClear: true}
	v, e = d.cacheRules(&clear)
	if e != nil || v.Cleared.Removed != 1 || v.Rules[0].Invalidations != 1 {
		t.Fatal(v, e)
	}
	clear = CacheRuleChange{Operation: "clear_all", ExpectedRevision: v.Revision, ConfirmClear: true}
	v, e = d.cacheRules(&clear)
	if e != nil || v.Cleared.Removed != 2 || len(v.Rules) != 1 || v.Usage.Resident != 0 {
		t.Fatal(v, e)
	}
	d.hotKeyCacheStore(d.hotKeyCacheToken(1, u.Key), redis.NewBulkBytes([]byte("refill")))
	if d.hotKeyCache.usage().Entries != 1 {
		t.Fatal("no refill after clearing")
	}
}

func TestCacheBudgetSavings(t *testing.T) {
	cfg := newHotKeyCacheTestConfig("hot", "hot2")
	cfg.HotKeyCacheTTL.Set(time.Minute)
	d := newHotKeyCacheTestRouter(t, cfg, hotKeyWireServer(t).Addr(), "hot", "hot2")
	d.Start()
	defer d.Close()
	w := newWireSession(t, d, nil)
	w.roundTrip(rawRespCommand("GET", "hot"))
	w.roundTrip(rawRespCommand("GET", "hot"))
	w.roundTrip(rawRespCommand("MGET", "hot", "hot2"))
	w.roundTrip(rawRespCommand("MGET", "hot", "hot2"))
	u := d.hotKeyCache.usage()
	if u.Avoided != 2 || u.ServedKeys != 4 || u.ServedBytes != 3*9+10 {
		t.Fatal(u)
	}
}
