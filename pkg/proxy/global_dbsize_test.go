package proxy

import (
	"sync/atomic"
	"testing"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
)

func slotSize(id, n string) *redis.Resp { return redistest.Array(redistest.Int(id), redistest.Int(n)) }

func TestGlobalDBSizePerPrimary(t *testing.T) {
	a := redistest.NewServer(t, func(args []string) *redis.Resp {
		if args[0] == "SLOTSINFO" {
			return redistest.Array(slotSize("0", "98"), slotSize("1", "7"), slotSize("77", "2"))
		}
		return redistest.OK()
	})
	var fail atomic.Bool
	b := redistest.NewServer(t, func(args []string) *redis.Resp {
		if args[0] == "SLOTSINFO" {
			if fail.Load() {
				return redistest.Error("ERR broken")
			}
			return redistest.Array(slotSize("0", "1"), slotSize("1", "5"))
		}
		return redistest.OK()
	})
	d := newTestRouterWith(t, a.Addr(), func(c *Config) { c.GlobalDBSizeEnabled = true })
	if e := d.FillSlot(&models.Slot{Id: 0, BackendAddr: b.Addr(), ReplicaGroups: [][]string{{a.Addr()}}}); e != nil {
		t.Fatal(e)
	}
	s := &Session{config: d.config}
	size := func() *redis.Resp { return streamCall(t, s, d, "dbsize") }
	streamRespErrorContains(t, streamCall(t, s, d, "DBSIZE", "extra"), "wrong number")
	v := size()
	if !v.IsInt() || string(v.Value) != "10" || a.CountCommand("SLOTSINFO") != 1 || b.CountCommand("SLOTSINFO") != 1 {
		t.Fatal(v, a.Commands(), b.Commands())
	}
	fail.Store(true)
	streamRespErrorContains(t, size(), "broken")
	if e := d.FillSlot(&models.Slot{Id: 20, Locked: true, BackendAddr: b.Addr()}); e != nil {
		t.Fatal(e)
	}
	streamRespErrorContains(t, size(), "TRYAGAIN")
	if a.CountCommand("SLOTSINFO") != 2 || b.CountCommand("SLOTSINFO") != 2 {
		t.Fatal("queried moving slots")
	}
	if e := s.handleRequest(&Request{Multi: queryArgs("DBSIZE")}, &Router{config: newProxyConfig()}); e == nil {
		t.Fatal("enabled by default")
	}
}

func TestGlobalDBSizeBadReply(t *testing.T) {
	p := new(primaryPlan)
	for _, v := range []*redis.Resp{
		redistest.Int("2"), redistest.Array(redistest.Bulk("bad")), redistest.Array(slotSize("1024", "1")),
		redistest.Array(slotSize("-1", "7")), redistest.Array(slotSize("1", "-1")),
		redistest.Array(slotSize("2", "1"), slotSize("2", "2")), redistest.Array(slotSize("1", "9223372036854775808")),
		redistest.Array(slotSize("2", "9223372036854775807"), slotSize("3", "1")),
	} {
		if _, ok := p.ownedSize(0, v); ok {
			t.Fatal(v)
		}
	}
}

func TestGlobalDBSizeReactor(t *testing.T) {
	srv := redistest.NewServer(t, func(a []string) *redis.Resp {
		if a[0] == "SLOTSINFO" {
			return redistest.Array(slotSize("5", "99"))
		}
		return redistest.OK()
	})
	d := newReactorTestRouter(t, srv.Addr(), func(c *Config) { c.GlobalDBSizeEnabled = true; c.ProxyRawPassthrough = true })
	_, addr := startReactorEngine(t, d, reactorOptions{})
	c := dialReactorTest(t, addr)
	c.send("dbsize")
	if v := c.reply(); !v.IsInt() || string(v.Value) != "99" {
		t.Fatal(v)
	}
}

func TestGlobalDBSizeACLPerShard(t *testing.T) {
	good := redistest.NewServer(t, func(a []string) *redis.Resp {
		if a[0] == "SLOTSINFO" {
			return redistest.Array(slotSize("1", "12"))
		}
		return redistest.OK()
	})
	bad := redistest.NewServer(t, func(a []string) *redis.Resp {
		if a[0] == "ACL" && len(a) == 4 && a[1] == "DRYRUN" && a[2] == "app_ro" && a[3] == "DBSIZE" {
			return redistest.Bulk("denied")
		}
		return redistest.OK()
	})
	d := newTestRouterWith(t, good.Addr(), func(c *Config) { c.GlobalDBSizeEnabled = true; c.CodisACLEnabled = true })
	if err := d.SetACL(aclTestACL(1, true, "app_ro", "secret")); err != nil {
		t.Fatal(err)
	}
	if err := d.FillSlot(&models.Slot{Id: 0, BackendAddr: bad.Addr()}); err != nil {
		t.Fatal(err)
	}
	s := &Session{config: d.config}
	s.setACLIdentity(aclTestIdentity(1))
	streamRespErrorContains(t, streamCall(t, s, d, "DBSIZE"), "NOPERM")
	if bad.CountCommand("SLOTSINFO") != 0 || bad.CountCommand("ACL") != 1 || good.CountCommand("AUTH") < 1 || good.CountCommand("SLOTSINFO") != 1 {
		t.Fatal("missing per-primary authorization")
	}
}
