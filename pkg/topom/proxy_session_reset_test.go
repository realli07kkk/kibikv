package topom

import (
	"fmt"
	"strings"
	"testing"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

func TestResetConnectionValkey(t *testing.T) {
	p, _ := compatibilityProxy(t, func(cfg *proxy.Config) {
		cfg.SessionAuth = "session-only"
		cfg.SessionResetEnabled = true
		cfg.ClientExtensionsEnabled = true
		cfg.TransactionsEnabled = true
		cfg.PubSubEnabled = true
		cfg.RESP3Enabled = true
	})
	c := dialCompatibility(t, p)
	reset := func() {
		t.Helper()
		if v := c.do("RESET"); !v.IsString() || string(v.Value) != "RESET" {
			t.Fatal(v)
		}
		c.send("GET", "v")
		if v := c.recv(); !v.IsError() || !strings.HasPrefix(string(v.Value), "NOAUTH") {
			t.Fatal(v)
		}
		c.do("AUTH", "session-only")
	}
	reset()
	id := string(c.do("CLIENT", "ID").Value)
	c.do("CLIENT", "SETINFO", "LIB-NAME", "driver")
	c.do("CLIENT", "SETINFO", "LIB-VER", "3")
	c.do("SELECT", "1")
	c.do3("HELLO", "3", "SETNAME", "reserved")
	c.do3("WATCH", "v")
	c.do3("MULTI")
	c.do3("SET", "v", "should-not-commit")
	reset()
	if v := c.do("CLIENT", "GETNAME"); !v.IsBulkBytes() || v.Value != nil {
		t.Fatal("not RESP2 null", v)
	}
	if v := string(c.do("CLIENT", "INFO").Value); !strings.Contains(v, "lib-name=driver lib-ver=3") || !strings.Contains(v, "db=0") || !strings.Contains(v, "id="+id+" ") {
		t.Fatal(v)
	}
	c.send("EXEC")
	if !c.recv().IsError() {
		t.Fatal("transaction survived")
	}
	c.do("SELECT", "1")
	if v := c.do("GET", "v"); v.Value != nil {
		t.Fatal("queued write executed")
	}
	c.send("SUBSCRIBE", "news")
	c.send("RESET")
	c.send("AUTH", "session-only")
	pubsubFrame(t, c.recv(), "subscribe", "news", "1")
	if v := c.recv(); string(v.Value) != "RESET" {
		t.Fatal(v)
	}
	if v := c.recv(); string(v.Value) != "OK" {
		t.Fatal(v)
	}
	if v := c.do("PUBLISH", "news", "message"); string(v.Value) != "0" {
		t.Fatal(v)
	}
	c.send("RESET", "unexpected")
	if !c.recv().IsError() {
		t.Fatal("arity")
	}
	c.do("PING")
}

func TestClientUnblockValkey(t *testing.T) {
	p, nodes := compatibilityProxy(t, func(c *proxy.Config) {
		c.ClientExtensionsEnabled, c.ClientUnblockEnabled, c.BlockingCommandsEnabled = true, true, true
		c.RESP3Enabled = true
	})
	c, x := dialCompatibility(t, p), dialCompatibility(t, p)
	key := "{blocked}list"
	node := nodes[int(proxy.Hash([]byte(key))%models.MaxSlotNum)%2]
	blocked := func() bool { return strings.Contains(fmt.Sprint(node.do("INFO", "clients")), "blocked_clients:1\r\n") }
	id := string(c.do("CLIENT", "ID").Value)
	count := func(n string, extra ...string) {
		t.Helper()
		if v := x.do(append([]string{"CLIENT", "UNBLOCK", id}, extra...)...); !v.IsInt() || string(v.Value) != n {
			t.Fatal(v)
		}
	}
	count("0")
	c.do("SELECT", "1")
	c.send("BLPOP", key, "0")
	waitMigrationCheck(t, blocked)
	x.send("CLIENT", "UNBLOCK", id, "unknown")
	if !x.recv().IsError() || !blocked() {
		t.Fatal("bad reason changed waiter")
	}
	count("1")
	if v := c.recv(); !v.IsArray() || v.Array != nil {
		t.Fatal(v)
	}
	c.do("SET", "db-one", "kept")
	c.do3("HELLO", "3")
	c.send("XREAD", "BLOCK", "0", "STREAMS", "{blocked}stream", "$")
	waitMigrationCheck(t, blocked)
	count("1", "ERROR")
	if v := c.recv3(); !v.IsError() || !strings.HasPrefix(string(v.Value), "UNBLOCKED") {
		t.Fatal(v)
	}
	if v := c.do3("GET", "db-one"); string(v.Value) != "kept" {
		t.Fatal(v)
	}
	count("0", "TIMEOUT")
	if v := x.do("CLIENT", "UNBLOCK", "-1"); string(v.Value) != "0" {
		t.Fatal(v)
	}
	// 后端仍按调用者的实际 ACL 拒绝控制请求，原等待未被释放。
	node.do("ACL", "SETUSER", "default", "-client|unblock")
	c.send("BLPOP", key, "0")
	waitMigrationCheck(t, blocked)
	x.send("CLIENT", "UNBLOCK", id)
	if v := x.recv(); !v.IsError() || !strings.HasPrefix(string(v.Value), "NOPERM") || !blocked() {
		t.Fatal(v)
	}
	node.do("ACL", "SETUSER", "default", "+client|unblock")
	count("1", "timeout")
	if v := c.recv3(); v.Type != redis.TypeNull {
		t.Fatal(v)
	}
	c.do3("PING")
}
