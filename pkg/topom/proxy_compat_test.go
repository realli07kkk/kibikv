package topom

import (
	"crypto/sha1"
	"fmt"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis"

	goredis "github.com/redis/go-redis/v9"
)

// 使用两个回环实例和真实 Proxy。仅使用本测试创建的实例和临时空目录。
func compatibilityProxy(t *testing.T, configure func(*proxy.Config)) (*proxy.Proxy, []*migrationRedis) {
	t.Helper()
	bin := migrationServerBinary(t)
	nodes := []*migrationRedis{startMigrationRedis(t, bin, "--codis-enabled", "yes"), startMigrationRedis(t, bin, "--codis-enabled", "yes")}
	cfg := proxy.NewDefaultConfig()
	cfg.AdminAddr, cfg.ProxyAddr = "127.0.0.1:0", "127.0.0.1:0"
	cfg.BackendNumberDatabases = 2
	cfg.ProxyHeapPlaceholder, cfg.ProxyMaxOffheapBytes = 0, 0
	cfg.ProxyRawPassthrough = true
	configure(cfg)
	p, e := proxy.New(cfg)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { p.Close() })
	slots := make([]*models.Slot, models.MaxSlotNum)
	for i := range slots {
		shard := i % len(nodes)
		slots[i] = &models.Slot{Id: i, BackendAddr: nodes[shard].addr, BackendAddrGroupId: shard + 1}
	}
	if e = p.FillSlots(slots); e != nil {
		t.Fatal(e)
	}
	if e = p.Start(); e != nil {
		t.Fatal(e)
	}
	return p, nodes
}

type compatibilityClient struct {
	net.Conn
	t   *testing.T
	enc *redis.Encoder
	dec *redis.Decoder
}

func dialCompatibility(t *testing.T, p *proxy.Proxy) *compatibilityClient {
	t.Helper()
	c, e := net.DialTimeout("tcp", p.Model().ProxyAddr, time.Second)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { c.Close() })
	return &compatibilityClient{c, t, redis.NewEncoder(c), redis.NewDecoder(c)}
}
func (c *compatibilityClient) send(a ...string) {
	c.t.Helper()
	m := make([]*redis.Resp, len(a))
	for i, k := range a {
		m[i] = redis.NewBulkBytes([]byte(k))
	}
	c.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if e := c.enc.EncodeMultiBulk(m, true); e != nil {
		c.t.Fatal(e)
	}
}
func (c *compatibilityClient) recv() *redis.Resp {
	c.t.Helper()
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	v, e := c.dec.Decode()
	if e != nil {
		c.t.Fatal(e)
	}
	return v
}
func (c *compatibilityClient) do(a ...string) *redis.Resp {
	c.t.Helper()
	c.send(a...)
	v := c.recv()
	if v.IsError() {
		c.t.Fatalf("%q: %s", a, v.Value)
	}
	return v
}

func TestGlobalScanValkey(t *testing.T) {
	p, nodes := compatibilityProxy(t, func(c *proxy.Config) { c.GlobalScanEnabled = true })
	c := dialCompatibility(t, p)
	c.do("SET", "row:other-db", "no")
	c.do("SELECT", "1")
	var want []string
	for i := range 180 {
		k := fmt.Sprintf("row:%03d\x00\xff", i)
		if i < 100 {
			k += "{same}"
		}
		want = append(want, k)
		c.do("SET", k, "v")
	}
	c.do("LPUSH", "row:list", "ignored")
	c.do("SET", "ignored", "v")
	cursor := "0"
	var keys []string
	pages := 0
	for {
		v := c.do("SCAN", cursor, "MATCH", "row:*", "TYPE", "STRING", "COUNT", "7")
		if !v.IsArray() || len(v.Array) != 2 || !v.Array[0].IsBulkBytes() || !v.Array[1].IsArray() {
			t.Fatal(v)
		}
		cursor = string(v.Array[0].Value)
		for _, x := range v.Array[1].Array {
			keys = append(keys, string(x.Value))
		}
		pages++
		if cursor == "0" {
			break
		}
		if pages > 1024 {
			t.Fatal("scan did not terminate")
		}
		if pages == 2 {
			c.Close()
			c = dialCompatibility(t, p)
			c.send("SCAN", cursor, "MATCH", "row:*", "TYPE", "string")
			if !c.recv().IsError() {
				t.Fatal("cursor crossed DB")
			}
			c.do("SELECT", "1")
		}
	}
	slices.Sort(want)
	slices.Sort(keys)
	if !slices.Equal(slices.Compact(keys), want) {
		t.Fatalf("got %d keys after %d pages, want %d", len(keys), pages, len(want))
	}
	for _, node := range nodes {
		node.do("SELECT", "1")
		if node.do("DBSIZE").(int64) == 0 {
			t.Fatal("shard had no data")
		}
	}
}

