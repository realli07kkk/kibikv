package proxy

import (
	"fmt"
	"testing"
)

// 与同后端配对中的无标签出入库使用相同的键和值。在两个可检查命令记录
// 的后端核对工作量，不计时，不改变默认的多键拆分语义。
func TestSharedShipmentWork(t *testing.T) {
	cfg := newProxyConfig()
	if cfg.ProxyMultiKeyAggregate {
		t.Fatal("需使用默认的逐键模式")
	}
	a, b := newKVBackend().serve(t), newKVBackend().serve(t)
	d := newAggRouter(t, cfg, []string{a.Addr(), b.Addr()})
	w := &aggWorld{t: t, router: d, session: newWireSession(t, d, nil)}
	put, get, del := []string{"MSET"}, []string{"MGET"}, []string{"DEL"}
	var perPeer [2]int
	want := []byte("*48\r\n")
	for i := 1; i <= 48; i++ {
		k, v := fmt.Sprintf("dispatch:item:%02d", i), fmt.Sprintf("sku-%02d", i)
		put, get, del = append(put, k, v), append(get, k), append(del, k)
		perPeer[aggSlot(k)%2]++
		want = fmt.Appendf(want, "$6\r\n%s\r\n", v)
	}
	if min(perPeer[0], perPeer[1]) == 0 {
		t.Fatal("必须跨两个主库")
	}
	defer disableSubRequestStats()
	for _, tc := range []struct {
		args []string
		want string
	}{{put, "+OK\r\n"}, {get, string(want)}, {del, ":48\r\n"}} {
		enableSubRequestStats()
		op := tc.args[0]
		if got := string(w.command(tc.args...)); got != tc.want {
			t.Fatalf("%s 回复有误 %q", op, got)
		}
		if a.CountCommand(op) != perPeer[0] || b.CountCommand(op) != perPeer[1] {
			t.Fatal("逐键命令数或选址错误", op)
		}
		n := subRequestsMade()
		t.Logf("shared_work cmd=%s keys=48 commands=%d subrequests=%d", op, a.CountCommand(op)+b.CountCommand(op), n)
		t.Run("candidateCost", func(t *testing.T) {
			if n != 2 {
				t.Errorf("%s 预期每个连接一个请求，实际 %d", op, n)
			}
		})
	}
}
