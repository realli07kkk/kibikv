package topom

import (
	"bytes"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
	goredis "github.com/redis/go-redis/v9"
)

func (c *compatibilityClient) recv3() *redis.Resp {
	c.t.Helper()
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	budget := 16 << 20
	v, e := c.dec.DecodeRESP3(&budget)
	if e != nil {
		c.t.Fatal(e)
	}
	return v
}
func (c *compatibilityClient) do3(args ...string) *redis.Resp {
	c.t.Helper()
	c.send(args...)
	v := c.recv3()
	if v.IsError() {
		c.t.Fatalf("%q: %s", args, v.Value)
	}
	return v
}

func TestRESP3Valkey(t *testing.T) {
	p, nodes := compatibilityProxy(t, func(c *proxy.Config) {
		c.RESP3Enabled = true
		c.PubSubEnabled = true
		c.TransactionsEnabled = true
		c.BlockingCommandsEnabled = true
		c.ClientExtensionsEnabled = true
		c.ClusterNodesCompat = proxy.ClusterNodesCompatSelf
		c.ClusterDiscoveryEnabled = true
		c.CrossSlotLCSEnabled = true
		c.CrossSlotZSetsEnabled = true
		c.CrossSlotSetsEnabled = true
		c.MemoryExtensionsEnabled = true
		c.GlobalInfoEnabled = true
	})
	c, old := dialCompatibility(t, p), dialCompatibility(t, p)
	k := "{proto}"
	id := int(proxy.Hash([]byte(k)) % models.MaxSlotNum)
	target := nodes[id%2].addr
	sock, e := net.DialTimeout("tcp", target, time.Second)
	if e != nil {
		t.Fatal(e)
	}
	defer sock.Close()
	native := &compatibilityClient{sock, t, redis.NewEncoder(sock), redis.NewDecoder(sock)}
	if v := native.do3("HELLO", "3"); v.Type != redis.TypeMap {
		t.Fatal(v)
	}
	old.do("HSET", k+"h", "a", "1", "b", "2")
	old.do("ZADD", k+"z", "0.75", "m", "inf", "x")
	old.do("SADD", k+"s", "m", "b")
	old.do("XADD", k+"x", "1-0", "k", "v")
	c.send("HGETALL", k+"h")
	c.send("HELLO", "3", "SETNAME", "client-three")
	c.send("HGETALL", k+"h")
	c.send("HELLO", "2")
	c.send("HGETALL", k+"h")
	if !c.recv().IsArray() || c.recv3().Type != redis.TypeMap || c.recv3().Type != redis.TypeMap || !c.recv().IsArray() || !c.recv().IsArray() {
		t.Fatal("protocol ordering")
	}
	if v := c.do3("HELLO", "3"); v.Type != redis.TypeMap || len(v.Array) != 14 || string(v.Array[5].Value) != "3" {
		t.Fatal(v)
	}
	compare := func(cmd ...string) {
		t.Helper()
		got, e := redis.EncodeToBytes(c.do3(cmd...))
		if e != nil {
			t.Fatal(e)
		}
		want, e := redis.EncodeToBytes(native.do3(cmd...))
		if e != nil || !bytes.Equal(got, want) {
			t.Fatalf("%q got %q want %q err=%v", cmd, got, want, e)
		}
	}
	for _, cmd := range [][]string{
		{"GET", k + "missing"}, {"HGETALL", k + "h"}, {"HSCAN", k + "h", "0"}, {"SMEMBERS", k + "s"},
		{"ZRANGE", k + "z", "0", "-1", "WITHSCORES"}, {"ZSCORE", k + "z", "m"}, {"ZMSCORE", k + "z", "m", "absent"},
		{"XREAD", "STREAMS", k + "x", "0"}, {"XINFO", "STREAM", k + "x"}, {"XREAD", "BLOCK", "10", "STREAMS", k + "x", "0"},
		{"BLPOP", k + "missing", ".01"}, {"LCS", k + "none", k + "missing", "IDX"},
		{"EVAL", "redis.setresp(3); return {true,false,{double=3.5},{map={a='b'}},{set={m=true}},{big_number='999999999999999999999999'}}", "1", k},
	} {
		compare(cmd...)
	}
	if v := c.do3("CLIENT", "INFO"); v.Type != redis.TypeVerbatim || !strings.Contains(string(v.Value), "name=client-three") || !strings.Contains(string(v.Value), "resp=3") {
		t.Fatal(v)
	}
	if v := c.do3("CLUSTER", "SHARDS"); len(v.Array) != 1 || v.Array[0].Type != redis.TypeMap || v.Array[0].Array[3].Array[0].Type != redis.TypeMap {
		t.Fatal(v)
	}
	if v := old.do("CLUSTER", "SHARDS"); !v.Array[0].IsArray() {
		t.Fatal("RESP2 snapshot corrupted")
	}
	if v := c.do3("INFO", "AGGREGATE"); v.Type != redis.TypeVerbatim {
		t.Fatal(v)
	}
	if v := c.do3("MEMORY", "STATS"); v.Type != redis.TypeMap {
		t.Fatal(v)
	}
	if v := c.do3("MEMORY", "STATS", target); v.Type != redis.TypeMap {
		t.Fatal(v)
	}
	if v := c.do3("SLOTSMAPPING"); len(v.Array) != 1024 || v.Array[id].Array[3].Type != redis.TypeNull {
		t.Fatal("slot shape")
	}
	if v := old.do("SLOTSMAPPING"); len(v.Array) != 1024 || !v.Array[id].Array[3].IsArray() {
		t.Fatal("RESP2 slot shape")
	}
	if v := c.do3("MGET", k+"missing", "a", "b"); len(v.Array) != 3 || v.Array[1].Type != redis.TypeNull {
		t.Fatal(v)
	}
	if v := old.do("HGETALL", k+"h"); !v.IsArray() {
		t.Fatal(v)
	}
	c.do3("MULTI")
	c.do3("HGETALL", k+"h")
	c.do3("SMEMBERS", k+"s")
	c.do3("GET", k+"no")
	if v := c.do3("EXEC"); len(v.Array) != 3 || v.Array[0].Type != redis.TypeMap || v.Array[1].Type != redis.TypeSet || v.Array[2].Type != redis.TypeNull {
		t.Fatal(v)
	}
	c.do3("WATCH", k)
	old.do("SET", k, "new")
	c.do3("MULTI")
	if v := c.do3("EXEC"); v.Type != redis.TypeNull {
		t.Fatal(v)
	}
	if v := c.do3("SUBSCRIBE", k); v.Type != redis.TypePush {
		t.Fatal(v)
	}
	if v := c.do3("GET", k); string(v.Value) != "new" {
		t.Fatal(v)
	}
	old.do("PUBLISH", k, "async")
	if v := c.recv3(); v.Type != redis.TypePush || string(v.Array[2].Value) != "async" {
		t.Fatal(v)
	}
	if v := c.do3("UNSUBSCRIBE"); v.Type != redis.TypePush || string(v.Array[2].Value) != "0" {
		t.Fatal(v)
	}
	a, b := compatibilityKeys(t)
	for _, key := range []string{a, b} {
		c.do3("ZADD", key, "1.25", "m")
		c.do3("SADD", "s"+key, "member")
		c.do3("SET", "t"+key, "hello")
	}
	if v := c.do3("ZUNION", "2", a, b, "WITHSCORES"); len(v.Array) != 1 || v.Array[0].Array[1].Type != redis.TypeDouble || string(v.Array[0].Array[1].Value) != "2.5" {
		t.Fatal(v)
	}
	if v := c.do3("SINTER", "s"+a, "s"+b); v.Type != redis.TypeSet {
		t.Fatal(v)
	}
	if v := c.do3("LCS", "t"+a, "t"+b, "IDX"); v.Type != redis.TypeMap {
		t.Fatal(v)
	}
	// 半异步 slot 迁移仍由源主库执行包装内的命令，保留 RESP3 的真实类型。
	if e := p.FillSlot(&models.Slot{Id: id, BackendAddr: nodes[1-id%2].addr, MigrateFrom: target, ForwardMethod: models.ForwardSemiAsync}); e != nil {
		t.Fatal(e)
	}
	compare("HGETALL", k+"h")
	compare("ZSCORE", k+"z", "m")
}

