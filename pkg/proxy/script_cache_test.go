package proxy

import (
	"crypto/sha1"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
)

func TestScriptCacheAdmission(t *testing.T) {
	srv := redistest.NewServer(t, nil)
	d := newTestRouterWith(t, srv.Addr(), func(c *Config) { c.ScriptLoadEnabled = true })
	s := &Session{config: d.config}
	if e := s.handleRequest(&Request{Multi: queryArgs("SCRIPT", "EXISTS", "sha")}, &Router{config: newProxyConfig()}); e == nil {
		t.Fatal("default open")
	}
	for _, a := range [][]string{{"SCRIPT", "KILL"}, {"SCRIPT", "LOAD", "a", "b"}, {"SCRIPT", "LOAD", strings.Repeat("a", (1<<20)+1)}, {"SCRIPT", "EXISTS", strings.Repeat("a", 65)}, append([]string{"SCRIPT", "EXISTS"}, make([]string, 257)...), {"SCRIPT", "DEBUG", "yes"}, {"SCRIPT", "FLUSH", "ASYNC"}, {"SCRIPT", "show", "s"}} {
		streamRespErrorContains(t, streamCall(t, s, d, a...), "ERR")
	}
	for _, sel := range []string{"@write", "@script", "SCRIPT|LOAD", "SCRIPT"} {
		p, e := compileCommandPolicy([]byte(`[{"id":"block","mode":"enforce","action":"deny","commands":["` + sel + `"]}]`))
		if e != nil {
			t.Fatal(e)
		}
		p.install(d, "")
		streamRespErrorContains(t, streamCall(t, s, d, "SCRIPT", "load", "private source"), "NOPERM")
	}
	p, e := compileCommandPolicy([]byte(`[{"id":"read","mode":"enforce","action":"deny","commands":["@read"]}]`))
	if e != nil {
		t.Fatal(e)
	}
	p.install(d, "")
	streamRespErrorContains(t, streamCall(t, s, d, "SCRIPT", "EXISTS", "sha"), "NOPERM")
	d.commands.Store(nil)
	r := &Request{Multi: queryArgs("SCRIPT", "LOAD", "private source"), OpStr: "SCRIPT"}
	if r.keysForPolicy().n != 0 || opTable["SCRIPT"].Flag&FlagMirrorDeny == 0 || srv.CountCommand("SCRIPT") != 0 {
		t.Fatal(srv.Commands())
	}
	if e := d.FillSlot(&models.Slot{Id: 1, Locked: true, BackendAddr: srv.Addr()}); e != nil {
		t.Fatal(e)
	}
	streamRespErrorContains(t, streamCall(t, s, d, "SCRIPT", "LOAD", "a"), "TRYAGAIN")
	if srv.CountCommand("SCRIPT") != 0 {
		t.Fatal(srv.Commands())
	}
}

func TestScriptCachePartial(t *testing.T) {
	var fail atomic.Bool
	var wrong atomic.Bool
	body := "return 1"
	hash := fmt.Sprintf("%x", sha1.Sum([]byte(body)))
	a := redistest.NewServer(t, func(a []string) *redis.Resp {
		if a[0] == "SCRIPT" {
			if a[1] == "LOAD" {
				return redistest.Bulk(hash)
			}
			return redistest.Array(intReply(1), intReply(0), intReply(1))
		}
		return redistest.OK()
	})
	b := redistest.NewServer(t, func(a []string) *redis.Resp {
		if a[0] == "SCRIPT" {
			if fail.Load() {
				return redistest.Error("ERR bad response")
			}
			if a[1] == "LOAD" {
				return redistest.Bulk(strings.Repeat("0", 40))
			}
			if wrong.Load() {
				return redistest.Array(intReply(2), intReply(1), intReply(0))
			}
			return redistest.Array(intReply(1), intReply(1), intReply(0))
		}
		return redistest.OK()
	})
	d := newTestRouterWith(t, a.Addr(), func(c *Config) { c.ScriptLoadEnabled = true })
	if e := d.FillSlot(&models.Slot{Id: 0, BackendAddr: b.Addr()}); e != nil {
		t.Fatal(e)
	}
	s := &Session{config: d.config}
	check := func() *redis.Resp { return streamCall(t, s, d, "SCRIPT", "EXISTS", hash, "2", "3") }
	load := func() *redis.Resp { return streamCall(t, s, d, "SCRIPT", "LOAD", body) }
	v := check()
	if len(v.Array) != 3 || string(v.Array[0].Value) != "1" || string(v.Array[1].Value) != "0" || string(v.Array[2].Value) != "0" {
		t.Fatal(v)
	}
	streamRespErrorContains(t, load(), "unconfirmed")
	wrong.Store(true)
	streamRespErrorContains(t, check(), "invalid")
	fail.Store(true)
	streamRespErrorContains(t, check(), "bad response")
	streamRespErrorContains(t, load(), "unconfirmed")
	if a.CountCommand("SCRIPT") != 5 || b.CountCommand("SCRIPT") != 5 {
		t.Fatal(a.Commands(), b.Commands())
	}
}

