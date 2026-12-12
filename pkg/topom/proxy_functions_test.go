package topom

import (
	"strings"
	"testing"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

// 只在由本测试创建、关闭持久化的本机临时进程中安装夹具。Proxy 不安装或修补函数库。
func TestFunctionsValkey(t *testing.T) {
	p, nodes := compatibilityProxy(t, func(c *proxy.Config) { c.FunctionCallEnabled = true; c.RESP3Enabled = true })
	a, b := compatibilityKeys(t)
	source := `#!lua name=fixture
redis.register_function{function_name='read_key',callback=function(keys,args) return redis.call('GET', keys[1]) end,flags={'no-writes'}}
redis.register_function('set_key',function(keys,args) return redis.call('SET',keys[1],args[1]) end)
redis.register_function{function_name='zero',callback=function(keys,args) return args[1] end,flags={'no-writes'}}
`
	nodes[0].do("FUNCTION", "LOAD", source)
	c := dialCompatibility(t, p)
	reject := func(contains string, args ...string) {
		t.Helper()
		c.send(args...)
		v := c.recv()
		if !v.IsError() || !strings.Contains(string(v.Value), contains) {
			t.Fatal(args, v)
		}
	}
	reject("inconsistent", "FUNCTION", "LIST")
	reject("inconsistent", "FUNCTION", "STATS")
	if v := c.do("FUNCTION", "LIST", "LIBRARYNAME", "fix*", "ON", nodes[0].addr); len(v.Array) != 1 || string(v.Array[0].Array[1].Value) != "fixture" || len(v.Array[0].Array) != 6 {
		t.Fatal(v)
	}
	if v := c.do("FUNCTION", "LIST", "ON", nodes[1].addr); v.Array == nil || len(v.Array) != 0 {
		t.Fatal(v)
	}
	reject("not found", "FCALL_RO", "read_key", "1", b)
	if v := c.do("FCALL_RO", "zero", "0", b); string(v.Value) != b {
		t.Fatal("zero key routed by argument")
	}
	reject("ERR", "FUNCTION", "LOAD", source)
	reject("ERR", "FUNCTION", "FLUSH")
	reject("ERR", "FUNCTION", "LIST", "WITHCODE")
	nodes[1].do("FUNCTION", "LOAD", source)
	if v := c.do("FUNCTION", "LIST"); len(v.Array) != 1 || len(v.Array[0].Array[5].Array) != 3 {
		t.Fatal(v)
	}
	if v := c.do("FUNCTION", "STATS"); len(v.Array) != 4 || v.Array[1].Value != nil {
		t.Fatal(v)
	}
	for i, key := range []string{a, b} {
		c.do("FCALL", "set_key", "1", key, "v"+key)
		if nodes[i].get(key) != "v"+key {
			t.Fatal("wrong shard")
		}
		if v := c.do("FCALL_RO", "read_key", "1", key); string(v.Value) != "v"+key {
			t.Fatal(v)
		}
	}
	reject("CROSSSLOT", "FCALL", "set_key", "2", a, b, "bad")
	reject("write", "FCALL_RO", "set_key", "1", a, "bad")
	id := int(proxy.Hash([]byte(a)) % models.MaxSlotNum)
	if e := p.FillSlot(&models.Slot{Id: id, BackendAddr: nodes[1].addr, MigrateFrom: nodes[0].addr}); e != nil {
		t.Fatal(e)
	}
	reject("TRYAGAIN", "FCALL", "set_key", "1", a, "bad")
	if nodes[0].get(a) != "v"+a {
		t.Fatal("write reached migration source")
	}
	if e := p.FillSlot(&models.Slot{Id: id, BackendAddr: nodes[0].addr}); e != nil {
		t.Fatal(e)
	}
	c.do3("HELLO", "3")
	if v := c.do3("FUNCTION", "LIST"); len(v.Array) != 1 || v.Array[0].Type != redis.TypeMap || v.Array[0].Array[5].Array[0].Array[5].Type != redis.TypeSet {
		t.Fatal(v)
	}
	if v := c.do3("FUNCTION", "STATS"); v.Type != redis.TypeMap || v.Array[1].Type != redis.TypeNull || v.Array[3].Type != redis.TypeMap {
		t.Fatal(v)
	}
	if v := c.do3("FCALL_RO", "read_key", "1", a); string(v.Value) != "v"+a {
		t.Fatal(v)
	}
	// 以路由切换模拟遗漏库的新主库。函数调用不应在其他节点重试。
	other := startMigrationRedis(t, migrationServerBinary(t), "--codis-enabled", "yes")
	if e := p.FillSlot(&models.Slot{Id: id, BackendAddr: other.addr}); e != nil {
		t.Fatal(e)
	}
	c.send("FCALL", "set_key", "1", a, "bad")
	if v := c.recv3(); !v.IsError() || !strings.Contains(string(v.Value), "not found") {
		t.Fatal(v)
	}
	if nodes[0].get(a) != "v"+a {
		t.Fatal("replayed on previous owner")
	}
}
