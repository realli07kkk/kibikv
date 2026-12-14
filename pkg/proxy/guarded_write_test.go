package proxy

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
)

func TestGuardedWriteValidation(t *testing.T) {
	a, b := "x{pair}", "y{pair}"
	payload := "0123456789"
	srv := redistest.NewServer(t, nil)
	d := newTestRouterWith(t, srv.Addr(), func(c *Config) { c.SameTagWritesEnabled = true; c.RestoreEnabled = true })
	s := &Session{config: d.config}
	off := newProxyConfig()
	for _, name := range []string{"RENAME", "RENAMENX", "BITOP", "MSETNX", "RESTORE", "RESTORE-ASKING"} {
		if e := s.handleRequest(&Request{Multi: queryArgs(name)}, &Router{config: off}); e == nil {
			t.Fatal(name)
		}
	}
	off.RestoreReplaceEnabled = true
	if off.Validate() == nil {
		t.Fatal("REPLACE independent of RESTORE")
	}
	var collision string
	for i := range 100000 {
		k := fmt.Sprintf("{c%d}", i)
		if Hash([]byte(k))%MaxSlotNum == Hash([]byte(a))%MaxSlotNum {
			collision = k
			break
		}
	}
	if collision == "" {
		t.Fatal("no test collision")
	}
	for _, args := range [][]string{{"RENAME", a, collision}, {"RENAMENX", a, "pair"}, {"BITOP", "AND", a, b, collision}, {"MSETNX", a, "v", collision, "v"}} {
		streamRespErrorContains(t, streamCall(t, s, d, args...), "CROSSSLOT")
	}
	for _, args := range [][]string{{"RENAME", a}, {"RENAMENX", a, b, "x"}, {"MSETNX", a, "1", b}, {"BITOP", "NOT", a, b, b}, {"BITOP", "invalid", a, b}, {"BITOP", "AND", a}, {"RESTORE", a, "0", "short"}, {"RESTORE", a, "-1", payload}, {"RESTORE", a, "0", payload, "replace"}, {"RESTORE", a, "0", payload, "FREQ", "256"}, {"RESTORE", a, "0", payload, "idletime", "1", "freq", "5"}, {"RESTORE", a, "0", payload, "replace\x00"}, {"RESTORE", a, "0", payload, "ABSTTL", "ABSTTL"}} {
		streamRespErrorContains(t, streamCall(t, s, d, args...), "ERR")
	}
	if e := validateRestore(queryArgs("RESTORE", a, "1", payload, "REPLACE", "absttl", "FREQ", "255"), true); e != nil {
		t.Fatal(e)
	}
	if len(srv.Commands()) != 0 {
		t.Fatal(srv.Commands())
	}
}

func TestGuardedWritePolicyAndIdentity(t *testing.T) {
	srv := redistest.NewServer(t, func(a []string) *redis.Resp {
		if a[0] == "RESTORE" {
			return redistest.Error("NOPERM denied")
		}
		return redistest.OK()
	})
	d := newTestRouterWith(t, srv.Addr(), func(c *Config) { c.SameTagWritesEnabled = true; c.RestoreEnabled = true; c.CodisACLEnabled = true })
	s := &Session{config: d.config}
	if e := d.SetACL(aclTestACL(1, true, "app_ro", "secret")); e != nil {
		t.Fatal(e)
	}
	s.setACLIdentity(aclTestIdentity(1))
	p, e := compileCommandPolicy([]byte(`[{"id":"protect","mode":"enforce","action":"deny","commands":["@write"],"match":{"key_type":"prefix","key":"private:"}}]`))
	if e != nil {
		t.Fatal(e)
	}
	p.install(d, "")
	a, b := "x{a}", "private:{a}"
	for _, args := range [][]string{{"RENAME", a, b}, {"MSETNX", a, "value", b, "value"}, {"BITOP", "xor", a, a, b}, {"BITOP", "or", b, a}, {"RESTORE", b, "0", "1234567890"}} {
		streamRespErrorContains(t, streamCall(t, s, d, args...), commandDenied)
	}
	if len(srv.Commands()) != 0 {
		t.Fatal("matched request reached backend")
	}
	if v := streamCall(t, s, d, "MSETNX", a, b, "y{a}", "v"); !v.IsString() {
		t.Fatal(v)
	}
	streamRespErrorContains(t, streamCall(t, s, d, "RESTORE", a, "0", "private:value"), "NOPERM denied")
	if !commandExists(srv.Commands(), []string{"AUTH", "app_ro", "secret"}) || srv.CountCommand("MSETNX") != 1 || srv.CountCommand("RESTORE") != 1 {
		t.Fatal("incorrect backend identity or dispatch")
	}
}

