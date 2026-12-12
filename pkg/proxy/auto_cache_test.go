package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
)

const autoTestRule = `{"id":"demo","mode":"enforce","targets":["p"],"db":0,"prefix":"hot:","window_seconds":5,"min_reads":4,"max_writes":0,"min_hit_percent":25,"ttl_ms":3000,"max_value_bytes":64,"max_keys":2,"accept_stale":true}`

func autoTestPolicy(rule string, rev int64) models.Policy {
	return models.Policy{Kind: AutoCachePolicy, Revision: rev, Rules: json.RawMessage("[" + rule + "]")}
}
func autoTestInstall(t *testing.T, d *Router, token string) *autoProgram {
	t.Helper()
	if e := d.applyPolicy(token, autoTestPolicy(autoTestRule, 1)); e != nil {
		t.Fatal(e)
	}
	p := d.hotKeyCache.auto.Load()
	d.hotKeyCache.rules.mu.Lock()
	p.timer.Stop()
	d.hotKeyCache.rules.mu.Unlock()
	return p
}
func autoTestTick(p *autoProgram) AutoCacheStats {
	p.cache.rules.mu.Lock()
	defer p.cache.rules.mu.Unlock()
	now := time.Now()
	for _, r := range p.rules {
		r.next = now
	}
	p.evaluate(now)
	return *p.counters()[0].Automatic
}
func autoTestConfig(c *Config) {
	c.HotKeyCacheBroadcastEnabled = true
	c.BackendNumberDatabases = 1
}
func autoTestEnable(p *autoProgram) {
	p.owner.hotKeyCacheBroadcast.SetSource("p", "test")
	p.owner.hotKeyCacheBroadcast.SetTopomAdminAddr("127.0.0.1:0")
	p.until.Store(time.Now().Add(10 * time.Second).UnixMilli())
}

func TestAutoCacheValidation(t *testing.T) {
	if e := ValidatePolicy(AutoCachePolicy, autoTestPolicy(autoTestRule, 1).Rules); e != nil {
		t.Fatal(e)
	}
	for _, bad := range []string{
		strings.Replace(autoTestRule, "true", "false", 1), strings.Replace(autoTestRule, `"db":0,`, "", 1),
		strings.Replace(autoTestRule, "hot:", "", 1), strings.Replace(autoTestRule, `"max_writes":0`, `"max_writes":2`, 1),
		strings.Replace(autoTestRule, "3000", "5001", 1), autoTestRule + "," + strings.Replace(autoTestRule, "demo", "demo2", 1),
	} {
		if e := ValidatePolicy(AutoCachePolicy, autoTestPolicy(bad, 1).Rules); e == nil {
			t.Fatal("accepted", bad)
		}
	}
}

func TestAutoCacheEngines(t *testing.T) {
	for _, reactor := range []bool{false, true} {
		for _, raw := range []bool{false, true} {
			t.Run(fmt.Sprintf("reactor=%t/raw=%t", reactor, raw), func(t *testing.T) {
				be := hotKeyWireServer(t)
				configure := func(c *Config) { autoTestConfig(c); c.ProxyRawPassthrough = raw }
				var d *Router
				var addr string
				if reactor {
					d = newReactorTestRouter(t, be.Addr(), configure)
					_, addr = startReactorEngine(t, d, reactorOptions{})
				} else {
					cfg := newProxyConfig()
					configure(cfg)
					cfg.ProxyAddr = "127.0.0.1:0"
					s, a := openStartedProxy(t, cfg)
					defer s.Close()
					d, addr = s.router, a
					fillProxySlotForKey(t, s, []byte("hot:private"), be.Addr())
				}
				p := autoTestInstall(t, d, "p")
				a := dialReactorTest(t, addr)
				get := func() {
					a.send("GET", "hot:private")
					if got := a.replyValue(); got != "value-hot:private" {
						t.Fatal(got)
					}
				}
				for range 4 {
					get()
				}
				if v := autoTestTick(p); v.State != "waiting" || v.Eligible != 0 {
					t.Fatal(v)
				}
				autoTestEnable(p)
				for range 4 {
					get()
				}
				if v := autoTestTick(p); v.Eligible != 1 || v.Admitted != 1 {
					t.Fatal(v, p.counters())
				}
				get()
				get()
				a.send("MGET", "hot:private", "hot:private")
				if got := a.reply(); !got.IsArray() || len(got.Array) != 2 || string(got.Array[1].Value) != "value-hot:private" {
					t.Fatal(got)
				}
				if v := autoTestTick(p); v.Hits != 3 || v.Eligible != 1 || p.cache.usage().Avoided != 2 {
					t.Fatal(v, p.cache.usage())
				}
				view, _ := d.cacheEntries(CachePageQuery{Limit: 10, DB: -1, Slot: -1})
				if len(view.Entries) != 1 || view.Entries[0].RuleID != "auto:demo" {
					t.Fatal(view)
				}
				data, _ := json.Marshal([]any{view, p.counters()})
				if bytes.Contains(data, []byte("private")) {
					t.Fatal("unredacted key")
				}
				tok := d.hotKeyCacheToken(0, []byte("hot:private"))
				if v := autoTestTick(p); v.Retired != 1 || v.Reasons["cold"] != 1 || p.cache.usage().Entries != 0 {
					t.Fatal(v)
				}
				d.hotKeyCacheStore(tok, redis.NewBulkBytes([]byte("late")))
				if p.cache.usage().Entries != 0 {
					t.Fatal("old automatic claim refilled")
				}
			})
		}
	}
}

