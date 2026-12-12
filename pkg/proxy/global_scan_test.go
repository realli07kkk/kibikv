package proxy

import (
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
)

func TestByteGlob(t *testing.T) {
	for _, v := range []struct {
		pattern, key string
		match        bool
	}{
		{"*", "", true}, {"", "x", false}, {"", "", true}, {"a*b?", "a/bb\xff", true},
		{"[1-3][^b-z]", "2a", true}, {"[3-1][^b-z]", "2c", false}, {"\\?\\*", "?*", true},
		{"*x**a", "xxyxza", true}, {"*xy", "xxzz", false}, {"[\\]]", "]", true}, {"*?*", "", false},
		{"\\", "\\", true}, {"[^x]", "\x00", true}, {"*a*a*a*b", "aaaaa", false},
	} {
		work := 100
		if compileByteGlob([]byte(v.pattern)).match([]byte(v.key), &work) != v.match {
			t.Fatal(v)
		}
	}
	work := 12
	if compileByteGlob([]byte("*aaaaab")).match([]byte(strings.Repeat("a", 200)), &work) || work >= 0 {
		t.Fatal("work limit")
	}
}

func TestGlobalScanCursorBounds(t *testing.T) {
	var c scanCursors
	now := time.Now()
	pos := scanPosition{version: 8, slot: 901, cursor: ^uint64(0)}
	id := c.put(pos, now)
	if p, ok := c.get(id, pos.scope, now); !ok || p.cursor != pos.cursor || id > 1<<53-1 || id == 0 {
		t.Fatal(p, ok)
	}
	if _, ok := c.get(id, pos.scope, now.Add(scanLifetime)); ok {
		t.Fatal("expired")
	}
	if _, ok := c.get(id, [32]byte{1}, now); ok {
		t.Fatal("wrong user")
	}
	for range scanPages {
		c.put(pos, now)
	}
	if _, ok := c.get(id, pos.scope, now); ok || len(c.positions) != scanPages {
		t.Fatal("eviction")
	}
}

func scanTestKey(id int) string {
	for i := 0; ; i++ {
		k := fmt.Sprintf("key-%d", i)
		if int(Hash([]byte(k))%MaxSlotNum) == id {
			return k
		}
	}
}

func TestGlobalScanCursorAndTopology(t *testing.T) {
	key := scanTestKey(0)
	srv := redistest.NewServer(t, func(a []string) *redis.Resp {
		if a[0] != "SLOTSSCAN" {
			return redistest.OK()
		}
		next := "0"
		if a[2] == "0" {
			next = "18446744073709551615"
		}
		return redistest.Array(redistest.Bulk(next), redistest.Array(redistest.Bulk(key)))
	})
	d := newTestRouterWith(t, srv.Addr(), func(c *Config) { c.GlobalScanEnabled = true })
	s := &Session{config: d.config}
	for _, a := range [][]string{{"SCAN"}, {"SCAN", "-1"}, {"SCAN", "+1"}, {"SCAN", "0", "COUNT", "0"}, {"SCAN", "0", "COUNT", "-1"},
		{"SCAN", "0", "MATCH", "*", "MATCH", "x"}, {"SCAN", "0", "match", strings.Repeat("x", 1025)}, {"SCAN", "0", "no", "a"}, {"SCAN", "1"}} {
		streamRespErrorContains(t, streamCall(t, s, d, a...), "ERR")
	}
	if srv.CountCommand("SLOTSSCAN") != 0 {
		t.Fatal("invalid input forwarded")
	}
	first := streamCall(t, s, d, "scan", "0", "COUNT", "1", "MATCH", "k*")
	if !first.IsArray() || len(first.Array[1].Array) != 1 {
		t.Fatal(first)
	}
	cursor := string(first.Array[0].Value)
	streamRespErrorContains(t, streamCall(t, s, d, "scan", cursor), "cursor")
	for range 2 {
		next := streamCall(t, &Session{config: d.config}, d, "scan", cursor, "MATCH", "k*", "count", "1")
		if !next.IsArray() || string(next.Array[1].Array[0].Value) != key {
			t.Fatal(next)
		}
	}
	if a := srv.Commands(); a[len(a)-1][2] != "18446744073709551615" {
		t.Fatal(a)
	}
	if e := d.FillSlot(&models.Slot{Id: 2, BackendAddr: srv.Addr()}); e != nil {
		t.Fatal(e)
	}
	streamRespErrorContains(t, streamCall(t, s, d, "scan", cursor, "MATCH", "k*"), "TRYAGAIN")
	if e := d.FillSlot(&models.Slot{Id: 2, BackendAddr: srv.Addr(), MigrateFrom: "127.0.0.1:1"}); e != nil {
		t.Fatal(e)
	}
	streamRespErrorContains(t, streamCall(t, s, d, "scan", "0"), "TRYAGAIN")
	if srv.CountCommand("SLOTSSCAN") != 3 {
		t.Fatal("migration bypass")
	}
	if e := s.handleRequest(&Request{Multi: queryArgs("SCAN", "0")}, &Router{config: newProxyConfig()}); e == nil {
		t.Fatal("scan enabled by default")
	}
}

