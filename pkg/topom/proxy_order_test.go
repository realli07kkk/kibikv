package topom

import (
	"fmt"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy"
)

// 在同一次 TCP 写入中混合读、改、读。逐条核对回复，再直连主库确认最终状态。
func TestParallelPrimaryPipelineValkey(t *testing.T) {
	for _, parallel := range []int{1, 2, 4} {
		t.Run(fmt.Sprintf("parallel=%d", parallel), func(t *testing.T) {
			p, nodes := compatibilityProxy(t, func(c *proxy.Config) { c.BackendPrimaryParallel = parallel; c.RESP3Enabled = true })
			c := dialCompatibility(t, p)
			const key = "k"
			primary := nodes[proxy.Hash([]byte(key))%2]
			const wire = "*3\r\n$3\r\nSET\r\n$1\r\nk\r\n$1\r\n0\r\n" +
				"*2\r\n$4\r\nINCR\r\n$1\r\nk\r\n" +
				"*2\r\n$3\r\nGET\r\n$1\r\nk\r\n" +
				"*3\r\n$3\r\nSET\r\n$1\r\nk\r\n$1\r\n2\r\n"
			for _, protocol := range []string{"2", "3"} {
				if protocol == "3" {
					c.do3("HELLO", "3")
				}
				for range 32 {
					c.SetWriteDeadline(time.Now().Add(3 * time.Second))
					if n, e := c.Write([]byte(wire)); e != nil || n != len(wire) {
						t.Fatalf("写入 %d %v", n, e)
					}
					for i, want := range []string{"OK", "1", "1", "OK"} {
						if r := c.recv(); r.IsError() || string(r.Value) != want {
							t.Fatalf("RESP%s 第 %d 个回复是 %q，预期 %q", protocol, i, r.Value, want)
						}
					}
					if value := primary.get(key); value != "2" {
						t.Fatalf("主库最终值为 %q", value)
					}
				}
			}
		})
	}
}

// 直接投递 Sentinel 已选定的主库，模拟 Dashboard 尚未观察到通知的窗口。
// 两个独立 Valkey 实例用不同标记标识读请求的实际去向。
func TestResyncAfterMasterSwitchValkey(t *testing.T) {
	tm := openRouteTestTopom(t)
	bin := migrationServerBinary(t)
	a := startMigrationRedis(t, bin, "--codis-enabled", "yes")
	b := startMigrationRedis(t, bin, "--codis-enabled", "yes")
	a.do("SET", "k", "A")
	b.do("SET", "k", "B")
	contextCreateGroup(t, tm, statsTestGroup(1, a.addr, b.addr))
	reviewSlots(t, tm)
	cfg := proxy.NewDefaultConfig()
	cfg.AdminAddr, cfg.ProxyAddr = "127.0.0.1:0", "127.0.0.1:0"
	cfg.ProxyHeapPlaceholder, cfg.ProxyMaxOffheapBytes = 0, 0
	p, e := proxy.New(cfg)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { p.Close() })
	if e := tm.CreateProxy(p.Model().AdminAddr); e != nil {
		t.Fatal(e)
	}
	c := dialCompatibility(t, p)
	get := func(label, expected string) {
		t.Helper()
		got := string(c.do("GET", "k").Value)
		slot := p.Slots()[proxy.Hash([]byte("k"))%1024]
		t.Logf("%s GET=%s epoch=%d seq=%d switched=%v", label, got, slot.DispatchEpoch, slot.DispatchSeq, p.HasSwitched())
		if got != expected {
			t.Errorf("want %s got %s", expected, got)
		}
	}
	get("initial", "A")
	if e := p.SwitchMasters(map[int]string{1: b.addr}); e != nil {
		t.Fatal(e)
	}
	get("proxy sees B", "B")
	if e := tm.ResyncGroup(1); e != nil {
		t.Fatal(e)
	}
	get("resync before dashboard sees B", "B")
	if !p.HasSwitched() {
		t.Fatal("过早解除保护")
	}
	if e := tm.SwitchMasters(map[int]string{1: b.addr}); e != nil {
		t.Fatal(e)
	}
	get("dashboard sees B", "B")
	if e := tm.ResyncGroup(1); e != nil {
		t.Fatal(e)
	}
	get("resync after dashboard sees B", "B")
	if p.HasSwitched() {
		t.Fatal("未确认最新主库")
	}
}

// 验证与选举无关的重复主库通知。每个场景建立新会话，避免继承写入状态。
func TestStableGroupKeepsSessionValkey(t *testing.T) {
	p, nodes := compatibilityProxy(t, func(c *proxy.Config) { c.WaitEnabled = true; c.TransactionsEnabled = true })
	for _, kind := range []string{"control", "same-primary", "other-group"} {
		t.Run(kind, func(t *testing.T) {
			const key = "k"
			idx := int(proxy.Hash([]byte(key)) % 2)
			w, x := dialCompatibility(t, p), dialCompatibility(t, p)
			w.do("SET", key, "v")
			x.do("MULTI")
			if v := x.do("SET", key, "v2"); string(v.Value) != "QUEUED" {
				t.Fatal("missing QUEUED")
			}
			switch kind {
			case "same-primary":
				if err := p.SwitchMasters(map[int]string{idx + 1: nodes[idx].addr}); err != nil {
					t.Fatal(err)
				}
			case "other-group":
				// 改另一个组的单 slot 锁定位，保持 key 所属的整个组不变。
				sid := 1 - idx
				slot := p.Slots()[sid]
				slot.Locked = true
				if err := p.FillSlot(slot); err != nil {
					t.Fatal(err)
				}
			}
			w.send("WAIT", "0", "100")
			ack := w.recv()
			x.send("EXEC")
			tx := x.recv()
			t.Logf("WAIT=%q EXEC=%q EXEC array length=%d", ack.Value, tx.Value, len(tx.Array))
			if ack.IsError() || tx.IsError() || len(tx.Array) != 1 || tx.Array[0].IsError() {
				t.Error("unchanged group lost write or transaction state")
			}
		})
	}
}
