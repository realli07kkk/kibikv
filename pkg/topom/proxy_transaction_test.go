package topom

import (
	"strings"
	"testing"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

func TestTransactionValkey(t *testing.T) {
	p, nodes := compatibilityProxy(t, func(cfg *proxy.Config) {
		cfg.TransactionsEnabled = true
		cfg.BlockingCommandsEnabled = true
		cfg.PubSubEnabled = true
		cfg.SameTagWritesEnabled = true
	})
	c, x := dialCompatibility(t, p), dialCompatibility(t, p)
	a, b := "{tx}a", "{tx}b"
	c.do("SET", a, "other-db")
	c.do("SELECT", "1")
	x.do("SELECT", "1")
	want := func(expected string, cmd ...string) {
		t.Helper()
		if v := c.do(cmd...); string(v.Value) != expected {
			t.Fatal(cmd, v)
		}
	}
	reject := func(prefix string, cmd ...string) {
		t.Helper()
		c.send(cmd...)
		if v := c.recv(); !v.IsError() || !strings.HasPrefix(string(v.Value), prefix) {
			t.Fatal(cmd, v)
		}
	}
	reject("ERR", "EXEC")
	reject("ERR", "DISCARD")
	want("OK", "MULTI")
	if v := c.do("EXEC"); !v.IsArray() || v.Array == nil || len(v.Array) != 0 {
		t.Fatal("empty EXEC", v)
	}
	c.send("MULTI")
	c.send("ECHO", "hello")
	c.send("MSET", a, "1", b, "2")
	c.send("INCR", a)
	c.send("MGET", a, b)
	for _, status := range []string{"OK", "QUEUED", "QUEUED", "QUEUED", "QUEUED"} {
		if v := c.recv(); !v.IsString() || string(v.Value) != status {
			t.Fatal(v)
		}
	}
	if v := x.do("GET", a); v.Value != nil {
		t.Fatal("write before exec", v)
	}
	if v := string(x.do("CLIENT", "LIST").Value); !strings.Contains(v, " multi=4 ") {
		t.Fatal(v)
	}
	result := c.do("EXEC", "NX", a, "IFNE", b, "old")
	if len(result.Array) != 4 || string(result.Array[0].Value) != "hello" || string(result.Array[1].Value) != "OK" || string(result.Array[2].Value) != "2" || len(result.Array[3].Array) != 2 || string(result.Array[3].Array[0].Value) != "2" {
		t.Fatal(result)
	}
	want("OK", "WATCH", a, b)
	want("2", "GET", a)
	x.do("INCR", a)
	want("OK", "MULTI")
	want("QUEUED", "SET", a, "bad")
	if v := c.do("EXEC"); !v.IsArray() || v.Array != nil {
		t.Fatal("missed watch conflict", v)
	}
	want("3", "GET", a)
	want("OK", "WATCH", a)
	want("OK", "UNWATCH")
	x.do("INCR", a)
	want("OK", "MULTI")
	want("QUEUED", "INCR", a)
	if v := c.do("EXEC", "IFEQ", a, "4", "XX", b); len(v.Array) != 1 || string(v.Array[0].Value) != "5" {
		t.Fatal(v)
	}
	want("OK", "MULTI")
	want("QUEUED", "INCR", a)
	if v := c.do("EXEC", "NX", b); v.Array != nil || !v.IsArray() {
		t.Fatal(v)
	}
	want("OK", "MULTI")
	want("QUEUED", "LPUSH", a, "wrongtype")
	want("QUEUED", "INCR", a)
	if v := c.do("EXEC"); len(v.Array) != 2 || !v.Array[0].IsError() || string(v.Array[1].Value) != "6" {
		t.Fatal(v)
	}
	want("OK", "MULTI")
	want("QUEUED", "DEL", a)
	want("OK", "DISCARD")
	for _, bad := range [][]string{
		{"SET", a}, {"MGET", a, "tx"}, {"SET", "another-tag", "bad"}, {"AUTH", "unused"}, {"SELECT", "0"},
		{"UNKNOWN", "k"}, {"CONFIG", "GET", "*"}, {"RENAME", a, "other"}, {"MULTI"}, {"WATCH", a}, {"SUBSCRIBE", a},
		{"XREAD", "BLOCK", "0", "STREAMS", a, "0"}, {"BLPOP", a, "0"}, {"EVAL", "return 1", "1", a},
	} {
		want("OK", "MULTI")
		want("QUEUED", "SET", a, "bad")
		reject("", bad...)
		reject("EXECABORT", "EXEC")
		want("6", "GET", a)
	}
	want("OK", "MULTI")
	want("QUEUED", "DEL", a)
	reject("CROSSSLOT", "EXEC", "NX", "foreign")
	want("6", "GET", a)
	want("OK", "MULTI")
	want("QUEUED", "DEL", a)
	reject("EXECABORT", "EXEC", "IFEQ", a)
	want("6", "GET", a)
	want("OK", "WATCH", a)
	want("OK", "MULTI")
	want("QUEUED", "DEL", a)
	id := int(proxy.Hash([]byte(a)) % models.MaxSlotNum)
	if e := p.FillSlot(&models.Slot{Id: id, BackendAddr: nodes[id%2].addr, Locked: true}); e != nil {
		t.Fatal(e)
	}
	reject("EXECABORT", "EXEC")
	if e := p.FillSlot(&models.Slot{Id: id, BackendAddr: nodes[id%2].addr}); e != nil {
		t.Fatal(e)
	}
	want("6", "GET", a)
	want("OK", "SELECT", "0")
	want("other-db", "GET", a)
	c.send("MULTI")
	c.send("SET", a, "lost")
	for range 2 {
		if v := c.recv(); v.Type != redis.TypeString {
			t.Fatal(v)
		}
	}
	c.Close()
	x.do("SELECT", "0")
	if string(x.do("GET", a).Value) != "other-db" {
		t.Fatal("disconnected client committed queued command")
	}
}
