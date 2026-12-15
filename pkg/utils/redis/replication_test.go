package redis

import (
	"strings"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
)

func TestSetMasterRejectsUnconfirmedTransaction(t *testing.T) {
	for _, tc := range []struct {
		name string
		fail string
		resp *redistest.Resp
	}{
		{"multi-error", "MULTI", redistest.Error("ERR disabled")},
		{"multi-unconfirmed", "MULTI", redistest.String("QUEUED")},
		{"queue-error", "SLAVEOF", redistest.Error("ERR denied")},
		{"queue-unconfirmed", "SLAVEOF", redistest.OK()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newRedisClientTestServer(t, func(args []string) *redistest.Resp {
				switch strings.ToUpper(args[0]) {
				case tc.fail:
					return tc.resp
				case "MULTI":
					return redistest.OK()
				case "EXEC":
					return redistest.Array()
				default:
					return redistest.String("QUEUED")
				}
			})
			c, err := NewClientNoAuth(s.Addr(), time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			if err := c.SetMaster("NO:ONE"); err == nil {
				t.Error("未确认事务状态就报告升主成功")
			}
			cmds := redisUserCommands(s.Commands())
			if len(cmds) == 0 || cmds[0][0] != "MULTI" || tc.fail == "MULTI" && len(cmds) != 1 ||
				redisCommandExists(cmds, []string{"EXEC"}) {
				t.Errorf("未确认事务就发送了变更或执行指令 %v", cmds)
			}
			if c.isRecyclable() || c.conn != nil {
				t.Error("事务状态不明时仍保留连接")
			}
		})
	}
}

func TestSetMasterRequiresCompleteExec(t *testing.T) {
	ok, killed := redistest.OK(), redistest.Int("0")
	for _, tc := range []struct {
		name string
		exec *redistest.Resp
	}{
		{"null", redistest.Array()},
		{"empty", redistest.Array([]*redistest.Resp{}...)},
		{"short", redistest.Array(ok, ok, ok, ok)},
		{"extra", redistest.Array(ok, ok, ok, ok, killed, ok)},
		{"unexpected-status", redistest.Array(ok, ok, redistest.String("QUEUED"), ok, killed)},
		{"failed-rewrite", redistest.Array(ok, ok, ok, redistest.Error("ERR cannot rewrite"), killed)},
		{"unknown-error", redistest.Array(redistest.Error("ERR unknown failure"), ok, ok, ok, killed)},
		{"negative-kill", redistest.Array(ok, ok, ok, ok, redistest.Int("-1"))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newRedisClientTestServer(t, func(args []string) *redistest.Resp {
				switch strings.ToUpper(args[0]) {
				case "MULTI":
					return redistest.OK()
				case "EXEC":
					return tc.exec
				default:
					return redistest.String("QUEUED")
				}
			})
			c, err := NewClientNoAuth(s.Addr(), time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			if err := c.SetMaster("127.0.0.1:6380"); err == nil || c.isRecyclable() {
				t.Fatalf("接受了异常回执或连接仍可复用 err=%v", err)
			}
		})
	}
}

func TestSetMasterRequiresValidUpstreamAndIdleConnection(t *testing.T) {
	s := newRedisClientTestServer(t, func([]string) *redistest.Resp { return redistest.OK() })
	c, err := NewClientNoAuth(s.Addr(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for _, host := range []string{":6379", "a:0", "a:65536", "a:ONE"} {
		if err := c.SetMaster(host); err == nil || !c.isRecyclable() {
			t.Fatalf("无效上游 %q 改变了连接状态 err=%v", host, err)
		}
	}
	if err := c.Send("PING"); err != nil {
		t.Fatal(err)
	}
	if err := c.SetMaster("NO:ONE"); err == nil {
		t.Fatal("带未发送请求的连接进入了复制事务")
	}
	if r, err := c.Receive(); err != nil || r != "PONG" || !c.isRecyclable() {
		t.Fatalf("干扰了原有管线 reply=%v err=%v", r, err)
	}
	if cmds := redisUserCommands(s.Commands()); len(cmds) != 0 {
		t.Fatalf("前置检查未通过却发送了复制变更 %v", cmds)
	}
}

func TestClosedClientRejectsFurtherCommands(t *testing.T) {
	s := newRedisClientTestServer(t, func([]string) *redistest.Resp { return redistest.OK() })
	c, err := NewClientNoAuth(s.Addr(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Send("GET", "key"); err != nil {
		t.Fatal(err)
	}
	c.Close()
	if c.pipe != nil || c.Select(0) == nil || c.Flush() == nil || c.Send("PING") == nil {
		t.Fatal("关闭后仍保留管线或接受命令")
	}
	if _, err := c.Receive(); err == nil {
		t.Fatal("关闭后仍接收管线回复")
	}
	if _, err := c.Do("PING"); err == nil {
		t.Fatal("关闭后仍可执行命令")
	}
}
