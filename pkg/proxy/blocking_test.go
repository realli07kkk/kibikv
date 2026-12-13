package proxy

import (
	"strings"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
)

func TestBlockingCommandGuards(t *testing.T) {
	srv := redistest.NewServer(t, nil)
	d := newTestRouterWith(t, srv.Addr(), nil)
	s := &Session{config: d.config}
	for _, op := range []string{"BLPOP", "BRPOP", "BRPOPLPUSH", "BLMOVE", "BLMPOP", "BZPOPMAX", "BZPOPMIN", "BZMPOP"} {
		if e := s.handleRequest(&Request{Multi: queryArgs(op, "key", "0")}, d); e == nil || !strings.Contains(e.Error(), "not allowed") {
			t.Fatal(op, e)
		}
		if f := opTable[op].Flag; f.IsReadOnly() || f&FlagMirrorDeny == 0 {
			t.Fatal(op, f)
		}
		if _, ok := reactorSlowOps[op]; !ok {
			t.Fatal(op)
		}
	}
	streamRespErrorContains(t, streamCall(t, s, d, "XREAD", "BLOCK", "0", "STREAMS", "a", "0"), "unsupported blocking")
	cfg := *d.config
	cfg.BlockingCommandsEnabled = true
	enabled := NewRouter(&cfg)
	defer enabled.Close()
	fillStreamSlot(t, enabled, "k", &models.Slot{BackendAddr: srv.Addr(), Locked: true})
	s = &Session{config: &cfg}
	streamRespErrorContains(t, streamCall(t, s, enabled, "BLPOP", "k", "1"), "TRYAGAIN")
	fillStreamSlot(t, enabled, "k", &models.Slot{BackendAddr: srv.Addr(), MigrateFrom: srv.Addr()})
	streamRespErrorContains(t, streamCall(t, s, enabled, "BZPOPMIN", "k", "0"), "TRYAGAIN")
	for _, a := range [][]string{
		{"BRPOP", "a", "b", "1"}, {"BLMOVE", "x", "{x}", "RIGHT", "LEFT", "1"}, {"BZMPOP", "1", "2", "{a}", "b", "MAX"},
		{"XREAD", "BLOCK", "1", "STREAMS", "{a}", "a", "0", "0"},
	} {
		streamRespErrorContains(t, streamCall(t, s, enabled, a...), "CROSSSLOT")
	}
	for _, a := range [][]string{
		{"BRPOP", "a", "-1"}, {"BLPOP", "k", "NaN"}, {"BLPOP", "k", "1e100"}, {"BLMOVE", "k", "v", "1"},
		{"BZMPOP", "1", "99999999999999999999", "k", "MAX"}, {"BLMPOP", "0", "0", "a", "LEFT"}, {"BLMPOP", "0", "2", "a", "RIGHT"},
		{"XREAD", "BLOCK\x00", "0", "STREAMS", "a", "0"}, {"XREAD", "BLOCK", "0", "BLOCK", "1", "STREAMS", "a", "0"},
		{"XREAD", "BLOCK", "-1", "STREAMS", "k", "0"}, {"XREADGROUP", "GROUP", "g", "c", "STREAMS\x00", "k", "0"},
	} {
		streamRespErrorContains(t, streamCall(t, s, enabled, a...), "ERR")
	}
	if d.dedicated.active.Load() != 0 || enabled.dedicated.active.Load() != 0 || srv.CountCommand("XREAD")+srv.CountCommand("BLPOP")+srv.CountCommand("BZPOPMIN") != 0 {
		t.Fatal("unexpected backend command")
	}
}