func TestGlobalScanACL(t *testing.T) {
	var allow atomic.Bool
	key := scanTestKey(0)
	srv := redistest.NewServer(t, func(a []string) *redis.Resp {
		switch a[0] {
		case "ACL":
			if a[1] != "DRYRUN" || a[2] != "app_ro" || a[3] != "SCAN" {
				t.Errorf("%v", a)
			}
			if !allow.Load() {
				return redistest.Bulk("denied")
			}
		case "SLOTSSCAN":
			return redistest.Array(redistest.Bulk("0"), redistest.Array(redistest.Bulk(key)))
		case "TYPE":
			return redistest.Error("NOPERM denied " + key)
		}
		return redistest.OK()
	})
	d := newTestRouterWith(t, srv.Addr(), func(c *Config) { c.CodisACLEnabled = true; c.GlobalScanEnabled = true })
	if e := d.SetACL(aclTestACL(1, true, "app_ro", "secret")); e != nil {
		t.Fatal(e)
	}
	s := &Session{config: d.config}
	scan := func() *redis.Resp { return streamCall(t, s, d, "SCAN", "0", "COUNT", "1") }
	streamRespErrorContains(t, scan(), "NOAUTH")
	s.setACLIdentity(aclTestIdentity(1))
	streamRespErrorContains(t, scan(), "NOPERM")
	if srv.CountCommand("SLOTSSCAN") != 0 {
		t.Fatal("overrode ACL")
	}
	allow.Store(true)
	resp := scan()
	streamRespErrorContains(t, resp, "NOPERM")
	if strings.Contains(string(resp.Value), key) || srv.CountCommand("TYPE") != 1 || srv.CountCommand("AUTH") < 1 {
		t.Fatal("key leaked or identity lost")
	}
}

func TestGlobalScanReactor(t *testing.T) {
	srv := redistest.NewServer(t, func(a []string) *redis.Resp {
		if a[0] == "SLOTSSCAN" {
			return redistest.Array(redistest.Bulk("0"), redistest.Array(redistest.Bulk(scanTestKey(0))))
		}
		return redistest.OK()
	})
	d := newReactorTestRouter(t, srv.Addr(), func(c *Config) { c.GlobalScanEnabled = true; c.ProxyRawPassthrough = true })
	_, addr := startReactorEngine(t, d, reactorOptions{})
	c := dialReactorTest(t, addr)
	c.send("SCAN", "0", "COUNT", "1")
	v := c.reply()
	if !v.IsArray() || len(v.Array) != 2 || len(v.Array[1].Array) != 1 {
		t.Fatal(v)
	}
	if id, e := strconv.ParseUint(string(v.Array[0].Value), 10, 64); e != nil || id == 0 {
		t.Fatal(e, id)
	}
	if srv.CountCommand("SCAN") != 0 || srv.CountCommand("SLOTSSCAN") != 1 {
		t.Fatal(srv.Commands())
	}
}

func TestGlobalScanRefusesConcurrentUpdate(t *testing.T) {
	ready, release := make(chan struct{}), make(chan struct{})
	srv := redistest.NewServer(t, func(a []string) *redis.Resp {
		if a[0] == "SLOTSSCAN" {
			close(ready)
			<-release
			return redistest.Array(redistest.Bulk("1"), redistest.Array(redistest.Bulk(scanTestKey(0))))
		}
		return redistest.OK()
	})
	d := newTestRouterWith(t, srv.Addr(), func(c *Config) { c.GlobalScanEnabled = true })
	d.mu.Lock()
	_, ok := d.stableVersion()
	d.mu.Unlock()
	if ok {
		t.Fatal("unstable snapshot")
	}
	finished := make(chan *redis.Resp, 1)
	go func() { finished <- d.globalScan(&Request{Multi: queryArgs("SCAN", "0")}) }()
	select {
	case <-ready:
	case <-time.After(4 * time.Second):
		close(release)
		t.Fatal("not scanning")
	}
	err := d.FillSlot(&models.Slot{Id: 12, BackendAddr: srv.Addr()})
	close(release)
	if err != nil {
		t.Fatal(err)
	}
	streamRespErrorContains(t, <-finished, "TRYAGAIN")
	if len(d.scans.positions) != 0 || d.slots[0].inflightTotal() != 0 || d.globalActive.Load() != 0 {
		t.Fatal("leak")
	}
}
