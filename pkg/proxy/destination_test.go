package proxy

import (
	"github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
	"testing"
)

func TestDestinationPolicies(t *testing.T) {
	for _, tc := range []struct{ args, keys []string }{
		{[]string{"GEORADIUSBYMEMBER", "{t}geo", "STORE", "1", "km", "STOREDIST", "{t}out"}, []string{"{t}geo", "{t}out"}},
		{[]string{"SORT", "{t}k", "GET", "STORE", "BY", "nosort", "STORE", "{t}out"}, []string{"{t}k", "{t}out"}},
		{[]string{"SLOTSRESTORE", "{t}a", "0", "value", "{t}b", "1", "value2"}, []string{"{t}a", "{t}b"}},
		{[]string{"PFDEBUG", "ENCODING", "key"}, []string{"key"}},
		{[]string{"MSETEX", "2", "{t}x", "value", "{t}y", "value", "XX", "PX", "30"}, []string{"{t}x", "{t}y"}},
		{[]string{"SORT_RO", "k", "GET", "#"}, []string{"k"}},
		{[]string{"LOLWUT", "VERSION", "5"}, nil},
	} {
		op := tc.args[0]
		r := &Request{Multi: queryArgs(tc.args...), OpStr: op}
		k := r.keysForPolicy()
		if k.n != len(tc.keys) {
			t.Errorf("%v 识别到 %d 个键", tc.args, k.n)
			continue
		}
		for i, v := range tc.keys {
			if string(k.at(i)) != v {
				t.Errorf("%s 第 %d 个键不符", op, i)
			}
		}
		if _, ok := rawExcludedOps[op]; !ok {
			t.Errorf("%s 原始帧未校验", op)
		}
		if _, ok := reactorSlowOps[op]; !ok {
			t.Errorf("%s Reactor 未校验", op)
		}
	}
}

func TestDestinationControl(t *testing.T) {
	p, err := compileCommandPolicy([]byte(`[
      {"id":"who","mode":"enforce","action":"deny","commands":["ACL|WHOAMI"]},
      {"id":"locked","mode":"enforce","action":"deny","commands":["SORT","MSETEX","SLOTSRESTORE","GEORADIUS"],"match":{"key":"{team}locked"}}]`))
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"ACL", "WHOAMI"}, {"SORT", "{team}src", "STORE", "{team}locked"}, {"MSETEX", "2", "{team}src", "v", "{team}locked", "v"}, {"SLOTSRESTORE", "{team}src", "0", "a", "{team}locked", "0", "b"}, {"GEORADIUS", "{team}src", "0", "0", "1", "km", "STORE", "{team}locked"}} {
		r := &Request{Multi: redisMultiBulk(args...)}
		r.OpStr, r.OpFlag, err = getOpInfo(r.Multi)
		if err != nil {
			t.Fatal(err)
		}
		if p.allow(&requestFacts{r: r}, 0) {
			t.Errorf("未拦截 %v", args)
		}
	}
}

func TestDestinationRawReactor(t *testing.T) {
	srv := redistest.NewServer(t, nil)
	d := newReactorTestRouter(t, srv.Addr(), func(c *Config) { c.ProxyRawPassthrough = true; c.SameTagWritesEnabled = true })
	_, addr := startReactorEngine(t, d, reactorOptions{})
	client := dialReactorTest(t, addr)
	for _, cmd := range [][]string{
		{"SORT", "{demo}a", "STORE", "{a}b"},
		{"GEORADIUSBYMEMBER", "{demo}a", "STORE", "1", "km", "STOREDIST", "{a}b"},
		{"SLOTSRESTORE", "{demo}a", "0", "dump", "{a}b", "0", "dump"},
		{"MSETEX", "2", "{demo}a", "v", "{a}b", "w"},
	} {
		client.send(cmd...)
		streamRespErrorContains(t, client.reply(), "CROSSSLOT")
	}
	if len(srv.Commands()) != 0 {
		t.Fatal(srv.Commands())
	}
}

func TestUnsafeDestinationRejected(t *testing.T) {
	srv := redistest.NewServer(t, nil)
	d := newTestRouterWith(t, srv.Addr(), func(c *Config) { c.SameTagWritesEnabled = true })
	s := &Session{config: d.config}
	for _, a := range [][]string{
		{"SORT", "{x}k", "STORE", "{y}out"}, {"SORT", "{x}k", "BY", "*{x}"}, {"SORT_RO", "{x}k", "GET", "{y}:*"},
		{"SORT", "{x}k", "BY", "{x*}w"}, {"SORT", "{x}k", "STORE\x00", "{y}out"}, {"SORT_RO", "k", "STORE", "k"},
		{"SORT", "k", "LIMIT", "1"}, {"SORT", "k", "STORE", "k", "STORE", "k"},
		{"GEORADIUS", "k", "0", "0", "2", "km", "STORE", "k", "STOREDIST", "k"},
		{"GEORADIUSBYMEMBER", "k", "p", "2", "km", "STORE\x00", "dest"},
		{"SLOTSRESTORE", "{demo}a", "0", "val", "{a}two", "0", "v"}, {"SLOTSRESTORE", "k", "0", "v", "missing"},
		{"MSETEX", "1"}, {"MSETEX", "0", "k", "v"}, {"MSETEX", "2", "k", "v", "other", "v"},
		{"MSETEX", "18446744073709551615", "k", "v"}, {"PFDEBUG", "SIMD", "ON"},
	} {
		if got := streamCall(t, s, d, a...); !got.IsError() {
			t.Errorf("未拦截 %q", a)
		}
	}
	if len(srv.Commands()) != 0 {
		t.Errorf("未拦截 %q", srv.Commands())
	}
}
