package topom

import (
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/utils/timesize"
)

func enableWait(c *proxy.Config) {
	c.WaitEnabled, c.WaitAOFEnabled = true, true
	c.ClientExtensionsEnabled, c.ClientUnblockEnabled, c.SessionResetEnabled = true, true, true
	c.BlockingCommandsEnabled, c.TransactionsEnabled, c.RESP3Enabled = true, true, true
	c.ProxyMultiKeyAggregate = true
}

func TestWriteBarriersValkey(t *testing.T) {
	p, nodes := compatibilityProxy(t, enableWait)
	a, b := compatibilityKeys(t)
	for _, node := range nodes {
		node.do("CONFIG", "SET", "appendfsync", "always", "appendonly", "yes")
		waitMigrationCheck(t, func() bool {
			v, e := node.c.Info()
			return e == nil && v["aof_enabled"] == "1" && v["aof_rewrite_in_progress"] == "0"
		})
	}
	host, port, _ := net.SplitHostPort(nodes[0].addr)
	replica := startMigrationRedis(t, migrationServerBinary(t), "--codis-enabled", "yes", "--replicaof", host, port, "--appendonly", "yes", "--appendfsync", "always")
	waitMigrationCheck(t, func() bool {
		v, e := replica.c.Info()
		return e == nil && v["master_link_status"] == "up" && v["aof_rewrite_in_progress"] == "0"
	})
	c, x := dialCompatibility(t, p), dialCompatibility(t, p)
	reject := func(c *compatibilityClient, prefix string, args ...string) {
		t.Helper()
		c.send(args...)
		if v := c.recv(); !v.IsError() || !strings.HasPrefix(string(v.Value), prefix) {
			t.Fatal(args, v)
		}
	}
	reject(c, "TRYAGAIN", "WAIT", "1", "1")
	reject(c, "ERR", "WAITAOF", "2", "1", "10")
	reject(c, "ERR", "WAIT", "0", "-1")
	// 从内核观察前后命令的 client ID，捕捉误用新连接而 offset=0 的假成功。
	lastID := func(cmd string) string {
		t.Helper()
		for _, line := range strings.Split(fmt.Sprint(nodes[0].do("CLIENT", "LIST")), "\n") {
			if strings.Contains(line, " cmd="+cmd+" ") {
				return strings.Fields(line)[0]
			}
		}
		t.Fatalf("no %s connection", cmd)
		return ""
	}
	c.do("SET", a, "first")
	writer := lastID("set")
	c.send("SET", a, "ack")
	c.send("WAIT", "1", "2500")
	c.send("GET", a)
	if v := c.recv(); string(v.Value) != "OK" {
		t.Fatal("set", v)
	}
	if v := c.recv(); string(v.Value) != "1" || replica.get(a) != "ack" {
		t.Fatal("wait", v)
	}
	if v := c.recv(); string(v.Value) != "ack" {
		t.Fatal("pipeline", v)
	}
	if lastID("wait") != writer {
		t.Fatal("wait used a fresh connection")
	}
	// 另一个会话不能继承同一共享池上已经完成的写进度。
	reject(x, "TRYAGAIN", "WAIT", "1", "10")
	if v := c.do("WAITAOF", "1", "1", "3000"); len(v.Array) != 2 || string(v.Array[0].Value) != "1" || string(v.Array[1].Value) != "1" {
		t.Fatal(v)
	}
	if lastID("waitaof") != writer {
		t.Fatal("waitaof used a fresh connection")
	}
	c.do("MSET", a, "v1", a+":2", "v2", b, "v3", b+":2", "v4")
	if v := c.do("WAIT", "1", "40"); string(v.Value) != "0" {
		t.Fatal("must be minimum", v)
	}
	if v := c.do("WAITAOF", "1", "1", "100"); len(v.Array) != 2 || string(v.Array[0].Value) != "1" || string(v.Array[1].Value) != "0" {
		t.Fatal("wa result", v)
	}
	if nodes[1].get(b+":2") != "v4" {
		t.Fatal("not written")
	}
	c.do("RESET")
	c.do("MULTI")
	c.do("SET", a, "transaction")
	c.do("EXEC")
	if v := c.do("WAIT", "1", "2500"); string(v.Value) != "1" || replica.get(a) != "transaction" {
		t.Fatal(v)
	}
	c.do("RPUSH", a+":queue", "m")
	c.do("BLPOP", a+":queue", "1")
	if v := c.do("WAIT", "1", "2500"); string(v.Value) != "1" || replica.do("LLEN", a+":queue") != int64(0) {
		t.Fatal(v)
	}
	c.do("SELECT", "1")
	reject(c, "TRYAGAIN", "WAIT", "0", "0")
	c.do3("HELLO", "3")
	c.do3("SET", a, "again")
	if v := c.do3("WAITAOF", "1", "0", "2000"); len(v.Array) != 2 || string(v.Array[0].Value) != "1" {
		t.Fatal(v)
	}
}