func TestGlobalDBSizeValkey(t *testing.T) {
	p, nodes := compatibilityProxy(t, func(c *proxy.Config) { c.GlobalDBSizeEnabled = true })
	c := dialCompatibility(t, p)
	size := func(n int) {
		t.Helper()
		if v := c.do("DBSIZE"); !v.IsInt() || string(v.Value) != fmt.Sprint(n) {
			t.Fatal(n, v)
		}
	}
	size(0)
	for i := range 40 {
		c.do("SET", fmt.Sprint(i), "v")
	}
	size(40)
	// 旧分片上残留的同名键不属于该节点，不能重复计数。
	wrong := 1 - int(proxy.Hash([]byte("1"))%2)
	nodes[wrong].do("SET", "1", "orphan")
	size(40)
	c.do("SELECT", "1")
	size(0)
	c.do("SET", "second", "db")
	size(1)
	c.do("SELECT", "0")
	size(40)
}

func TestGlobalInfoValkey(t *testing.T) {
	p, nodes := compatibilityProxy(t, func(c *proxy.Config) { c.GlobalInfoEnabled = true })
	c := dialCompatibility(t, p)
	c.do("SET", "default", "v")
	c.do("SELECT", "1")
	c.do("SET", "second", "v", "PX", "600000")
	c.do("SET", "third", "v")
	info := string(c.do("INFO", "AGGREGATE").Value)
	for _, part := range []string{"# Aggregate\r\nprimary_count:2\r\nslot_count:1024\r\n", "# Clients\r\n", "# Memory\r\n", "# Stats\r\n",
		"# Keyspace\r\ndb1:keys=2,expires=1,avg_ttl=", "used_memory:", "unlimited_primaries:2\r\nmaxmemory:0\r\n"} {
		if !strings.Contains(info, part) {
			t.Fatalf("%q missing from %s", part, info)
		}
	}
	if strings.Contains(info, "db0:") || strings.Contains(info, "run_id:") {
		t.Fatal(info)
	}
	info = string(c.do("info", "aggregate", "keyspace").Value)
	if strings.Contains(info, "# Memory") || !strings.Contains(info, "db1:keys=2") {
		t.Fatal(info)
	}
	for _, node := range nodes {
		raw := string(c.do("INFO", node.addr, "server").Value)
		if !strings.Contains(raw, "run_id:") || strings.Contains(raw, "# Aggregate") {
			t.Fatal("legacy address query changed")
		}
	}
	if raw := string(c.do("INFO").Value); !strings.Contains(raw, "run_id:") || strings.Contains(raw, "# Aggregate") {
		t.Fatal("legacy INFO changed")
	}
}

