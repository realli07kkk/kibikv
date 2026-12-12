package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
)

func newTemporaryCacheRule(t *testing.T, d *Router, key string, db int32, n int) CacheRuleChange {
	t.Helper()
	v, err := d.cacheRules(nil)
	if err != nil {
		t.Fatal(err)
	}
	return CacheRuleChange{Operation: "add", ID: fmt.Sprintf("%032x", n), Key: []byte(key), DB: db, TTLMS: 1000,
		ExpectedRevision: v.Revision, AcceptStale: true, ExpiresMS: time.Now().Add(time.Minute).UnixMilli()}
}

func TestCacheRuleLeaseAndInvalidation(t *testing.T) {
	backend := hotKeyWireServer(t)
	cfg := newProxyConfig()
	cfg.BackendNumberDatabases = 2
	cfg.HotKeyCacheKeys = []string{"disabled-static"}
	d := newHotKeyCacheTestRouter(t, cfg, backend.Addr(), "empty", "disabled-static", "second")
	d.Start()
	defer d.Close()
	u := newTemporaryCacheRule(t, d, "empty", 0, 1)
	u.AcceptStale = false
	if _, err := d.cacheRules(&u); err == nil {
		t.Fatal("accepted without consent")
	}
	u.AcceptStale = true
	a, err := d.cacheRules(&u)
	if err != nil || len(a.Rules) != 1 || a.Rules[0].DB != 0 {
		t.Fatal(a, err)
	}
	if _, err := d.cacheRules(&u); err == nil {
		t.Fatal("stale revision")
	}
	if d.hotKeyCacheToken(1, u.Key).ok || d.hotKeyCacheToken(0, []byte("disabled-static")).ok {
		t.Fatal("scope leak")
	}
	if d.cacheNeedsDecode(0, "GET", 0, []byte("second")) || !d.cacheNeedsDecode(0, "GET", 0, u.Key) {
		t.Fatal("raw path")
	}
	w := newWireSession(t, d, nil)
	for range 2 {
		if got := w.roundTrip(rawRespCommand("GET", "empty")); string(got) != "$0\r\n\r\n" {
			t.Fatalf("empty value changed: %q", got)
		}
	}
	v, _ := d.cacheRules(nil)
	if v.Rules[0].Hits != 1 || v.Rules[0].Stores != 1 || v.Rules[0].Misses != 1 {
		t.Fatal(v)
	}
	if n := d.hotKeyCacheInvalidateRemote(1, [][]byte{u.Key}); n != 0 {
		t.Fatal("foreign db")
	}
	if n := d.hotKeyCacheInvalidateRemote(0, [][]byte{u.Key}); n != 1 {
		t.Fatal("remote invalidation")
	}
	tok := d.hotKeyCacheToken(0, u.Key)
	d.hotKeyCacheStore(tok, redis.NewBulkBytes(make([]byte, 65537)))
	if _, _, ok := d.hotKeyCacheLookup(0, u.Key); ok {
		t.Fatal("oversize")
	}
	d.hotKeyCacheStore(tok, redis.NewBulkBytes([]byte("private")))
	if _, _, ok := d.hotKeyCacheLookup(0, u.Key); !ok {
		t.Fatal("cache miss")
	}
	u.Operation = "revoke"
	u.ExpectedRevision = v.Revision
	off, err := d.cacheRules(&u)
	if err != nil || d.hotKeyCacheEnabled() || d.hotKeyCache.Stats().Entries != 0 || len(off.History) != 1 || off.History[0].Invalidations != 1 || off.History[0].Skipped != 1 {
		t.Fatal(off, err)
	}
	u = newTemporaryCacheRule(t, d, "empty", 0, 2)
	u.ExpiresMS = time.Now().Add(100 * time.Millisecond).UnixMilli()
	if _, err := d.cacheRules(&u); err != nil {
		t.Fatal(err)
	}
	d.hotKeyCacheStore(tok, redis.NewBulkBytes([]byte("stale")))
	if _, _, ok := d.hotKeyCacheLookup(0, u.Key); ok {
		t.Fatal("retired generation backfilled")
	}
	d.hotKeyCacheStore(d.hotKeyCacheToken(0, u.Key), redis.NewBulkBytes([]byte("new")))
	waitUntil(t, func() bool { return !d.hotKeyCacheEnabled() && d.hotKeyCache.Stats().Entries == 0 })
	expired, _ := d.cacheRules(nil)
	payload, _ := json.Marshal(expired)
	if len(expired.History) != 2 || expired.History[1].Status != "expired" || bytes.Contains(payload, u.Key) || bytes.Contains(payload, []byte("private")) {
		t.Fatal(string(payload))
	}
}

