package topom

import (
	"fmt"
	"strings"
	"testing"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
)

func TestBlockingValkey(t *testing.T) {
	p, nodes := compatibilityProxy(t, func(c *proxy.Config) { c.BlockingCommandsEnabled = true })
	c, x := dialCompatibility(t, p), dialCompatibility(t, p)
	a, b := "{wait}:src", "{wait}:dst"
	id := int(proxy.Hash([]byte(a)) % models.MaxSlotNum)
	node := nodes[id%2]
	blocked := func() bool {
		return strings.Contains(fmt.Sprintf("%s", node.do("INFO", "clients")), "blocked_clients:1\r\n")
	}
	idle := func() bool {
		return strings.Contains(fmt.Sprintf("%s", node.do("INFO", "clients")), "blocked_clients:0\r\n")
	}
	c.do("SELECT", "1")
	c.send("BLPOP", a, b, "0")
	waitMigrationCheck(t, blocked)
	x.do("RPUSH", a, "other-db")
	if !blocked() {
		t.Fatal("wait left selected DB")
	}
	x.do("SELECT", "1")
	x.do("RPUSH", b, "item")
	if v := c.recv(); len(v.Array) != 2 || string(v.Array[0].Value) != b || string(v.Array[1].Value) != "item" {
		t.Fatal(v)
	}
	// 同一客户端从共享连接切到独享连接，第一条命令必须已生效。
	c.send("RPUSH", a, "one", "two", "three")
	c.send("BRPOPLPUSH", a, b, "1")
	c.send("BLMOVE", b, a, "RIGHT", "LEFT", "0.5")
	c.send("BRPOP", a, "1")
	if string(c.recv().Value) != "3" || string(c.recv().Value) != "three" || string(c.recv().Value) != "three" {
		t.Fatal("reply order")
	}
	if v := c.recv(); len(v.Array) != 2 || string(v.Array[1].Value) != "two" {
		t.Fatal(v)
	}
	if v := c.do("BLMPOP", "1", "2", b, a, "LEFT", "COUNT", "2"); len(v.Array) != 2 || string(v.Array[0].Value) != a || len(v.Array[1].Array) != 2 {
		t.Fatal(v)
	}
	if v := c.do("BLPOP", a, ".02"); !v.IsArray() || v.Array != nil {
		t.Fatal(v)
	}
	c.do("ZADD", a, "1", "a", "2", "b", "3", "c")
	for i, op := range []string{"BZPOPMIN", "BZPOPMAX"} {
		if v := c.do(op, b, a, "1"); len(v.Array) != 3 || string(v.Array[1].Value) != []string{"a", "c"}[i] {
			t.Fatal(v)
		}
	}
	if v := c.do("BZMPOP", "1", "2", b, a, "MAX"); len(v.Array) != 2 || len(v.Array[1].Array) != 1 || string(v.Array[1].Array[0].Array[0].Value) != "b" {
		t.Fatal(v)
	}
	c.send("XREAD", "BLOCK", "2000", "STREAMS", a, "$")
	waitMigrationCheck(t, blocked)
	x.do("XADD", a, "*", "f", "v")
	if v := c.recv(); len(v.Array) != 1 || string(v.Array[0].Array[0].Value) != a {
		t.Fatal(v)
	}
	c.do("XGROUP", "CREATE", a, "BLOCK", "$")
	c.send("XREADGROUP", "GROUP", "BLOCK", "STREAMS", "BLOCK", "0", "STREAMS", a, ">")
	waitMigrationCheck(t, blocked)
	x.do("XADD", a, "*", "f", "v2")
	if v := c.recv(); len(v.Array) != 1 || string(v.Array[0].Array[0].Value) != a {
		t.Fatal(v)
	}
	if v := c.do("XREAD", "BLOCK", "10", "STREAMS", a, "$"); !v.IsArray() || v.Array != nil {
		t.Fatal(v)
	}
	c.send("BLPOP", b, "0")
	waitMigrationCheck(t, blocked)
	if e := p.FillSlot(&models.Slot{Id: id, BackendAddr: node.addr, Locked: true}); e != nil {
		t.Fatal(e)
	}
	if v := c.recv(); !v.IsError() || !strings.Contains(string(v.Value), "outcome unknown") {
		t.Fatal(v)
	}
	waitMigrationCheck(t, idle)
	if e := p.FillSlot(&models.Slot{Id: id, BackendAddr: node.addr}); e != nil {
		t.Fatal(e)
	}
	c.send("BLPOP", b, "0")
	waitMigrationCheck(t, blocked)
	c.send("GET", b)
	c.Close()
	waitMigrationCheck(t, idle)
	x.do("RPUSH", b, "retained")
	if v := x.do("LPOP", b); string(v.Value) != "retained" {
		t.Fatal("orphaned pop")
	}
}