func TestWriteBarrierDisconnectAndUnblock(t *testing.T) {
	p, nodes := compatibilityProxy(t, enableWait)
	c, x := dialCompatibility(t, p), dialCompatibility(t, p)
	a, b := compatibilityKeys(t)
	id := string(c.do("CLIENT", "ID").Value)
	c.do("MSET", a, "1", b, "2")
	blocked := func() bool {
		for _, node := range nodes {
			if !strings.Contains(fmt.Sprint(node.do("INFO", "clients")), "blocked_clients:1\r\n") {
				return false
			}
		}
		return true
	}
	c.send("WAIT", "1", "0")
	waitMigrationCheck(t, blocked)
	if v := x.do("CLIENT", "UNBLOCK", id, "TIMEOUT"); string(v.Value) != "1" {
		t.Fatal(v)
	}
	if v := c.recv(); string(v.Value) != "0" {
		t.Fatal(v)
	}
	c.send("WAIT", "1", "0")
	waitMigrationCheck(t, blocked)
	sid := int(proxy.Hash([]byte(a)) % models.MaxSlotNum)
	if e := p.FillSlot(&models.Slot{Id: sid, BackendAddr: nodes[1].addr, BackendAddrGroupId: 2}); e != nil {
		t.Fatal(e)
	}
	if v := c.recv(); !v.IsError() {
		t.Fatal("ack after ownership changed", v)
	}
	c.send("WAIT", "0", "0")
	if v := c.recv(); !v.IsError() || !strings.HasPrefix(string(v.Value), "TRYAGAIN") {
		t.Fatal(v)
	}
	c.do("RESET")
	c.do("SET", a, "after")
	if v := c.do("WAIT", "0", "0"); string(v.Value) != "0" {
		t.Fatal(v)
	}
	c.send("WAITAOF", "1", "0", "1")
	if v := c.recv(); !v.IsError() || !strings.Contains(string(v.Value), "appendonly") {
		t.Fatal(v)
	}
}

func TestWriteBarrierExpiryAndQuota(t *testing.T) {
	p, _ := compatibilityProxy(t, func(cfg *proxy.Config) {
		enableWait(cfg)
		cfg.DedicatedMaxConnections = 1
		cfg.DedicatedIdleTimeout = timesize.Duration(time.Second)
	})
	c, x := dialCompatibility(t, p), dialCompatibility(t, p)
	a, _ := compatibilityKeys(t)
	c.do("SET", a, "x")
	x.send("SET", a, "other")
	if v := x.recv(); !v.IsError() || !strings.HasPrefix(string(v.Value), "BUSY") {
		t.Fatal(v)
	}
	waitMigrationCheck(t, func() bool {
		x.send("SET", a, "other")
		return string(x.recv().Value) == "OK"
	})
	c.send("WAIT", "0", "10")
	if v := c.recv(); !v.IsError() {
		t.Fatal("silently reconnected", v)
	}
}