func TestCacheRuleACLAndWriteThrough(t *testing.T) {
	cfg := newProxyConfig()
	cfg.CodisACLEnabled = true
	var deny atomic.Bool
	var calls atomic.Int64
	backend := redistest.NewServer(t, func(args []string) *redis.Resp {
		switch strings.ToUpper(args[0]) {
		case "AUTH", "SELECT", "SET":
			return redistest.OK()
		case "ACL":
			if deny.Load() {
				return redistest.Bulk("not authorized")
			}
			return redistest.OK()
		case "GET":
			calls.Add(1)
			return redistest.Bulk("cached")
		}
		return redistest.Error("ERR unexpected")
	})
	s, addr := openStartedProxy(t, cfg)
	defer s.Close()
	aclInstallAppRO(t, s)
	fillProxySlotForKey(t, s, []byte("hot:key"), backend.Addr())
	u := newTemporaryCacheRule(t, s.router, "hot:key", 0, 1)
	if _, err := s.router.cacheRules(&u); err != nil {
		t.Fatal(err)
	}
	c := dialProxy(t, addr)
	defer c.Close()
	if !proxyCall(t, c, "AUTH", "app_ro", "secret").IsString() {
		t.Fatal("cannot auth")
	}
	for range 2 {
		if got := proxyCall(t, c, "GET", "hot:key"); string(got.Value) != "cached" {
			t.Fatal(got)
		}
	}
	deny.Store(true)
	for _, op := range []string{"GET", "MGET"} {
		if got := proxyCall(t, c, op, "hot:key"); !got.IsError() || !strings.HasPrefix(string(got.Value), "NOPERM") {
			t.Fatal(op, got)
		}
	}
	v, _ := s.router.cacheRules(nil)
	if calls.Load() != 1 || v.Rules[0].Hits != 1 {
		t.Fatal(calls.Load(), v)
	}
	deny.Store(false)
	if got := proxyCall(t, c, "MGET", "hot:key", "hot:key"); len(got.Array) != 2 {
		t.Fatal(got)
	}
	if got := proxyCall(t, c, "SET", "hot:key", "v"); got.IsError() {
		t.Fatal(got)
	}
	proxyCall(t, c, "GET", "hot:key")
	if calls.Load() != 2 {
		t.Fatal("did not invalidate")
	}
}

func TestCacheRuleSlotAndConcurrentRevoke(t *testing.T) {
	key := "name\x00\xff"
	backend := hotKeyWireServer(t)
	d := newHotKeyCacheTestRouter(t, newProxyConfig(), backend.Addr(), key)
	defer d.Close()
	u := newTemporaryCacheRule(t, d, key, 0, 1)
	if _, err := d.cacheRules(&u); err != nil {
		t.Fatal(err)
	}
	old := d.hotKeyCacheToken(0, u.Key)
	d.hotKeyCacheStore(old, redis.NewBulkBytes([]byte("old")))
	slot := &models.Slot{Id: old.slot, BackendAddr: backend.Addr(), Locked: true, ForwardMethod: models.ForwardSync}
	if err := d.FillSlot(slot); err != nil {
		t.Fatal(err)
	}
	if d.hotKeyCacheToken(0, u.Key).ok {
		t.Fatal("locked slot")
	}
	slot.Locked = false
	if err := d.FillSlot(slot); err != nil {
		t.Fatal(err)
	}
	d.hotKeyCacheStore(old, redis.NewBulkBytes([]byte("old")))
	if _, _, ok := d.hotKeyCacheLookup(0, u.Key); ok {
		t.Fatal("old slot token")
	}
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			for range 1000 {
				t := d.hotKeyCacheToken(0, u.Key)
				d.hotKeyCacheStore(t, redis.NewBulkBytes([]byte("a")))
				if e, _, ok := d.hotKeyCacheLookupEntry(0, u.Key); ok {
					e.release()
				}
			}
		})
	}
	for i := range 30 {
		v, _ := d.cacheRules(nil)
		if len(v.Rules) != 0 {
			revoke := CacheRuleChange{ID: v.Rules[0].ID, Operation: "revoke", ExpectedRevision: v.Revision}
			if _, e := d.cacheRules(&revoke); e != nil {
				t.Fatal(e)
			}
		}
		next := newTemporaryCacheRule(t, d, key, 0, i+2)
		if _, e := d.cacheRules(&next); e != nil {
			t.Fatal(e)
		}
	}
	wg.Wait()
	d.hotKeyCache.closeRules()
	if d.hotKeyCache.Stats().Entries != 0 {
		t.Fatal(d.hotKeyCache.Stats())
	}
}

func TestCacheRuleRenewResetsEntries(t *testing.T) {
	be := hotKeyWireServer(t)
	d := newHotKeyCacheTestRouter(t, newProxyConfig(), be.Addr(), "renew")
	d.Start()
	defer d.Close()
	u := newTemporaryCacheRule(t, d, "renew", 0, 7)
	v, err := d.cacheRules(&u)
	if err != nil {
		t.Fatal(err)
	}
	old := d.hotKeyCacheToken(0, u.Key)
	d.hotKeyCacheStore(old, redis.NewBulkBytes([]byte("value")))
	if _, _, hit := d.hotKeyCacheLookup(0, u.Key); !hit {
		t.Fatal("entry missing")
	}
	change := CacheRuleChange{Operation: "renew", ID: u.ID, ExpectedRevision: v.Revision, DB: 0, AcceptStale: true, TTLMS: 50, ExpiresMS: time.Now().Add(5 * time.Minute).UnixMilli()}
	updated, e := d.cacheRules(&change)
	if e != nil || updated.Rules[0].Stores != 1 || updated.Rules[0].TTLMS != 50 || updated.Rules[0].StartedMS != v.Rules[0].StartedMS {
		t.Fatal(e, updated)
	}
	d.hotKeyCacheStore(old, redis.NewBulkBytes([]byte("stale")))
	if _, _, hit := d.hotKeyCacheLookup(0, u.Key); hit {
		t.Fatal("renew accepted an old lease")
	}
	if _, e := d.cacheRules(&change); e == nil {
		t.Fatal("stale retry")
	}
}
