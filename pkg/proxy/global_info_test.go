package proxy

import (
	"strings"
	"testing"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
)

func TestGlobalInfoShape(t *testing.T) {
	x, ok := selectInfo(&Request{Multi: queryArgs("INFO", "AGGREGATE", "KEYSPACE", "memory")})
	if !ok {
		t.Fatal("selection")
	}
	const base = "# Memory\r\nused_memory:12\r\nused_memory_rss:14\r\nmaxmemory:40\r\nused_memory_dataset:6\r\nignored:private\r\n# Keyspace\r\n"
	a, ok := x.parse([]byte(base + "db0:keys=10,expires=4,avg_ttl=100\r\n"))
	if !ok {
		t.Fatal(a)
	}
	b, ok := x.parse([]byte(base + "db0:keys=6,expires=1,avg_ttl=200\r\ndb4:keys=9,expires=5,avg_ttl=100\r\n"))
	if !ok {
		t.Fatal(b)
	}
	v := x.combine([]primaryInfo{a, b})
	if !v.IsBulkBytes() || !strings.Contains(string(v.Value), "used_memory:24\r\n") ||
		!strings.Contains(string(v.Value), "db0:keys=16,expires=5,avg_ttl=120\r\n") || !strings.Contains(string(v.Value), "maxmemory:80\r\n") ||
		strings.Contains(string(v.Value), "private") || strings.Contains(string(v.Value), "db4:") {
		t.Fatal(string(v.Value))
	}
	a.metrics["used_memory"] = 1<<63 - 1
	streamRespErrorContains(t, x.combine([]primaryInfo{a, b}), "overflow")
	for _, raw := range []string{
		base + "db0:keys=1,expires=3,avg_ttl=5", base + "db0:keys=1,expires=0", base + "db0:keys=a,expires=0,avg_ttl=2",
		"# Keyspace\n", base + "# Keyspace\n", strings.Replace(base, "used_memory:12", "used_memory:12\nused_memory:12", 1),
		base + strings.Repeat("z", 512<<10),
	} {
		if _, ok := x.parse([]byte(raw)); ok {
			t.Fatal("invalid primary result accepted")
		}
	}
}

func TestGlobalInfoACLAndSyntax(t *testing.T) {
	srv := redistest.NewServer(t, func(a []string) *redis.Resp {
		if a[0] == "INFO" {
			if len(a) != 2 || a[1] != "stats" {
				t.Errorf("unsafe command %v", a)
			}
			return redistest.Error("NOPERM missing permission")
		}
		return redistest.OK()
	})
	d := newTestRouterWith(t, srv.Addr(), func(c *Config) { c.CodisACLEnabled = true; c.GlobalInfoEnabled = true })
	if e := d.SetACL(aclTestACL(1, true, "app_ro", "secret")); e != nil {
		t.Fatal(e)
	}
	s := &Session{config: d.config}
	streamRespErrorContains(t, streamCall(t, s, d, "INFO", "AGGREGATE"), "NOAUTH")
	s.setACLIdentity(aclTestIdentity(1))
	for _, a := range [][]string{{"stats", "stats"}, {"stats", "all"}, {"server"}, {"all", "all"}, {"cmdstat"}, {"#\r\n"}} {
		streamRespErrorContains(t, streamCall(t, s, d, append([]string{"INFO", "AGGREGATE"}, a...)...), "ERR")
	}
	streamRespErrorContains(t, streamCall(t, s, d, "INFO", "AGGREGATE", "stats"), "NOPERM")
	if srv.CountCommand("INFO") != 1 || srv.CountCommand("AUTH") == 0 {
		t.Fatal("not using exact user identity")
	}
}

func TestGlobalInfoReactorAndDefault(t *testing.T) {
	srv := redistest.NewServer(t, func(a []string) *redis.Resp {
		if a[0] == "INFO" {
			return redistest.Bulk("# Clients\r\nconnected_clients:3\r\nmaxclients:500\r\nblocked_clients:2\r\n")
		}
		return redistest.OK()
	})
	for _, enabled := range []bool{false, true} {
		d := newReactorTestRouter(t, srv.Addr(), func(c *Config) { c.GlobalInfoEnabled = enabled; c.ProxyRawPassthrough = true })
		_, addr := startReactorEngine(t, d, reactorOptions{})
		c := dialReactorTest(t, addr)
		c.send("INFO", "aggregate", "clients")
		v := c.reply()
		if !enabled {
			streamRespErrorContains(t, v, "not found")
			continue
		}
		if !v.IsBulkBytes() || !strings.Contains(string(v.Value), "connected_clients:3") {
			t.Fatal(v)
		}
	}
}
