package topom

import (
	"net"
	"strings"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

func enableTracking(c *proxy.Config) {
	c.RESP3Enabled, c.ClientTrackingEnabled, c.SessionResetEnabled = true, true, true
	c.PubSubEnabled, c.BlockingCommandsEnabled, c.TransactionsEnabled = true, true, true
}

func (c *compatibilityClient) invalidated(keys ...string) {
	c.t.Helper()
	v := c.recv3()
	if v.Type != redis.TypePush || len(v.Array) != 2 || string(v.Array[0].Value) != "invalidate" {
		c.t.Fatalf("expected invalidate, got %s %q", v.Type, v.Value)
	}
	list := v.Array[1]
	if len(keys) == 0 && list.Type == redis.TypeNull {
		return
	}
	if !list.IsArray() || len(list.Array) != len(keys) {
		c.t.Fatalf("push %#v, expected %q", list, keys)
	}
	for i, key := range keys {
		if string(list.Array[i].Value) != key {
			c.t.Fatalf("%q != %q", list.Array[i].Value, key)
		}
	}
}

func (c *compatibilityClient) trackingReject(args ...string) {
	c.t.Helper()
	c.send(args...)
	if v := c.recv3(); !v.IsError() {
		c.t.Fatalf("expected rejection of %q, got %s %q", args, v.Type, v.Value)
	}
}

func TestClientTrackingValkey(t *testing.T) {
	a, b := compatibilityKeys(t)
	p, nodes := compatibilityProxy(t, func(c *proxy.Config) {
		enableTracking(c)
		c.HotKeyCacheEnabled = true
		c.HotKeyCacheKeys = []string{a, b}
		c.HotKeyCacheTTL.Set(5 * time.Second)
		c.ProxyMultiKeyAggregate = true
	})
	c, x := dialCompatibility(t, p), dialCompatibility(t, p)
	x.do("MSET", a, "cold", b, "2")
	x.do("GET", a)
	nodes[0].do("SET", a, "fresh")
	c.trackingReject("CLIENT", "TRACKING", "ON")
	c.do3("HELLO", "3")
	c.trackingReject("CLIENT", "TRACKING", "ON", "BCAST")
	c.trackingReject("CLIENT", "TRACKING", "ON", "REDIRECT", "1")
	c.trackingReject("CLIENT", "CACHING", "YES")
	c.do3("CLIENT", "TRACKING", "ON")
	if v := c.do3("CLIENT", "GETREDIR"); string(v.Value) != "0" {
		t.Fatal(v)
	}
	if v := c.do3("CLIENT", "INFO"); !strings.Contains(string(v.Value), "flags=t ") || !strings.Contains(string(v.Value), "redir=0 ") {
		t.Fatal(string(v.Value))
	}
	for _, cmd := range [][]string{{"CLIENT", "TRACKING", "ON"}, {"SELECT", "1"}, {"BLPOP", a, "0"}, {"HELLO", "2"}, {"SUBSCRIBE", a}, {"AUTH", "pwd"}, {"MULTI"}} {
		c.trackingReject(cmd...)
	}
	if err := p.SwitchMasters(map[int]string{1: nodes[0].addr, 2: nodes[1].addr}); err != nil {
		t.Fatal(err)
	}
	if v := c.do3("GET", a); string(v.Value) != "fresh" {
		t.Fatal("stale hot key", v)
	}
	nodes[0].do("SET", a, "changed")
	c.invalidated(a)
	if v := c.do3("MGET", a, b, a); len(v.Array) != 3 || string(v.Array[0].Value) != "changed" || string(v.Array[1].Value) != "2" {
		t.Fatal(v)
	}
	x.do("SET", b, "3")
	c.invalidated(b)
	c.send("SET", a, "own")
	if v := c.recv3(); string(v.Value) != "OK" {
		t.Fatal("push before reply", v)
	}
	c.invalidated(a)
	binary := a + "\x00\r\n\xff"
	if v := c.do3("GET", binary); v.Type != redis.TypeNull {
		t.Fatal(v)
	}
	nodes[0].do("SET", binary, "new")
	c.invalidated(binary)
	c.do3("GET", a)
	nodes[0].do("FLUSHDB")
	c.invalidated()
	c.do3("CLIENT", "TRACKING", "OFF")
	if v := c.do3("CLIENT", "GETREDIR"); string(v.Value) != "-1" {
		t.Fatal(v)
	}
	c.do3("CLIENT", "TRACKING", "ON", "NOLOOP")
	c.do3("GET", a)
	c.do3("SET", a, "own")
	if v := c.do3("GET", a); string(v.Value) != "own" {
		t.Fatal(v)
	}
	x.do("SET", a, "remote")
	c.invalidated(a)
	c.do3("RESET")
	if v := c.do("CLIENT", "TRACKINGINFO"); !v.IsArray() || string(v.Array[1].Array[0].Value) != "off" {
		t.Fatal(v)
	}
	c.do("SELECT", "1")
}

func TestClientTrackingSplitPushValkey(t *testing.T) {
	a, _ := compatibilityKeys(t)
	b := a + ":second"
	p, _ := compatibilityProxy(t, func(c *proxy.Config) {
		enableTracking(c)
		c.ProxyMultiKeyAggregate = false
	})
	c := dialCompatibility(t, p)
	c.do3("HELLO", "3")
	c.do3("CLIENT", "TRACKING", "ON")
	// 先跟踪两个键。写入第一个键产生的失效推送可与第二条后端应答交错。
	if v := c.do3("MGET", a, b); len(v.Array) != 2 || v.Array[0].Type != redis.TypeNull || v.Array[1].Type != redis.TypeNull {
		t.Fatal(v)
	}
	if v := c.do3("MSET", a, "first", b, "second"); !v.IsString() || string(v.Value) != "OK" {
		t.Fatal("推送不能占用普通应答的位置", v)
	}
	c.invalidated(a)
	c.invalidated(b)
	if v := c.do3("MGET", b, a, b); len(v.Array) != 3 || string(v.Array[0].Value) != "second" ||
		string(v.Array[1].Value) != "first" || string(v.Array[2].Value) != "second" {
		t.Fatal("拆分后重复键位置错误", v)
	}
	c.do3("CLIENT", "TRACKING", "OFF")
}

func TestClientTrackingModesValkey(t *testing.T) {
	a, b := compatibilityKeys(t)
	p, nodes := compatibilityProxy(t, func(c *proxy.Config) {
		enableTracking(c)
		c.ClientTrackingBcastEnabled = true
	})
	c := dialCompatibility(t, p)
	c.do3("HELLO", "3")
	c.do3("CLIENT", "TRACKING", "ON", "OPTIN")
	c.trackingReject("CLIENT", "CACHING", "NO")
	c.do3("CLIENT", "CACHING", "YES")
	c.do3("PING")
	c.do3("GET", a)
	nodes[0].do("SET", a, "skip")
	c.do3("CLIENT", "CACHING", "YES")
	c.trackingReject(strings.Repeat("x", 300))
	c.do3("GET", a)
	nodes[0].do("SET", a, "skip")
	c.send("CLIENT", "CACHING", "YES")
	c.send("MGET", a, b)
	if v := c.recv3(); string(v.Value) != "OK" {
		t.Fatal(v)
	}
	if v := c.recv3(); len(v.Array) != 2 || string(v.Array[0].Value) != "skip" {
		t.Fatal(v)
	}
	nodes[0].do("SET", a, "1")
	c.invalidated(a)
	nodes[1].do("SET", b, "2")
	c.invalidated(b)
	c.do3("CLIENT", "TRACKING", "OFF")
	c.do3("CLIENT", "TRACKING", "ON", "OPTOUT")
	c.do3("CLIENT", "CACHING", "NO")
	c.do3("GET", b)
	nodes[1].do("SET", b, "skip")
	c.do3("GET", a)
	nodes[0].do("SET", a, "3")
	c.invalidated(a)
	c.do3("CLIENT", "TRACKING", "OFF")
	prefix := "bcast\x00"
	c.trackingReject("CLIENT", "TRACKING", "ON", "BCAST", "PREFIX", "a", "PREFIX", "ab")
	c.do3("CLIENT", "TRACKING", "ON", "BCAST", "PREFIX", prefix)
	info := c.do3("CLIENT", "TRACKINGINFO")
	if info.Type != redis.TypeMap || info.Array[1].Type != redis.TypeSet || string(info.Array[5].Array[0].Value) != prefix {
		t.Fatal(info)
	}
	nodes[0].do("SET", a, "4")
	nodes[1].do("SET", prefix+b, "5")
	c.invalidated(prefix + b)
	c.do3("CLIENT", "TRACKING", "OFF")
	c.do3("CLIENT", "TRACKING", "ON", "BCAST")
	if v := c.do3("CLIENT", "TRACKINGINFO"); len(v.Array[5].Array) != 1 || len(v.Array[5].Array[0].Value) != 0 {
		t.Fatal(v)
	}
	if e := p.FillSlot(&models.Slot{Id: 0, BackendAddr: nodes[1].addr, BackendAddrGroupId: 2}); e != nil {
		t.Fatal(e)
	}
	c.SetReadDeadline(time.Now().Add(3 * time.Second))
	budget := 1024
	_, err := c.dec.DecodeRESP3(&budget)
	if e, ok := err.(net.Error); err == nil || ok && e.Timeout() {
		t.Fatalf("topology change must disconnect: %v", err)
	}
}

func TestClientTrackingQuotaValkey(t *testing.T) {
	p, _ := compatibilityProxy(t, func(c *proxy.Config) {
		enableTracking(c)
		c.DedicatedMaxConnections = 1
		c.DedicatedMaxPerUser = 1
		c.DedicatedMaxPerNode = 1
	})
	c := dialCompatibility(t, p)
	c.do3("HELLO", "3")
	c.trackingReject("CLIENT", "TRACKING", "ON")
	if v := c.do3("CLIENT", "GETREDIR"); string(v.Value) != "-1" {
		t.Fatal(v)
	}
	// 第二台主库配额不足，第一台应已归还，阻塞命令能重新占用唯一名额。
	c.do3("RPUSH", "list", "value")
	if v := c.do3("BLPOP", "list", "1"); len(v.Array) != 2 {
		t.Fatal(v)
	}
}

func TestClientTrackingReactorValkey(t *testing.T) {
	a, _ := compatibilityKeys(t)
	p, nodes := compatibilityProxy(t, func(c *proxy.Config) {
		enableTracking(c)
		c.ProxyEngine = proxy.EngineReactor
		c.ProxyEngineExperimental = true
		c.WaitEnabled = true
	})
	c := dialCompatibility(t, p)
	c.do3("HELLO", "3")
	c.trackingReject("CLIENT", "TRACKING", "ON", "NOLOOP")
	c.do3("CLIENT", "TRACKING", "ON")
	for i := 0; i < 12; i++ {
		c.send("GET", a)
		c.send("SET", a, "v")
		if v := c.recv3(); i == 0 && v.Type != redis.TypeNull || i > 0 && string(v.Value) != "v" {
			t.Fatal(i, v)
		}
		if v := c.recv3(); string(v.Value) != "OK" {
			t.Fatal(i, v)
		}
		c.invalidated(a)
	}
	if v := c.do3("WAIT", "0", "100"); string(v.Value) != "0" {
		t.Fatal(v)
	}
	c.do3("GET", a)
	nodes[0].do("SET", a, "other")
	c.invalidated(a)
	c.send("RESET")
	c.send("PING")
	if v := c.recv(); string(v.Value) != "RESET" {
		t.Fatal(v)
	}
	if v := c.recv(); string(v.Value) != "PONG" {
		t.Fatal(v)
	}
}