func TestBlockingArgumentPositions(t *testing.T) {
	for _, a := range [][]string{
		{"BLPOP", "{t}x", "{t}y", ".5"}, {"BRPOPLPUSH", "{t}x", "{t}y", "0.5"}, {"BLMOVE", "{t}x", "{t}y", "LEFT", "RIGHT", "0.5"},
		{"BLMPOP", "0.5", "2", "{t}x", "{t}y", "RIGHT", "COUNT", "9"}, {"BZMPOP", "0.5", "2", "{t}x", "{t}y", "MIN"},
		{"XREAD", "count", "1", "block", "500", "streams", "{t}x", "{t}y", "0", "$"},
		{"XREADGROUP", "block", "500", "GROUP", "BLOCK", "STREAMS", "NOACK", "STREAMS", "{t}x", "{t}y", ">", ">"},
	} {
		r := &Request{OpStr: a[0], Multi: queryArgs(a...)}
		p, e := parseWaiting(a[0], r.Multi)
		keys := r.keysForPolicy()
		if e != nil || !p.block || p.timeout != 500*time.Millisecond || !mayWait(a[0], r.Multi) || keys.n != 2 || string(keys.at(0)) != "{t}x" || string(keys.at(1)) != "{t}y" || !keys.sameTag() {
			t.Fatal(a, p, e)
		}
	}
	a := queryArgs("XREADGROUP", "GROUP", "BLOCK", "STREAMS", "STREAMS", "BLOCK", ">")
	if mayWait("XREADGROUP", a) {
		t.Fatal("group and key incorrectly parsed as option")
	}
}

func TestBlockingReactorIsolation(t *testing.T) {
	finish := make(chan struct{})
	defer close(finish)
	srv := redistest.NewServer(t, func(a []string) *redis.Resp {
		if a[0] == "BLPOP" {
			select {
			case <-finish:
			case <-time.After(8 * time.Second):
			}
		}
		return redistest.OK()
	})
	d := newReactorTestRouter(t, srv.Addr(), func(c *Config) {
		c.BlockingCommandsEnabled = true
		c.ProxyRawPassthrough = true
		c.DedicatedMaxConnections = 1
	})
	engine, addr := startReactorEngine(t, d, reactorOptions{slowWorkers: 1})
	c := dialReactorTest(t, addr)
	c.send("BLPOP", "k", "0")
	waitUntil(t, func() bool { return srv.CountCommand("BLPOP") == 1 })
	x := dialReactorTest(t, addr)
	x.c.SetReadDeadline(time.Now().Add(2 * time.Second))
	x.send("SELECT", "0")
	if x.replyValue() != "OK" {
		t.Fatal("normal slow path was starved")
	}
	x.send("BLPOP", "k", "0")
	streamRespErrorContains(t, x.reply(), "BUSY")
	x.send("GET", "k")
	if x.replyValue() != "OK" {
		t.Fatal("normal forward failed")
	}
	c.c.Close()
	waitUntil(t, func() bool { return d.dedicated.active.Load() == 0 })
	x.send("BLPOP", "k", "0")
	waitUntil(t, func() bool { return srv.CountCommand("BLPOP") == 2 })
	done := make(chan struct{})
	go func() { engine.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown blocked")
	}
	if d.dedicated.active.Load() != 0 {
		t.Fatal("outstanding reservation")
	}
}

func TestBlockingReactorRESP3SubscriberIsolation(t *testing.T) {
	finish := make(chan struct{})
	defer close(finish)
	srv := newReactorGateServer(t)
	srv.set(func(a []string) *redis.Resp {
		switch a[0] {
		case "HELLO":
			return &redis.Resp{Type: redis.TypeMap, Array: []*redis.Resp{bulkReply("proto"), intReply(3)}}
		case "SUBSCRIBE":
			return arrayReply(bulkReply("subscribe"), bulkReply(a[1]), intReply(1))
		}
		return RespOK
	}, func(a []string) <-chan struct{} {
		if a[0] == "BLPOP" {
			return finish
		}
		return nil
	})
	d := newReactorTestRouter(t, srv.Addr(), func(c *Config) {
		c.BlockingCommandsEnabled = true
		c.RESP3Enabled = true
		c.PubSubEnabled = true
	})
	_, addr := startReactorEngine(t, d, reactorOptions{slowWorkers: 1})
	c := dialReactorTest(t, addr)
	c.c.SetReadDeadline(time.Now().Add(3 * time.Second))
	c.send("HELLO", "3")
	c.send("SUBSCRIBE", "news")
	for _, typ := range []redis.RespType{redis.TypeMap, redis.TypePush} {
		budget := 4096
		if v, err := c.dec.DecodeRESP3(&budget); err != nil || v.Type != typ {
			t.Fatal(v, err)
		}
	}
	c.send("BLPOP", "queue", "0")
	waitUntil(t, func() bool { return commandExists(srv.commands(), []string{"BLPOP", "queue", "0"}) })

	// 即使订阅者无限等待，其他会话仍能使用唯一的普通慢路径 worker。
	x := dialReactorTest(t, addr)
	x.c.SetReadDeadline(time.Now().Add(2 * time.Second))
	x.send("SELECT", "0")
	if got := x.replyValue(); got != "OK" {
		t.Fatal(got)
	}
	c.c.Close()
	waitUntil(t, func() bool { return d.dedicated.active.Load() == 0 })
}