func TestRESP3SDKValkey(t *testing.T) {
	p, _ := compatibilityProxy(t, func(c *proxy.Config) {
		c.RESP3Enabled = true
		c.ClientExtensionsEnabled = true
		c.SessionAuth = "front-pass"
	})
	ctx := t.Context()
	for _, proto := range []int{2, 3} {
		client := goredis.NewClient(&goredis.Options{Addr: p.Model().ProxyAddr, Password: "front-pass", ClientName: "sdk", DB: 1, Protocol: proto, DisableIdentity: true, MaxRetries: -1})
		if err := client.HSet(ctx, "{x}h", "n", proto).Err(); err != nil {
			t.Fatal(err)
		}
		if v, err := client.HGetAll(ctx, "{x}h").Result(); err != nil || v["n"] != []string{"2", "3"}[proto-2] {
			t.Fatal(v, err)
		}
		if err := client.Close(); err != nil {
			t.Fatal(err)
		}
	}
	c := dialCompatibility(t, p)
	c.send("HELLO", "3")
	if v := c.recv(); !v.IsError() || !strings.HasPrefix(string(v.Value), "NOAUTH") {
		t.Fatal(v)
	}
	c.do3("HELLO", "3", "AUTH", "default", "front-pass", "SETNAME", "old")
	c.do3("SELECT", "1")
	for _, args := range [][]string{{"HELLO", "2", "AUTH", "default", "wrong", "SETNAME", "new"}, {"HELLO", "2", "SETNAME", "bad name"}, {"HELLO", "4"}, {"HELLO", "2", "AUTH", "default", "front-pass", "unknown-option"}} {
		c.send(args...)
		if v := c.recv3(); !v.IsError() {
			t.Fatal(v)
		}
		if v := c.do3("CLIENT", "INFO"); !strings.Contains(string(v.Value), "name=old") || !strings.Contains(string(v.Value), "db=1") || !strings.Contains(string(v.Value), "resp=3") {
			t.Fatal(v)
		}
	}
	if v := c.do3("HGETALL", "{x}h"); v.Type != redis.TypeMap || string(v.Array[1].Value) != "3" {
		t.Fatal(v)
	}
}
