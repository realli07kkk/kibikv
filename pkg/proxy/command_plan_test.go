package proxy

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
)

func TestCommandPlanBorrowedKeys(t *testing.T) {
	for _, tt := range []struct {
		args []string
		want []string
	}{
		{[]string{"ZINTERSTORE", "{x}dest", "2", "{x}a", "{x}b", "WEIGHTS", "1", "2"}, []string{"{x}a", "{x}b", "{x}dest"}},
		{[]string{"MSETNX", "{x}1", "ignore", "{x}2", "ignore"}, []string{"{x}1", "{x}2"}},
		{[]string{"XREAD", "COUNT", "2", "STREAMS", "{x}1", "{x}2", "0", "0"}, []string{"{x}1", "{x}2"}},
		{[]string{"EXEC", "IFEQ", "{x}c", "omit", "NX", "{x}d"}, []string{"{x}c", "{x}d"}},
		{[]string{"XGROUP", "CREATE", "{x}s", "group", "$"}, []string{"{x}s"}},
	} {
		t.Run(tt.args[0], func(t *testing.T) {
			r := newRequest()
			defer releaseRequest(r)
			if r.alloc.plan != nil {
				t.Fatal("stale borrowed frame")
			}
			r.Multi, r.OpStr = redisMultiBulk(tt.args...), tt.args[0]
			policy := r.keysForPolicy()
			plan := r.alloc.plan
			k, e := transactionKeys(newProxyConfig(), r)
			if plan == nil || plan != r.alloc.plan || e != nil || k.n != len(tt.want) || policy.n != k.n {
				t.Fatal(k.n, e)
			}
			for i, w := range tt.want {
				if string(policy.at(i)) != w || string(k.at(i)) != w {
					t.Fatalf("index %d policy=%q tx=%q", i, policy.at(i), k.at(i))
				}
			}
		})
	}
	// 解码错误也只解析一次，后续不能从无效语法中臆测一个键。
	r := newRequest()
	defer releaseRequest(r)
	r.Multi, r.OpStr = redisMultiBulk("ZINTER", "10000000", "k"), "ZINTER"
	if r.keysForPolicy().n != 0 || r.commandPlan().err == nil {
		t.Fatal("malformed count")
	}
	_, e := transactionKeys(newProxyConfig(), r)
	if e != r.commandPlan().err {
		t.Fatal("reparsed invalid command")
	}
}

func TestCommandPlanSingleKeyFastPath(t *testing.T) {
	r := newRequest()
	defer releaseRequest(r)
	r.Multi, r.OpStr = redisMultiBulk("GET", "a"), "GET"
	if n := testing.AllocsPerRun(500, func() {
		if k := r.keysForPolicy(); k.n != 1 || !bytes.Equal(k.at(0), []byte("a")) {
			t.Fatal(k)
		}
	}); n != 0 || r.alloc.plan != nil {
		t.Fatal(n)
	}
	r.Multi, r.RawKey, r.rawRequest = nil, []byte("raw"), true
	if k := r.keysForPolicy(); r.alloc.plan != nil || !bytes.Equal(k.at(0), r.RawKey) {
		t.Fatal("raw key was retained")
	}
	r.OpStr = "ECHO"
	if r.keysForPolicy().n != 0 {
		t.Fatal("ECHO 参数被当成键")
	}
	for _, name := range []string{"MODULE.TEST", "UNREGISTERED"} {
		if _, _, ok := lookupRawOpInfo([]byte(name)); ok {
			t.Fatal("扩展进入内置原始帧路径", name)
		}
		r.OpStr, r.rawRequest, r.Multi = name, false, redisMultiBulk(name, "secret")
		if r.keysForPolicy().n != 0 {
			t.Fatal("未知参数被当成键")
		}
	}
}