func TestBlockingRevocation(t *testing.T) {
	finish := make(chan struct{})
	defer close(finish)
	srv := redistest.NewServer(t, func(a []string) *redis.Resp {
		if a[0] == "BLPOP" {
			select {
			case <-finish:
			case <-time.After(6 * time.Second):
			}
		}
		return redistest.OK()
	})
	d := newTestRouterWith(t, srv.Addr(), func(c *Config) { c.BlockingCommandsEnabled = true; c.CodisACLEnabled = true })
	if e := d.SetACL(aclTestACL(1, true, "app_ro", "secret")); e != nil {
		t.Fatal(e)
	}
	s := &Session{owner: d, Id: 42, config: d.config}
	s.setACLIdentity(aclTestIdentity(1))
	for i := 1; i <= 2; i++ {
		result := make(chan *redis.Resp, 1)
		go func() {
			r := &Request{Multi: queryArgs("BLPOP", "k", "0")}
			if e := s.handleRequest(r, d); e != nil {
				result <- redis.NewErrorf("ERR %v", e)
				return
			}
			result <- r.Resp
		}()
		waitUntil(t, func() bool { return srv.CountCommand("BLPOP") == i })
		if i == 1 {
			fillStreamSlot(t, d, "k", &models.Slot{BackendAddr: srv.Addr()})
		} else if e := d.SetACL(aclTestACL(2, true, "app_ro", "secret")); e != nil {
			t.Fatal(e)
		}
		select {
		case v := <-result:
			streamRespErrorContains(t, v, "outcome unknown")
		case <-time.After(2 * time.Second):
			t.Fatal("wait not revoked")
		}
	}
	if !commandExists(srv.Commands(), []string{"AUTH", "app_ro", "secret"}) || srv.CountCommand("BLPOP") != 2 || d.dedicated.active.Load() != 0 {
		t.Fatal("wrong auth, replay or leak")
	}
}

func TestBlockingReactorIdleSweep(t *testing.T) {
	resume := make(chan struct{}, 1)
	defer close(resume)
	srv := redistest.NewServer(t, func(a []string) *redis.Resp {
		if a[0] == "BLPOP" {
			select {
			case <-resume:
			case <-time.After(5 * time.Second):
			}
		}
		return redistest.OK()
	})
	d := newReactorTestRouter(t, srv.Addr(), func(c *Config) { c.BlockingCommandsEnabled = true; c.SessionRecvTimeout.Set(time.Minute) })
	engine, addr := startReactorEngine(t, d, reactorOptions{})
	c := dialReactorTest(t, addr)
	c.send("BLPOP", "k", "0")
	waitUntil(t, func() bool { return srv.CountCommand("BLPOP") == 1 })
	rt := reactorOf(t, engine)
	ok := make(chan bool, 1)
	rt.postCall(func() {
		if len(rt.order) != 1 {
			ok <- false
			return
		}
		client := rt.order[0]
		client.lastRead = rt.now.Add(-time.Hour)
		rt.sweepAt = time.Time{}
		rt.sweep()
		ok <- client.waiting && !client.closePending
	})
	select {
	case v := <-ok:
		if !v {
			t.Fatal("idle sweep closed blocking client")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no sweep")
	}
	resume <- struct{}{}
	if c.replyValue() != "OK" {
		t.Fatal("missing blocking response")
	}
	c.send("GET", "k")
	if c.replyValue() != "OK" {
		t.Fatal("lost client after unblock")
	}
}
