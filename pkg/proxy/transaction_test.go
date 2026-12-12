package proxy

import (
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
)

func TestTransactionPolicy(t *testing.T) {
	srv := redistest.NewServer(t, func(a []string) *redis.Resp {
		if a[0] == "SET" {
			return redis.NewString([]byte("QUEUED"))
		}
		return redistest.OK()
	})
	old := newTestRouterWith(t, srv.Addr(), nil)
	legacy := &Session{config: old.config}
	for _, op := range []string{"MULTI", "EXEC", "DISCARD", "WATCH", "UNWATCH"} {
		if legacy.handleRequest(&Request{Multi: queryArgs(op)}, old) == nil || opTable[op].Flag&FlagMirrorDeny == 0 {
			t.Fatal(op)
		}
	}
	d := newTestRouterWith(t, srv.Addr(), func(c *Config) { c.TransactionsEnabled = true; c.CodisACLEnabled = true; c.BackendNumberDatabases = 2 })
	if e := d.SetACL(aclTestACL(1, true, "app_ro", "secret")); e != nil {
		t.Fatal(e)
	}
	s := &Session{config: d.config, owner: d, Id: 22}
	s.setACLIdentity(aclTestIdentity(1))
	s.setDatabase(1)
	call := func(a ...string) *redis.Resp { t.Helper(); return streamCall(t, s, d, a...) }
	install := func() {
		p, e := compileCommandPolicy([]byte(`[{"id":"protect","mode":"enforce","action":"deny","commands":["WATCH","SET","EXEC"],"match":{"key_type":"prefix","key":"private:"}}]`))
		if e != nil {
			t.Fatal(e)
		}
		p.install(d, "")
	}
	install()
	streamRespErrorContains(t, call("WATCH", "{t}a", "private:{t}"), commandDenied)
	streamRespErrorContains(t, call("MULTI"), "EXECABORT")
	streamRespErrorContains(t, call("SET", "{t}a", "outside"), "EXECABORT")
	streamRespErrorContains(t, call("EXEC"), "EXECABORT")
	if srv.CountCommand("SET") != 0 {
		t.Fatal("denial let pipeline escape")
	}
	for _, test := range []string{"queue", "policy", "condition", "acl", "db", "timeout"} {
		if !transactionStatus(call("MULTI"), "OK") || !transactionStatus(call("SET", "{t}a", "v"), "QUEUED") {
			t.Fatal("no queue", test)
		}
		switch test {
		case "queue":
			streamRespErrorContains(t, call("SET", "private:{t}", "bad"), commandDenied)
		case "policy":
			install()
		case "condition":
			streamRespErrorContains(t, call("EXEC", "IFEQ", "{t}a", "secret", "XX", "private:{t}"), commandDenied)
			continue
		case "db":
			s.setDatabase(0)
		case "timeout":
			s.tx.lease.stop("expired")
		case "acl":
			if e := d.SetACL(aclTestACL(2, true, "app_ro", "secret")); e != nil {
				t.Fatal(e)
			}
			streamRespErrorContains(t, call("EXEC"), "NOAUTH")
			s.setACLIdentity(aclTestIdentity(2))
			continue
		}
		streamRespErrorContains(t, call("EXEC"), "EXECABORT")
		s.setDatabase(1)
	}
	if srv.CountCommand("EXEC") != 0 || !commandExists(srv.Commands(), []string{"AUTH", "app_ro", "secret"}) || !commandExists(srv.Commands(), []string{"SELECT", "1"}) || d.dedicated.active.Load() != 0 {
		t.Fatal(srv.Commands())
	}
}

func TestTransactionReactor(t *testing.T) {
	srv := redistest.NewServer(t, func(a []string) *redis.Resp {
		switch a[0] {
		case "SET":
			return redis.NewString([]byte("QUEUED"))
		case "EXEC":
			return arrayReply(RespOK)
		}
		return RespOK
	})
	d := newReactorTestRouter(t, srv.Addr(), func(c *Config) { c.TransactionsEnabled = true; c.ProxyRawPassthrough = true })
	_, addr := startReactorEngine(t, d, reactorOptions{})
	c := dialReactorTest(t, addr)
	c.c.SetReadDeadline(time.Now().Add(4 * time.Second))
	c.send("WATCH", "a")
	c.send("MULTI")
	c.send("SET", "a", "v")
	c.send("SET", "b", "bad")
	c.send("EXEC")
	if c.replyValue() != "OK" || c.replyValue() != "OK" || c.replyValue() != "QUEUED" {
		t.Fatal("queue failed")
	}
	streamRespErrorContains(t, c.reply(), "CROSSSLOT")
	streamRespErrorContains(t, c.reply(), "EXECABORT")
	c.send("MULTI")
	c.send("SET", "{t}a", "new")
	c.send("EXEC")
	if c.replyValue() != "OK" || c.replyValue() != "QUEUED" || len(c.reply().Array) != 1 {
		t.Fatal("recovery failed")
	}
	if srv.CountCommand("SET") != 2 || srv.CountCommand("EXEC") != 1 || d.dedicated.active.Load() != 0 {
		t.Fatal(srv.Commands())
	}
}

