package proxy

import (
	"bytes"
	"strconv"
	"testing"

	"github.com/realli07kkk/kibikv/pkg/models"
)

func TestAggregateGroupRequestCount(t *testing.T) {
	w := newAggWorld(t, true, 2)
	keys := aggKeys(2, 50)
	put, get := []string{"MSET"}, []string{"MGET"}
	want := []byte("*100\r\n")
	for i := range 100 {
		k := keys[i%2][i/2]
		v := strconv.Itoa(i)
		put, get = append(put, k, v), append(get, k)
		want = append(want, "$"+strconv.Itoa(len(v))+"\r\n"+v+"\r\n"...)
	}
	defer disableSubRequestStats()
	for _, tc := range []struct {
		args []string
		want string
	}{
		{put, "+OK\r\n"},
		{get, string(want)},
		{append([]string{"EXISTS"}, get[1:]...), ":100\r\n"},
		{append([]string{"DEL"}, get[1:]...), ":100\r\n"},
	} {
		enableSubRequestStats()
		if got := w.command(tc.args...); !bytes.Equal(got, []byte(tc.want)) {
			t.Fatalf("%s 回复 %q，预期 %q", tc.args[0], got, tc.want)
		}
		n := subRequestsMade()
		t.Logf("aggregate cmd=%s keys=100 subrequests=%d", tc.args[0], n)
		t.Run("candidateCost", func(t *testing.T) {
			if n != 2 {
				t.Errorf("%s 只应为两个实际目标创建子请求，实际 %d", tc.args[0], n)
			}
		})
	}
}

func TestPrimaryPlanReuseAndFences(t *testing.T) {
	d := newAggRouter(t, newProxyConfig(), []string{"127.0.0.1:1", "127.0.0.1:2"})
	first, e := d.planPrimaries()
	if e != nil || len(first.nodes) != 2 {
		t.Fatal(e)
	}
	if p, e := d.planPrimaries(); e != nil || p != first {
		t.Error("同版本应复用主库视图")
	}
	d.mu.Lock()
	_, e = d.planPrimaries()
	d.mu.Unlock()
	if e == nil {
		t.Fatal("拓扑写锁内不得使用旧视图")
	}
	if err := d.FillSlots([]*models.Slot{
		{Id: 0, BackendAddr: "127.0.0.1:2"},
		{Id: 1, ForwardMethod: -1},
	}); err == nil {
		t.Fatal("非法分发方法")
	}
	next, e := d.planPrimaries()
	if e != nil || next == first || next.version == first.version ||
		next.owner[0] != next.owner[1] || first.owner[0] == first.owner[1] {
		t.Fatal("部分生效的下发须发布新视图并保留在途旧视图")
	}
	if err := d.FillSlot(&models.Slot{Id: 0, Locked: true}); err != nil {
		t.Fatal(err)
	}
	if _, e := d.planPrimaries(); e == nil {
		t.Fatal("锁定 slot 后沿用了旧主库")
	}
}

func TestSparseCacheMissOrder(t *testing.T) {
	keys := aggKeys(2, 3)
	hot, cold, other := keys[0][0], keys[0][1], keys[1][1]
	for _, aggregate := range []bool{false, true} {
		t.Run(strconv.FormatBool(aggregate), func(t *testing.T) {
			cfg := newProxyConfig()
			cfg.ProxyMultiKeyAggregate = aggregate
			cfg.HotKeyCacheEnabled = true
			cfg.HotKeyCacheKeys = []string{hot, cold}
			d := newAggRouter(t, cfg, []string{newKVBackend().serve(t).Addr(), newKVBackend().serve(t).Addr()})
			w := &aggWorld{t: t, router: d, session: newWireSession(t, d, nil)}
			if got := w.command("MSET", hot, "h", cold, "c", other, "o"); string(got) != "+OK\r\n" {
				t.Fatal(string(got))
			}
			if got := w.command("GET", hot); string(got) != "$1\r\nh\r\n" {
				t.Fatal(string(got))
			}
			if got := w.command("MGET", other, other, other, other); string(got) != "*4\r\n$1\r\no\r\n$1\r\no\r\n$1\r\no\r\n$1\r\no\r\n" {
				t.Fatalf("无缓存键的请求错位 %q", got)
			}
			if got := w.command("MGET", other, other, hot, other); string(got) != "*4\r\n$1\r\no\r\n$1\r\no\r\n$1\r\nh\r\n$1\r\no\r\n" {
				t.Fatalf("首个缓存键前的未命中被遗漏 %q", got)
			}
			defer disableSubRequestStats()
			for _, wantCount := range []int64{2, 1} {
				enableSubRequestStats()
				got := w.command("MGET", hot, hot, other, hot, cold, hot)
				if string(got) != "*6\r\n$1\r\nh\r\n$1\r\nh\r\n$1\r\no\r\n$1\r\nh\r\n$1\r\nc\r\n$1\r\nh\r\n" || subRequestsMade() != wantCount {
					t.Fatalf("稀疏未命中 %q，子请求 %d，预期 %d", got, subRequestsMade(), wantCount)
				}
			}
		})
	}
}

func TestStaticCacheUnrelatedRead(t *testing.T) {
	for _, engine := range []string{EngineLegacy, EngineReactor} {
		t.Run(engine, func(t *testing.T) {
			be := newKVBackend().serve(t)
			c := newProxyConfig()
			c.ProxyEngine, c.ProxyRawPassthrough = engine, true
			c.HotKeyCacheEnabled, c.HotKeyCacheKeys = true, []string{"hot:{shared}"}
			d := newAggRouter(t, c, []string{be.Addr()})
			var call func([]byte) []byte
			if engine == EngineLegacy {
				call = newWireSession(t, d, nil).roundTrip
			} else {
				_, addr := startReactorEngine(t, d, reactorOptions{})
				call = dialReactorTest(t, addr).roundTrip
			}
			enableRawPassthroughStats()
			defer disableRawPassthroughStats()
			for _, tc := range []struct {
				command, key, value, want string
				raw                       bool
			}{
				{"SET", "hot:{shared}", "a", "+OK\r\n", false},
				{"SET", "cold:{shared}", "b", "+OK\r\n", false},
				{"GET", "hot:{shared}", "", "$1\r\na\r\n", false},
				{"GET", "cold:{shared}", "", "$1\r\nb\r\n", true},
				{"GET", "hot:{shared}", "", "$1\r\na\r\n", false},
				{"SET", "hot:{shared}", "c", "+OK\r\n", false},
				{"GET", "hot:{shared}", "", "$1\r\nc\r\n", false},
			} {
				args := []string{tc.command, tc.key}
				if tc.value != "" {
					args = append(args, tc.value)
				}
				before := rawPassthroughDecisions()
				got := call(rawRespCommand(args...))
				if string(got) != tc.want || (rawPassthroughDecisions() > before) != tc.raw {
					t.Errorf("%v 得到 %q，直通 %v", args, got, rawPassthroughDecisions() > before)
				}
			}
			if n := be.CountCommand("GET"); n != 3 {
				t.Fatal("命中或失效有误", n)
			}
		})
	}
}