func TestObjectMemoryValkey(t *testing.T) {
	p, nodes := compatibilityProxy(t, func(c *proxy.Config) {
		c.MemoryExtensionsEnabled = true
		c.GlobalRandomKeyEnabled = true
		c.ObjectEnabled = true
		c.ProxyTimeEnabled = true
	})
	c := dialCompatibility(t, p)
	v := c.do("TIME")
	if !v.IsArray() || len(v.Array) != 2 || len(v.Array[0].Value) != 10 {
		t.Fatal(v)
	}
	if v := c.do("RANDOMKEY"); !v.IsBulkBytes() || v.Value != nil {
		t.Fatal(v)
	}
	for i := range 10 {
		key := fmt.Sprintf("key:%d", i)
		c.do("SET", key, "314")
		if got := string(c.do("oBJECT", "encoding", key).Value); got != "int" {
			t.Fatal(got)
		}
		if v := c.do("MEMORY", "USAGE", key, "samples", "1"); !v.IsInt() {
			t.Fatal(v)
		}
	}
	c.do("SELECT", "1")
	c.do("SET", "\x00second", "x")
	if v := string(c.do("RANDOMKEY").Value); v != "\x00second" {
		t.Fatal(v)
	}
	if v := c.do("OBJECT", "encoding", "key:1"); v.Value != nil {
		t.Fatal(v)
	}
	stats := c.do("memory", "stats")
	if !stats.IsArray() || len(stats.Array) < 4 || len(stats.Array)%2 != 0 {
		t.Fatal(stats)
	}
	fields := map[string]string{}
	for i := 0; i < len(stats.Array); i += 2 {
		fields[string(stats.Array[i].Value)] = string(stats.Array[i+1].Value)
	}
	if fields["keys.count"] != "11" || fields["primary.count"] != "2" || fields["keys.bytes-per-key"] == "" {
		t.Fatal(fields)
	}
	for _, n := range nodes {
		if v := c.do("MEMORY", "DOCTOR", n.addr); !v.IsBulkBytes() || len(v.Value) == 0 {
			t.Fatal(v)
		}
		if v := c.do("MEMORY", "STATS", n.addr); !v.IsArray() || len(v.Array) <= len(stats.Array) {
			t.Fatal(v)
		}
	}
	c.send("MEMORY", "PURGE")
	if !c.recv().IsError() {
		t.Fatal("purge allowed")
	}
	c.do("PING")
}

func TestClusterDiscoveryValkey(t *testing.T) {
	p, nodes := compatibilityProxy(t, func(c *proxy.Config) {
		c.ClusterNodesCompat = proxy.ClusterNodesCompatSelf
		c.ClusterDiscoveryEnabled = true
		c.SentinelDiscoveryEnabled = true
	})
	addr := p.Model().ProxyAddr
	ctx := t.Context()
	direct := goredis.NewClient(&goredis.Options{Addr: addr, Protocol: 2, DisableIdentity: true, MaxRetries: -1})
	defer direct.Close()
	slots, e := direct.ClusterSlots(ctx).Result()
	if e != nil || len(slots) != 1 || slots[0].Start != 0 || slots[0].End != 16383 || len(slots[0].Nodes) != 1 || slots[0].Nodes[0].Addr != addr {
		t.Fatal(slots, e)
	}
	shards, e := direct.ClusterShards(ctx).Result()
	if e != nil || len(shards) != 1 || len(shards[0].Slots) != 1 || shards[0].Slots[0].End != 16383 || len(shards[0].Nodes) != 1 || shards[0].Nodes[0].ID != slots[0].Nodes[0].ID || shards[0].Nodes[0].Role != "master" {
		t.Fatal(shards, e)
	}
	if info, e := direct.ClusterInfo(ctx).Result(); e != nil || !strings.Contains(info, "cluster_slots_assigned:16384\r\n") {
		t.Fatal(info, e)
	}
	if slot, e := direct.ClusterKeySlot(ctx, "foo").Result(); e != nil || slot != 12182 {
		t.Fatal(slot, e)
	}
	cluster := goredis.NewClusterClient(&goredis.ClusterOptions{Addrs: []string{addr}, DisableIdentity: true, Protocol: 2, MaxRedirects: -1, ReadOnly: true})
	defer cluster.Close()
	for i := range 12 {
		k := fmt.Sprint("sdk:", i)
		v := fmt.Sprint("value-", i)
		if err := cluster.Set(ctx, k, v, 0).Err(); err != nil {
			t.Fatal(err)
		}
		if got, e := cluster.Get(ctx, k).Result(); e != nil || got != v {
			t.Fatal(k, got, e)
		}
		if got := nodes[proxy.Hash([]byte(k))%2].get(k); got != v {
			t.Fatal("wrong physical route", k, got)
		}
	}
	for _, node := range nodes {
		if node.do("DBSIZE").(int64) == 0 {
			t.Fatal("one shard unused")
		}
	}
}

