package proxy

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
)

func crossTestConfig(c *Config) {
	c.CrossSlotSetsEnabled = true
	c.CrossSlotTouchEnabled = true
	c.ProxyRawPassthrough = true
}

func setPage(cursor string, values ...string) *redis.Resp {
	return arrayReply(bulkReply(cursor), redis.NewArray(queryArgs(values...)))
}

func TestCrossSlotLimits(t *testing.T) {
	for _, bad := range []func(*Config){
		func(c *Config) { c.CrossSlotMaxKeys = 65 }, func(c *Config) { c.CrossSlotMaxPrimaries = -1 },
		func(c *Config) { c.CrossSlotMaxResults = 0 }, func(c *Config) { c.CrossSlotConcurrency = 17 },
		func(c *Config) { c.CrossSlotMaxBytes = 65535 }, func(c *Config) { c.CrossSlotTimeout.Set(time.Minute) },
	} {
		c := newProxyConfig()
		crossTestConfig(c)
		bad(c)
		if c.Validate() == nil {
			t.Fatal("unsafe limit")
		}
	}
	a := redistest.NewServer(t, func(a []string) *redis.Resp {
		if a[0] == "SSCAN" {
			if a[1] == "large" {
				return setPage("0", strings.Repeat("m", 65536))
			}
			if a[1] == "bad" {
				return setPage("1", "never ends")
			}
			return setPage("0", "a", "b", "a")
		}
		if a[0] == "TOUCH" {
			return intReply(5)
		}
		return redistest.OK()
	})
	b := redistest.NewServer(t, nil)
	d := newTestRouterWith(t, a.Addr(), func(c *Config) {
		crossTestConfig(c)
		c.CrossSlotMaxResults = 1
		c.CrossSlotMaxPrimaries = 1
		c.CrossSlotMaxBytes = 64 << 10
		c.CrossSlotMaxKeys = 2
	})
	fillStreamSlot(t, d, "second", &models.Slot{BackendAddr: b.Addr()})
	s := &Session{config: d.config}
	for _, args := range [][]string{
		{"key or request", "SINTER", "one", "two", "three"},
		{"primary limit", "SUNION", "one", "second"},
		{"result limit", "SUNION", "one", "two"},
		{"memory budget", "SINTER", "large", "two"},
		{"cursor", "SINTER", "bad", "two"},
		{"invalid TOUCH", "TOUCH", "one", "two"},
		{"invalid cardinality", "SINTERCARD", "2", "one", "two", "LIMIT", "-1"},
		{"invalid cardinality", "SINTERCARD", "2", "one", "two", "unknown", "5"},
		{"CROSSSLOT", "SINTERSTORE", "one", "two"}, {"CROSSSLOT", "SMOVE", "a", "b", "k"},
	} {
		streamRespErrorContains(t, streamCall(t, s, d, args[1:]...), args[0])
	}
	if v := streamCall(t, s, d, "SINTERCARD", "2", "one", "two"); string(v.Value) != "2" {
		t.Fatal(v)
	}
	fillStreamSlot(t, d, "one", &models.Slot{BackendAddr: a.Addr(), MigrateFrom: b.Addr()})
	streamRespErrorContains(t, streamCall(t, s, d, "SINTER", "one", "two"), "TRYAGAIN")
	if d.crossActive.Load() != 0 || len(b.Commands()) != 0 {
		t.Fatal(b.Commands())
	}
	for i := range d.slots {
		if d.slots[i].inflightTotal() != 0 {
			t.Fatal("leaked slot", i)
		}
	}
}

