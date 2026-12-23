package proxy

import (
	"fmt"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
)

func TestWriteDependencies(t *testing.T) {
	for _, merge := range []bool{false, true} {
		t.Run(fmt.Sprintf("aggregate=%v", merge), func(t *testing.T) {
			srv := redistest.NewServer(t, func(a []string) *redis.Resp {
				if a[0] == "WAIT" {
					return intReply(1)
				}
				if a[0] == "WAITAOF" {
					return arrayReply(intReply(1), intReply(1))
				}
				return redistest.OK()
			})
			d := newTestRouterWith(t, srv.Addr(), func(c *Config) { c.WaitEnabled = true; c.WaitAOFEnabled = true; c.ProxyMultiKeyAggregate = merge })
			s := &Session{Id: 53, owner: d, config: d.config}
			call := func(args ...string) *redis.Resp { return streamCall(t, s, d, args...) }
			if v := call("MSET", "a", "1", "b", "2", "a", "3"); v.IsError() {
				t.Fatal(v)
			}
			l := s.writes.links[srv.Addr()]
			id := func(k string) int { return int(Hash([]byte(k)) % MaxSlotNum) }
			if !l.writes.contains(id("a")) || !l.writes.contains(id("b")) || l.writes.contains(id("other")) {
				t.Fatal("多键写的 slot 集合不正确")
			}
			lock := func(k string) {
				m := d.GetSlot(id(k))
				m.Locked = true
				mustNoError(t, d.FillSlot(m))
				m.Locked = false
				mustNoError(t, d.FillSlot(m))
			}
			lock("other")
			if v := call("WAIT", "1", "100"); string(v.Value) != "1" {
				t.Fatal(v)
			}
			if v := call("WAITAOF", "1", "1", "100"); len(v.Array) != 2 {
				t.Fatal(v)
			}
			if s.writes.links[srv.Addr()] != l {
				t.Fatal("错误地重建了写连接")
			}
			lock("b")
			streamRespErrorContains(t, call("WAIT", "1", "100"), "TRYAGAIN")
			streamRespErrorContains(t, call("WAITAOF", "1", "1", "100"), "TRYAGAIN")
			if metrics := d.failures.snapshot(); metrics.WaitLost != 2 || metrics.WaitReplyError != 0 {
				t.Fatal(metrics)
			}
			if srv.CountCommand("WAIT") != 1 || srv.CountCommand("WAITAOF") != 1 {
				t.Fatal("向已失效的连接发送了写确认")
			}
		})
	}
}

func TestWriteDependenciesInterruptInfiniteWait(t *testing.T) {
	gate := make(chan struct{})
	srv := redistest.NewServer(t, func(a []string) *redis.Resp {
		if a[0] == "WAIT" {
			<-gate
			return intReply(1)
		}
		return redistest.OK()
	})
	defer close(gate)
	d := newTestRouterWith(t, srv.Addr(), func(c *Config) { c.WaitEnabled = true; c.ProxyMultiKeyAggregate = true })
	s := &Session{Id: 77, owner: d, config: d.config}
	if v := streamCall(t, s, d, "MSET", "a", "x", "b", "y"); v.IsError() {
		t.Fatal(v)
	}
	wait := make(chan *redis.Resp, 1)
	go func() {
		r := &Request{Multi: queryArgs("WAIT", "1", "0"), OpStr: "WAIT"}
		wait <- s.waitForWrites(d, r)
	}()
	waitUntil(t, func() bool { return srv.CountCommand("WAIT") == 1 })
	m := d.GetSlot(int(Hash([]byte("b")) % MaxSlotNum))
	m.Locked = true
	done := make(chan error, 1)
	go func() { done <- d.FillSlot(m) }()
	select {
	case err := <-done:
		mustNoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("slot 锁被无限 WAIT 阻塞")
	}
	streamRespErrorContains(t, <-wait, "TRYAGAIN")
	if d.slots[m.Id].inflightTotal() != 0 {
		t.Fatal("未归还 slot 引用")
	}
}

func TestTransactionSlotABA(t *testing.T) {
	for _, wait := range []bool{true, false} {
		srv := redistest.NewServer(t, func(a []string) *redis.Resp {
			switch a[0] {
			case "SET":
				return redis.NewString([]byte("QUEUED"))
			case "EXEC":
				return arrayReply(RespOK)
			}
			return redistest.OK()
		})
		d := newTestRouterWith(t, srv.Addr(), func(c *Config) { c.TransactionsEnabled = true; c.WaitEnabled = wait })
		s := &Session{Id: 11, config: d.config, owner: d}
		call := func(args ...string) *redis.Resp { return streamCall(t, s, d, args...) }
		if v := call("MULTI"); v.IsError() {
			t.Fatal(v)
		}
		m := d.GetSlot(20)
		m.Locked = true
		mustNoError(t, d.FillSlot(m))
		if v := call("SET", "key", "value"); string(v.Value) != "QUEUED" {
			t.Fatal(v)
		}
		m = d.GetSlot(int(Hash([]byte("key")) % MaxSlotNum))
		m.Locked = true
		mustNoError(t, d.FillSlot(m))
		m.Locked = false
		mustNoError(t, d.FillSlot(m))
		streamRespErrorContains(t, call("EXEC"), "EXECABORT")
		if metrics := d.failures.snapshot(); metrics.ExecInvalidated != 1 || metrics.ExecUnknown != 0 || metrics.ExecPriorError != 0 {
			t.Fatal(metrics)
		}
		if srv.CountCommand("EXEC") != 0 {
			t.Fatal("事务跨越了 slot 代次")
		}
	}
}

func TestWaitFailureReasons(t *testing.T) {
	srv := redistest.NewServer(t, func(a []string) *redis.Resp {
		if a[0] == "WAIT" {
			return redis.NewErrorf("ERR wait rejected")
		}
		return redistest.OK()
	})
	d := newTestRouterWith(t, srv.Addr(), func(c *Config) { c.WaitEnabled = true })
	s := &Session{Id: 1, config: d.config, owner: d}
	call := func(a ...string) *redis.Resp { return streamCall(t, s, d, a...) }
	streamRespErrorContains(t, call("WAIT", "1", "1"), "no retained")
	if v := call("SET", "one", "1"); v.IsError() {
		t.Fatal(v)
	}
	streamRespErrorContains(t, call("WAIT", "1", "1"), "wait rejected")
	if got := d.failures.snapshot(); got.WaitNoWrites != 1 || got.WaitLost != 0 || got.WaitReplyError != 1 {
		t.Fatal(got)
	}
}