func TestScriptCacheValkey(t *testing.T) {
	p, nodes := compatibilityProxy(t, func(c *proxy.Config) { c.ScriptLoadEnabled = true })
	c := dialCompatibility(t, p)
	body := "return redis.call('GET',KEYS[1])"
	sha := fmt.Sprintf("%x", sha1.Sum([]byte(body)))
	missing := strings.Repeat("0", 40)
	check := func(want string) {
		t.Helper()
		v := c.do("script", "exists", sha, missing, sha)
		if len(v.Array) != 3 || string(v.Array[0].Value) != want || string(v.Array[1].Value) != "0" || string(v.Array[2].Value) != want {
			t.Fatal(v)
		}
	}
	check("0")
	if got := nodes[0].do("SCRIPT", "LOAD", body); fmt.Sprint(got) != sha {
		t.Fatal(got)
	}
	check("0")
	if got := string(c.do("SCRIPT", "LOAD", body).Value); got != sha {
		t.Fatal(got)
	}
	check("1")
	// 不清理服务端脚本缓存，验证重复加载幂等。
	if got := string(c.do("SCRIPT", "load", body).Value); got != sha {
		t.Fatal(got)
	}
	var covered [2]bool
	for i := range 10 {
		k := fmt.Sprintf("lua:%d", i)
		c.do("SET", k, k)
		if got := string(c.do("EVALSHA", sha, "1", k).Value); got != k {
			t.Fatal(k, got)
		}
		covered[proxy.Hash([]byte(k))%2] = true
	}
	if !covered[0] || !covered[1] {
		t.Fatal("missing shard")
	}
	c.send("SCRIPT", "FLUSH")
	if v := c.recv(); !v.IsError() {
		t.Fatal(v)
	}
	check("1")
}

func TestGuardedWritesValkey(t *testing.T) {
	p, _ := compatibilityProxy(t, func(c *proxy.Config) {
		c.SameTagWritesEnabled = true
		c.RestoreEnabled = true
		c.RestoreReplaceEnabled = true
		c.GlobalDBSizeEnabled = true
	})
	c := dialCompatibility(t, p)
	expect := func(value string, args ...string) {
		t.Helper()
		if got := string(c.do(args...).Value); got != value {
			t.Fatalf("%s got %q want %q", args[0], got, value)
		}
	}
	a, b, other := "a{demo}", "\x00b{demo}", "c{demo}"
	expect("1", "MSETNX", a, "\x0f", b, "\x03")
	expect("0", "msetnx", a, "z", other, "missing")
	if c.do("GET", other).Value != nil {
		t.Fatal("partial write")
	}
	expect("1", "BITOP", "xor", other, a, b)
	expect("\x0c", "GET", other)
	expect("0", "RENAMENX", other, b)
	expect("OK", "RENAME", other, b)
	if c.do("GET", other).Value != nil {
		t.Fatal("source remains")
	}
	expect("\x0c", "GET", b)
	expect("1", "RENAMENX", b, other)
	data := string(c.do("DUMP", other).Value)
	if len(data) < 10 {
		t.Fatal("missing payload")
	}
	expect("OK", "RESTORE", b, "0", data)
	expect("\x0c", "GET", b)
	c.send("RESTORE", a, "0", data)
	if v := c.recv(); !v.IsError() || !strings.Contains(string(v.Value), "BUSYKEY") {
		t.Fatal(v)
	}
	expect("\x0f", "GET", a)
	c.send("RESTORE", a, "0", data[:len(data)-1]+string([]byte{data[len(data)-1] ^ 1}), "REPLACE")
	if v := c.recv(); !v.IsError() {
		t.Fatal("bad checksum accepted")
	}
	expect("\x0f", "GET", a)
	expect("OK", "restore", a, "600000", data, "replace")
	expect("\x0c", "GET", a)
	expect("3", "DBSIZE")
	c.send("RENAME", a, "foreign")
	if v := c.recv(); !v.IsError() || !strings.Contains(string(v.Value), "CROSSSLOT") {
		t.Fatal(v)
	}
	expect("\x0c", "GET", a)
	c.do("SELECT", "1")
	expect("OK", "RESTORE", a, "0", data)
	expect("1", "DBSIZE")
}