func TestAutoCacheExitsAndRemoteWrites(t *testing.T) {
	d := newTestRouterWith(t, hotKeyWireServer(t).Addr(), autoTestConfig)
	p := autoTestInstall(t, d, "p")
	autoTestEnable(p)
	k := []byte("hot:a")
	heat := func() {
		for range 5 {
			p.record(0, k, 3, false)
		}
	}
	heat()
	for range 4 {
		p.record(0, []byte("hot:large"), 65, false)
		p.record(0, []byte("hot:nil"), -1, false)
		p.record(0, []byte("outside"), 3, false)
	}
	p.record(0, k, 3, true)
	if v := autoTestTick(p); v.Eligible != 0 || v.SampledWrites != 1 || v.TooLarge != 4 {
		t.Fatal(v)
	}
	prime := func() {
		heat()
		if v := autoTestTick(p); v.Eligible != 1 {
			t.Fatal("no admission", v)
		}
		tok := d.hotKeyCacheToken(0, k)
		d.hotKeyCacheStore(tok, redis.NewBulkBytes([]byte("v")))
		if p.cache.usage().Entries != 1 {
			t.Fatal("failed to store")
		}
	}
	prime()
	if n := d.hotKeyCacheInvalidateRemote(0, [][]byte{k}); n != 1 {
		t.Fatal(n)
	}
	heat()
	if v := autoTestTick(p); v.Reasons["writes"] != 1 {
		t.Fatal(v)
	}
	prime()
	heat()
	if v := autoTestTick(p); v.Reasons["hit_rate"] != 1 || p.cache.usage().Entries != 0 {
		t.Fatal(v)
	}
	prime()
	d.hotKeyCacheInvalidateSlot(int(Hash(k) % MaxSlotNum))
	if v := autoTestTick(p); v.Reasons["slot"] != 1 {
		t.Fatal(v)
	}
	prime()
	p.cache.broadcastFault()
	if _, _, ok := d.hotKeyCacheLookup(0, k); ok {
		t.Fatal("hit during broadcast failure")
	}
	if v := autoTestTick(p); v.Reasons["waiting"] == 0 || p.cache.usage().Entries != 0 {
		t.Fatal(v)
	}
	peer := newTestRouterWith(t, hotKeyWireServer(t).Addr(), autoTestConfig)
	outside := autoTestInstall(t, peer, "other")
	autoTestEnable(outside)
	plan := hotKeyCacheInvalidationPlan{router: peer, database: 0, keys: [][]byte{k, k, []byte("elsewhere")}}
	if got := plan.broadcastKeys(); len(got) != 1 || !bytes.Equal(got[0], k) {
		t.Fatal("canary peer did not broadcast", got)
	}
	if v := autoTestTick(outside); v.State != "outside" || v.Eligible != 0 {
		t.Fatal(v)
	}
}