func TestScriptCacheACLPreflight(t *testing.T) {
	allowed := redistest.NewServer(t, func(a []string) *redis.Resp { return redistest.OK() })
	deny := redistest.NewServer(t, func(a []string) *redis.Resp {
		if a[0] == "ACL" && len(a) == 6 && a[1] == "DRYRUN" && a[2] == "app_ro" && a[3] == "SCRIPT" && a[4] == "LOAD" {
			return redistest.Bulk("denied")
		}
		return redistest.OK()
	})
	d := newTestRouterWith(t, allowed.Addr(), func(c *Config) { c.ScriptLoadEnabled = true; c.CodisACLEnabled = true })
	if e := d.FillSlot(&models.Slot{Id: 0, BackendAddr: deny.Addr()}); e != nil {
		t.Fatal(e)
	}
	if e := d.SetACL(aclTestACL(1, true, "app_ro", "secret")); e != nil {
		t.Fatal(e)
	}
	s := &Session{config: d.config}
	s.setACLIdentity(aclTestIdentity(1))
	streamRespErrorContains(t, streamCall(t, s, d, "SCRIPT", "LOAD", "return 2"), "NOPERM")
	if allowed.CountCommand("ACL") != 1 || deny.CountCommand("ACL") != 1 || allowed.CountCommand("SCRIPT")+deny.CountCommand("SCRIPT") != 0 {
		t.Fatal(allowed.Commands(), deny.Commands())
	}
}

func TestScriptCacheTopologyChange(t *testing.T) {
	entered := make(chan struct{}, 1)
	resume := make(chan struct{})
	body := "return 1"
	srv := redistest.NewServer(t, func(a []string) *redis.Resp {
		if a[0] == "SCRIPT" {
			entered <- struct{}{}
			select {
			case <-resume:
			case <-time.After(5 * time.Second):
				return redistest.Error("ERR timeout")
			}
			return redistest.Bulk(fmt.Sprintf("%x", sha1.Sum([]byte(body))))
		}
		return redistest.OK()
	})
	d := newTestRouterWith(t, srv.Addr(), func(c *Config) { c.ScriptLoadEnabled = true })
	out := make(chan *redis.Resp, 1)
	go func() { out <- d.scriptCache(&Request{Multi: queryArgs("SCRIPT", "LOAD", body)}) }()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("not received")
	}
	if e := d.FillSlot(&models.Slot{Id: 100, BackendAddr: srv.Addr(), Locked: true}); e != nil {
		t.Fatal(e)
	}
	close(resume)
	streamRespErrorContains(t, <-out, "unconfirmed")
	if srv.CountCommand("SCRIPT") != 1 {
		t.Fatal("unexpected replay")
	}
}

func TestScriptCacheReactorReadOnly(t *testing.T) {
	srv := redistest.NewServer(t, func(a []string) *redis.Resp {
		if a[0] == "SCRIPT" && a[1] == "EXISTS" {
			return redistest.Array(intReply(1))
		}
		return redistest.OK()
	})
	d := newReactorTestRouter(t, srv.Addr(), func(c *Config) { c.ProxyRawPassthrough = true; c.ScriptExistsEnabled = true })
	_, addr := startReactorEngine(t, d, reactorOptions{})
	c := dialReactorTest(t, addr)
	c.send("SCRIPT", "LOAD", "return 1")
	c.send("SCRIPT", "EXISTS", "sha")
	streamRespErrorContains(t, c.reply(), "disabled")
	if v := c.reply(); len(v.Array) != 1 || string(v.Array[0].Value) != "1" || srv.CountCommand("SCRIPT") != 1 {
		t.Fatal(v, srv.Commands())
	}
}