func TestCrossSlotTimeoutAndTopologyFence(t *testing.T) {
	for _, timeout := range []bool{false, true} {
		entered, resume := make(chan struct{}, 1), make(chan struct{})
		srv := redistest.NewServer(t, func(a []string) *redis.Resp {
			if a[0] == "SSCAN" {
				select {
				case entered <- struct{}{}:
				default:
				}
				select {
				case <-resume:
				case <-time.After(4 * time.Second):
				}
				return setPage("0", "a")
			}
			return redistest.OK()
		})
		d := newTestRouterWith(t, srv.Addr(), func(c *Config) {
			crossTestConfig(c)
			c.CrossSlotConcurrency = 1
			if timeout {
				c.CrossSlotTimeout.Set(200 * time.Millisecond)
			}
		})
		out := make(chan *redis.Resp, 1)
		run := func() *redis.Resp {
			r := &Request{OpStr: "SUNION", Multi: queryArgs("SUNION", "a", "b")}
			return d.crossSlot(r, r.Multi[1:])
		}
		start := time.Now()
		go func() { out <- run() }()
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			t.Fatal("no scan")
		}
		streamRespErrorContains(t, run(), "BUSY")
		if !timeout {
			done := make(chan error, 1)
			id := int(Hash([]byte("a")) % MaxSlotNum)
			go func() { done <- d.FillSlot(&models.Slot{Id: id, BackendAddr: srv.Addr(), Locked: true}) }()
			waitUntil(t, func() bool { return d.slots[id].state.Load().locked })
			select {
			case <-done:
				t.Fatal("migration bypassed active query")
			default:
			}
			close(resume)
			streamRespErrorContains(t, <-out, "TRYAGAIN")
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		} else {
			streamRespErrorContains(t, <-out, "timed out")
			close(resume)
			if time.Since(start) > 2*time.Second {
				t.Fatal("deadline not enforced")
			}
		}
		if d.crossActive.Load() != 0 {
			t.Fatal("task leaked")
		}
	}
}

func TestCrossSlotACLAndCommandControl(t *testing.T) {
	var deny atomic.Bool
	deny.Store(true)
	be := redistest.NewServer(t, func(a []string) *redis.Resp {
		switch a[0] {
		case "ACL":
			if deny.Load() {
				return redistest.Bulk("forbidden")
			}
		case "SSCAN":
			return setPage("0", "a")
		}
		return redistest.OK()
	})
	d := newTestRouterWith(t, be.Addr(), func(c *Config) { crossTestConfig(c); c.CodisACLEnabled = true })
	if e := d.SetACL(aclTestACL(1, true, "app_ro", "secret")); e != nil {
		t.Fatal(e)
	}
	s := &Session{config: d.config}
	s.setACLIdentity(aclTestIdentity(1))
	streamRespErrorContains(t, streamCall(t, s, d, "SINTER", "k", "private"), "NOPERM")
	if be.CountCommand("SSCAN") != 0 || !commandExists(be.Commands(), []string{"ACL", "DRYRUN", "app_ro", "SINTER", "k", "private"}) {
		t.Fatal("missing preflight")
	}
	deny.Store(false)
	p, e := compileCommandPolicy([]byte(`[{"id":"protect","mode":"enforce","action":"deny","commands":["SINTER"],"match":{"key":"private"}}]`))
	if e != nil {
		t.Fatal(e)
	}
	p.install(d, "")
	streamRespErrorContains(t, streamCall(t, s, d, "SINTER", "k", "private"), commandDenied)
	if v := streamCall(t, s, d, "SINTER", "k", "other"); len(v.Array) != 1 {
		t.Fatal(v)
	}
	if !commandExists(be.Commands(), []string{"AUTH", "app_ro", "secret"}) || be.CountCommand("SSCAN") != 2 || be.CountCommand("ACL") != 2 {
		t.Fatal("data access identity")
	}
	r := &Request{OpStr: "SUNION", Multi: queryArgs("SUNION", "a", "b"), readRule: &readRule{ReadRoute: ReadRoute{Route: "replica_only"}}}
	streamRespErrorContains(t, d.crossSlot(r, r.Multi[1:]), "require primaries")
}

func TestCrossSlotReactor(t *testing.T) {
	srv := redistest.NewServer(t, func(a []string) *redis.Resp {
		switch a[0] {
		case "SSCAN":
			if a[2] == "0" {
				return setPage("8", "a", "a")
			}
			return setPage("0", "a", "b")
		case "SINTER":
			return arrayReply(bulkReply("native"))
		case "TOUCH":
			return intReply(int64(len(a) - 1))
		}
		return redistest.OK()
	})
	d := newReactorTestRouter(t, srv.Addr(), crossTestConfig)
	_, addr := startReactorEngine(t, d, reactorOptions{})
	c := dialReactorTest(t, addr)
	c.send("SINTER", "{a}1", "{a}2")
	c.send("SUNION", "a", "a", "b")
	c.send("TOUCH", "a", "b", "a")
	if v := c.reply(); len(v.Array) != 1 || string(v.Array[0].Value) != "native" {
		t.Fatal(v)
	}
	if n := len(c.reply().Array); n != 2 {
		t.Fatal(n)
	}
	if c.replyValue() != "3" || srv.CountCommand("SSCAN") != 4 || srv.CountCommand("TOUCH") != 1 {
		t.Fatal(srv.Commands())
	}
}