func TestAutoCacheObserveAndDisable(t *testing.T) {
	d := newTestRouterWith(t, hotKeyWireServer(t).Addr(), autoTestConfig)
	if err := d.applyPolicy("p", autoTestPolicy(strings.Replace(autoTestRule, "enforce", "observe", 1), 1)); err != nil {
		t.Fatal(err)
	}
	p := d.hotKeyCache.auto.Load()
	key := []byte("hot:observe")
	for range 10 {
		p.record(0, key, 1, false)
	}
	if v := autoTestTick(p); v.State != "observe" || v.Eligible != 0 || p.counters()[0].Automatic.Predicted != 1 || p.cache.configured(0, key) {
		t.Fatal(v)
	}
	if e := d.applyPolicy("p", autoTestPolicy("", 2)); e != nil || d.hotKeyCache.auto.Load() != nil {
		t.Fatal(e)
	}
}

func TestAutoCacheACL(t *testing.T) {
	var deny atomic.Bool
	var calls atomic.Int64
	be := redistest.NewServer(t, func(a []string) *redis.Resp {
		switch strings.ToUpper(a[0]) {
		case "AUTH", "SELECT":
			return redistest.OK()
		case "ACL":
			if deny.Load() {
				return redistest.Bulk("denied")
			}
			return redistest.OK()
		case "GET":
			calls.Add(1)
			return redistest.Bulk("auto-value")
		}
		return redistest.Error("ERR unexpected")
	})
	cfg := newProxyConfig()
	autoTestConfig(cfg)
	cfg.CodisACLEnabled = true
	s, addr := openStartedProxy(t, cfg)
	defer s.Close()
	aclInstallAppRO(t, s)
	fillProxySlotForKey(t, s, []byte("hot:secure"), be.Addr())
	p := autoTestInstall(t, s.router, "p")
	autoTestEnable(p)
	a := dialProxy(t, addr)
	defer a.Close()
	if !proxyCall(t, a, "AUTH", "app_ro", "secret").IsString() {
		t.Fatal("authentication")
	}
	for range 4 {
		proxyCall(t, a, "GET", "hot:secure")
	}
	if v := autoTestTick(p); v.Eligible != 1 {
		t.Fatal(v)
	}
	for range 2 {
		proxyCall(t, a, "GET", "hot:secure")
	}
	deny.Store(true)
	for _, op := range []string{"GET", "MGET"} {
		if got := proxyCall(t, a, op, "hot:secure"); !got.IsError() || !strings.HasPrefix(string(got.Value), "NOPERM") {
			t.Fatal("cache bypassed ACL", op, got)
		}
	}
	if calls.Load() != 5 {
		t.Fatal(calls.Load())
	}
}

func TestAutoCacheBroadcastBatchBytes(t *testing.T) {
	var count, calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req HotKeyCacheBroadcastRequest
		if e := json.NewDecoder(r.Body).Decode(&req); e != nil {
			t.Error(e)
		}
		n := 0
		for _, key := range req.Keys {
			n += len(key)
		}
		if n > 65536 || n == 0 {
			t.Errorf("wrong batch size %d", n)
		}
		count.Add(int64(len(req.Keys)))
		calls.Add(1)
		w.Write([]byte("{}"))
	}))
	defer server.Close()
	cfg := newProxyConfig()
	autoTestConfig(cfg)
	cfg.HotKeyCacheBroadcastTimeout.Set(time.Second)
	b := newHotKeyCacheBroadcastReporter(cfg, newHotKeyCache(cfg))
	defer b.Close()
	b.SetSource("token", "auth")
	b.SetTopomAdminAddr(strings.TrimPrefix(server.URL, "http://"))
	m := map[string][]byte{}
	for i := range 257 {
		k := fmt.Sprintf("hot:%0508d", i)
		m[k] = []byte(k)
	}
	b.flushPending(map[int32]map[string][]byte{0: m})
	if count.Load() != 257 || calls.Load() != 3 || b.stats.Stats().BroadcastFailures != 0 {
		t.Fatal(count.Load(), calls.Load())
	}
}