func TestGuardedWriteCacheInvalidation(t *testing.T) {
	a, b := "a{t}", "b{t}"
	for _, args := range [][]string{{"RENAME", a, b}, {"RENAMENX", a, b}, {"BITOP", "not", a, b}, {"MSETNX", a, "value", b, "v"}, {"RESTORE", a, "0", "0123456789"}} {
		t.Run(args[0], func(t *testing.T) {
			srv := redistest.NewServer(t, func(cmd []string) *redis.Resp {
				if cmd[0] == "GET" {
					return redistest.Bulk("cached")
				}
				return redistest.OK()
			})
			cfg := newHotKeyCacheTestConfig(a, b)
			cfg.HotKeyCacheTTL.Set(time.Minute)
			cfg.SameTagWritesEnabled = true
			cfg.RestoreEnabled = true
			d := newHotKeyCacheTestRouter(t, cfg, srv.Addr(), a, b)
			defer d.Close()
			s := &Session{config: cfg}
			read := func() {
				for _, k := range []string{a, b} {
					hotKeyCacheCall(t, s, d, "GET", k)
				}
			}
			read()
			read()
			if srv.CountCommand("GET") != 2 {
				t.Fatal("cache miss before write")
			}
			if !hotKeyCacheCall(t, s, d, args...).IsString() {
				t.Fatal("not written")
			}
			read()
			want := 4
			if args[0] == "BITOP" || args[0] == "RESTORE" {
				want = 3
			}
			if srv.CountCommand("GET") != want || srv.CountCommand(args[0]) != 1 || !commandExists(srv.Commands(), args) {
				t.Fatal(srv.Commands())
			}
		})
	}
}

func TestGuardedWriteMigrationAndRaw(t *testing.T) {
	src := redistest.NewServer(t, nil)
	dst := redistest.NewServer(t, func(a []string) *redis.Resp {
		if a[0] == "BITOP" {
			return intReply(2)
		}
		return redistest.OK()
	})
	d := newReactorTestRouter(t, dst.Addr(), func(c *Config) { c.ProxyRawPassthrough = true; c.SameTagWritesEnabled = true; c.RestoreEnabled = true })
	a, b := "a{tag}", "b{tag}"
	_, addr := startReactorEngine(t, d, reactorOptions{})
	c := dialReactorTest(t, addr)
	c.send("BITOP", "OR", a, b)
	if got := c.replyValue(); got != "2" {
		t.Fatal(got)
	}
	c.send("MSETNX", a, "v", "other", "v")
	streamRespErrorContains(t, c.reply(), "CROSSSLOT")
	for _, method := range []int{models.ForwardSync, models.ForwardSemiAsync} {
		fillStreamSlot(t, d, a, &models.Slot{BackendAddr: dst.Addr(), MigrateFrom: src.Addr(), ForwardMethod: method})
		for _, args := range [][]string{{"RENAME", a, b}, {"MSETEX", "2", a, "v", b, "v"}, {"SLOTSRESTORE", a, "0", "value", b, "0", "v"}, {"BITOP", "XOR", a, b}, {"RESTORE", a, "0", strings.Repeat("a", 16)}} {
			c.send(args...)
			streamRespErrorContains(t, c.reply(), "TRYAGAIN")
		}
	}
	if len(src.Commands()) != 0 || len(dst.Commands()) != 1 || d.slots[Hash([]byte(a))%MaxSlotNum].inflightTotal() != 0 {
		t.Fatal(src.Commands(), dst.Commands())
	}
}