func compatibilityKeys(t *testing.T) (string, string) {
	t.Helper()
	keys := [2]string{}
	for i := range 100 {
		k := fmt.Sprintf("key:{group-%d}", i)
		keys[proxy.Hash([]byte(k))%2] = k
		if keys[0] != "" && keys[1] != "" {
			return keys[0], keys[1]
		}
	}
	t.Fatal("no keys on opposite shards")
	return "", ""
}

func compatMembers(t *testing.T, v *redis.Resp, want ...string) {
	t.Helper()
	if !v.IsArray() || v.Array == nil {
		t.Fatal("not a non-null array", v)
	}
	got := make([]string, 0, len(v.Array))
	for _, item := range v.Array {
		if !item.IsBulkBytes() || item.Value == nil {
			t.Fatal(item)
		}
		got = append(got, string(item.Value))
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestCrossSlotSetsValkey(t *testing.T) {
	p, _ := compatibilityProxy(t, func(c *proxy.Config) { c.CrossSlotSetsEnabled = true; c.CrossSlotTouchEnabled = true })
	c := dialCompatibility(t, p)
	a, b := compatibilityKeys(t)
	c.do("SET", a, "wrong")
	c.do("SELECT", "1")
	missing := "never"
	c.do("SADD", a, "a", "both", "\xff\x00", "")
	c.do("SADD", b, "b", "both", "\xff\x00", "")
	compatMembers(t, c.do("sinter", a, b, a), "", "both", "\xff\x00")
	compatMembers(t, c.do("sunion", b, a, b, missing), "a", "b", "both", "\xff\x00", "")
	compatMembers(t, c.do("sdiff", b, a), "b")
	compatMembers(t, c.do("SDIFF", b, a, b))
	compatMembers(t, c.do("SINTER", a, b, missing))
	for _, limit := range []int{0, 1, 2, 4} {
		want := 3
		if limit > 0 {
			want = min(limit, 3)
		}
		if got := string(c.do("SINTERCARD", "2", a, b, "LIMIT", fmt.Sprint(limit)).Value); got != fmt.Sprint(want) {
			t.Fatal(limit, got)
		}
	}
	if got := string(c.do("TOUCH", a, b, a, missing).Value); got != "3" {
		t.Fatal(got)
	}
	c.do("PEXPIRE", b, "1")
	time.Sleep(10 * time.Millisecond)
	if got := string(c.do("TOUCH", a, b).Value); got != "1" {
		t.Fatal(got)
	}
	compatMembers(t, c.do("SINTER", a, b))
	entries := []string{}
	for i := range 1100 {
		entries = append(entries, fmt.Sprintf("m%d", i))
	}
	c.do(append([]string{"SADD", b}, entries...)...)
	compatMembers(t, c.do("SUNION", a, b), append(entries, "a", "both", "\xff\x00", "")...)
	c.do("SELECT", "0")
	c.send("SINTER", b, a)
	if v := c.recv(); !v.IsError() || !strings.HasPrefix(string(v.Value), "WRONGTYPE") {
		t.Fatal(v)
	}
}

func compareCrossReply(t *testing.T, c *compatibilityClient, split, local []string) {
	t.Helper()
	actual, e := redis.EncodeToBytes(c.do(split...))
	if e != nil {
		t.Fatal(e)
	}
	want, e := redis.EncodeToBytes(c.do(local...))
	if e != nil {
		t.Fatal(e)
	}
	if string(actual) != string(want) {
		t.Fatalf("%q got %q want %q", split, actual, want)
	}
}
func TestCrossSlotZSetsValkey(t *testing.T) {
	p, _ := compatibilityProxy(t, func(c *proxy.Config) { c.CrossSlotZSetsEnabled = true })
	c := dialCompatibility(t, p)
	a, b := compatibilityKeys(t)
	shadow := "copy:" + a
	first := []string{"-2", "a", "0", "zero", "-2", "\xff", "1", "both", "inf", "high", "0.375", "f", "1e-9", "tiny", "1.25e+21", "huge", "2", ""}
	second := []string{"3", "b", "1", "both", "-inf", "high", "-4", "zero", "0.125", "f", "-2", "\x00", "1", ""}
	c.do(append([]string{"ZADD", a}, first...)...)
	for _, k := range []string{b, shadow} {
		c.do(append([]string{"ZADD", k}, second...)...)
	}
	compare := func(cmd string, opts ...string) {
		t.Helper()
		compareCrossReply(t, c, append([]string{cmd, "2", a, b}, opts...), append([]string{cmd, "2", a, shadow}, opts...))
	}
	for _, op := range []string{"ZUNION", "ZINTER", "ZDIFF"} {
		compare(op)
		compare(op, "WITHSCORES")
		if op == "ZDIFF" {
			continue
		}
		for _, ag := range []string{"min", "max", "sum"} {
			compare(op, "weights", "-1.5", "0", "aggregate", ag, "withscores")
			compare(op, "AGGREGATE", ag, "WEIGHTS", "3", "1.25", "WITHSCORES")
		}
		compareCrossReply(t, c, []string{op, "3", a, b, b, "WEIGHTS", "1", "2", "3", "WITHSCORES"}, []string{op, "3", a, shadow, shadow, "WEIGHTS", "1", "2", "3", "WITHSCORES"})
	}
	compare("ZINTERCARD")
	compare("ZINTERCARD", "LIMIT", "2")
	for _, k := range []string{b, shadow} {
		c.do("DEL", k)
		c.do("SADD", k, "b", "both", "zero")
	}
	compare("ZUNION", "withscores")
	compare("ZINTER", "WEIGHTS", "1", "0.5", "WITHSCORES")
	compare("ZDIFF", "WITHSCORES")
	c.do("SET", b, "wrong")
	c.send("ZUNION", "2", a, b)
	if got := c.recv(); !got.IsError() || !strings.HasPrefix(string(got.Value), "WRONGTYPE") {
		t.Fatal(got)
	}
}

func TestCrossSlotLCSValkey(t *testing.T) {
	p, _ := compatibilityProxy(t, func(c *proxy.Config) { c.CrossSlotLCSEnabled = true })
	c := dialCompatibility(t, p)
	a, b := compatibilityKeys(t)
	shadow := "copy:" + a
	for _, values := range [][2]string{{"ohmytext", "mynewtext"}, {"abcbdab", "bdcaba"}, {"", "foo"}, {"a\x00b\xffdef", "a\x00b\xffXef"}, {"equal", "equal"}, {"AYZ", "xyz"}, {"xxaabxxa", "aaaaa"}} {
		c.do("SET", a, values[0])
		c.do("SET", b, values[1])
		c.do("SET", shadow, values[1])
		for _, opts := range [][]string{nil, {"LEN"}, {"IDX"}, {"IDX", "WITHMATCHLEN"}, {"IDX", "MINMATCHLEN", "2", "WITHMATCHLEN"}, {"IDX", "MINMATCHLEN", "42"}} {
			compareCrossReply(t, c, append([]string{"LCS", a, b}, opts...), append([]string{"LCS", a, shadow}, opts...))
		}
	}
	c.do("DEL", b)
	if v := c.do("LCS", a, b); !v.IsBulkBytes() || v.Value == nil || len(v.Value) != 0 {
		t.Fatal(v)
	}
}