func TestExtensionModeValidation(t *testing.T) {
	cfg := newProxyConfig()
	for _, names := range [][]string{{"SET"}, {"config"}, {"module.test", "MODULE.TEST"}, {"A|B"}, {""}, {"\x00"}, {"bad name"}, {strings.Repeat("a", MaxOpStrLen+1)}} {
		cfg.ProxySingleKeyExtensions = names
		if cfg.Validate() == nil {
			t.Fatal("accepted", names)
		}
	}
	cfg.ProxySingleKeyExtensions = []string{"mod.one"}
	cfg.ProxyUnknownCommands = "typo"
	if cfg.Validate() == nil {
		t.Fatal("unknown command mode")
	}
	cfg.ProxyUnknownCommands = "reject"
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	d := NewRouter(cfg)
	defer d.Close()
	r := &Request{OpStr: "MOD.ONE", Multi: redisMultiBulk("mod.one", "key", "value"), OpFlag: FlagMayWrite}
	if e := d.checkExtension(r); e != nil {
		t.Fatal(e)
	}
	if k := r.keysForPolicy(); k.n != 1 || string(k.at(0)) != "key" {
		t.Fatal(k)
	}
	if !(&commandRule{names: map[string]bool{"@UNKNOWN": true}}).selected(r) || !d.catalog().visible("mod.one") || d.catalog().visible("mod.other") {
		t.Fatal("extension policy mismatch")
	}
	if _, e := transactionKeys(cfg, r); e == nil {
		t.Fatal("extension bypassed transaction validation")
	}
	if CommandRouting("mod.one") != "unknown" {
		t.Fatal("extension changed global routing table")
	}
}

func TestExtensionModeLegacyAndReactor(t *testing.T) {
	for _, reactor := range []bool{false, true} {
		for _, mode := range []string{"legacy", "reject"} {
			t.Run(fmt.Sprintf("reactor=%t/%s", reactor, mode), func(t *testing.T) {
				backend := redistest.NewServer(t, func(args []string) *redistest.Resp { return redistest.OK() })
				cfg := func(c *Config) {
					c.ProxyRawPassthrough = true
					c.ProxyUnknownCommands = mode
					c.ProxySingleKeyExtensions = []string{"mod.one"}
				}
				var roundTrip func([]byte) []byte
				if reactor {
					d := newReactorTestRouter(t, backend.Addr(), cfg)
					_, addr := startReactorEngine(t, d, reactorOptions{})
					roundTrip = dialReactorTest(t, addr).roundTrip
				} else {
					d := newTestRouterWith(t, backend.Addr(), cfg)
					roundTrip = newWireSession(t, d, nil).roundTrip
				}
				if got := string(roundTrip(rawRespCommand("mod.one", "k", "v"))); got != "+OK\r\n" {
					t.Fatal(got)
				}
				if got := roundTrip(rawRespCommand("MOD.ONE")); !bytes.HasPrefix(got, []byte("-ERR")) {
					t.Fatal(string(got))
				}
				for _, op := range []string{"MOD.TWO", "UNKNOWN"} {
					got := string(roundTrip(rawRespCommand(op, "k", "v")))
					if mode == "legacy" && (got != "+OK\r\n" || backend.CountCommand(op) != 1) ||
						mode == "reject" && (!strings.HasPrefix(got, "-ERR") || backend.CountCommand(op) != 0) {
						t.Fatal(op, got)
					}
				}
			})
		}
	}
}
func TestRawOpsMatchCommandTable(t *testing.T) {
	for name, info := range opTable {
		_, excluded := rawExcludedOps[name]
		eligible := !excluded && !isStreamCommand(name) && !info.Flag.IsNotAllowed()
		for _, wire := range []string{name, strings.ToLower(name)} {
			op, flag, ok := lookupRawOpInfo([]byte(wire))
			if ok != eligible || ok && (op != name || flag != info.Flag) {
				t.Fatalf("op=%s raw=%t %q flag=%v want=%t %v", wire, ok, op, flag, eligible, info)
			}
		}
	}
	for name := range rawOps {
		if _, ok := opTable[name]; !ok {
			t.Fatal(name)
		}
	}
}