func TestTransactionCacheInvalidation(t *testing.T) {
	a, b := "{u}a", "{u}b"
	srv := redistest.NewServer(t, func(args []string) *redis.Resp {
		switch args[0] {
		case "GET":
			return bulkReply("cached")
		case "MSET":
			return redis.NewString([]byte("QUEUED"))
		case "EXEC":
			return arrayReply(RespOK)
		}
		return RespOK
	})
	cfg := newHotKeyCacheTestConfig(a, b)
	cfg.TransactionsEnabled = true
	cfg.HotKeyCacheTTL.Set(time.Minute)
	d := newHotKeyCacheTestRouter(t, cfg, srv.Addr(), a, b)
	defer d.Close()
	s, x := &Session{config: cfg}, &Session{config: cfg}
	read := func() {
		for _, k := range []string{a, b} {
			hotKeyCacheCall(t, x, d, "GET", k)
		}
	}
	read()
	for _, op := range []string{"DISCARD", "EXEC"} {
		streamCall(t, s, d, "MULTI")
		streamCall(t, s, d, "MSET", a, "x", b, "y")
		read()
		if srv.CountCommand("GET") != 2 {
			t.Fatal("queue or DISCARD cleared cache")
		}
		streamCall(t, s, d, op)
	}
	read()
	if srv.CountCommand("GET") != 4 {
		t.Fatal("EXEC left stale cache")
	}
}

func TestTransactionLostExecAndFence(t *testing.T) {
	addr, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	defer addr.Close()
	reached := make(chan struct{}, 1)
	resume := make(chan struct{})
	var executions atomic.Int32
	go func() {
		for {
			conn, err := addr.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				dec, enc := redis.NewDecoder(conn), redis.NewEncoder(conn)
				for {
					cmd, err := dec.DecodeMultiBulk()
					if err != nil {
						return
					}
					switch string(cmd[0].Value) {
					case "SET":
						enc.Encode(redis.NewString([]byte("QUEUED")), true)
					case "EXEC":
						executions.Add(1)
						reached <- struct{}{}
						select {
						case <-resume:
						case <-time.After(4 * time.Second):
						}
						return
					default:
						enc.Encode(RespOK, true)
					}
				}
			}()
		}
	}()
	d := newTestRouterWith(t, addr.Addr().String(), func(c *Config) { c.TransactionsEnabled = true })
	s := &Session{config: d.config}
	streamCall(t, s, d, "MULTI")
	streamCall(t, s, d, "SET", "a", "v")
	reply := make(chan *redis.Resp, 1)
	go func() {
		r := &Request{Multi: queryArgs("EXEC")}
		if err := s.handleRequest(r, d); err != nil {
			reply <- redis.NewErrorf("ERR %v", err)
			return
		}
		reply <- r.Resp
	}()
	select {
	case <-reached:
	case <-time.After(2 * time.Second):
		t.Fatal("no EXEC")
	}
	id := int(Hash([]byte("a")) % MaxSlotNum)
	filled := make(chan error, 1)
	go func() { filled <- d.FillSlot(&models.Slot{Id: id, Locked: true, BackendAddr: addr.Addr().String()}) }()
	waitUntil(t, func() bool { return d.slots[id].state.Load().locked })
	select {
	case <-filled:
		t.Fatal("switched during EXEC")
	default:
	}
	close(resume)
	if v := <-reply; !v.IsError() || !strings.Contains(string(v.Value), "outcome unknown") {
		t.Fatal(v)
	}
	if err := <-filled; err != nil {
		t.Fatal(err)
	}
	streamRespErrorContains(t, streamCall(t, s, d, "EXEC"), "without MULTI")
	if executions.Load() != 1 || d.dedicated.active.Load() != 0 {
		t.Fatal("replay or leak")
	}
}
