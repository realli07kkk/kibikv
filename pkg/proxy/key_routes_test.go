package proxy

import (
	"fmt"
	"strings"
	"testing"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
)

func TestKeynumUsesActualKey(t *testing.T) {
	good := redistest.NewServer(t, func([]string) *redistest.Resp { return redistest.Int("1") })
	decoy := redistest.NewServer(t, func([]string) *redistest.Resp { return redistest.Int("0") })
	cfg := newProxyConfig()
	cfg.BackendNumberDatabases = 1
	d := NewRouter(cfg)
	defer d.Close()
	fillStreamSlot(t, d, "{vip}:a", &models.Slot{BackendAddr: good.Addr()})
	fillStreamSlot(t, d, "2", &models.Slot{BackendAddr: decoy.Addr()})
	waitBackendConn(t, d, good.Addr(), false)
	waitBackendConn(t, d, decoy.Addr(), false)
	s := &Session{config: cfg}
	for _, name := range []string{"SINTERCARD", "ZINTER", "ZDIFF", "ZINTERCARD", "ZUNION", "LMPOP", "ZMPOP"} {
		args := []string{strings.ToLower(name), "2", "{vip}:a", "{vip}:b"}
		if name == "LMPOP" {
			args = append(args, "LEFT")
		}
		if name == "ZMPOP" {
			args = append(args, "MIN")
		}
		if name == "SINTERCARD" {
			args = append(args, "LIMIT", "5")
		}
		resp := streamCall(t, s, d, args...)
		if !resp.IsInt() || string(resp.Value) != "1" || good.CountCommand(name) != 1 || decoy.CountCommand(name) != 0 {
			t.Errorf("%s routed to key backend %d, count backend %d", name, good.CountCommand(name), decoy.CountCommand(name))
		}
	}
}

func TestCheckedKeysRejectBeforeDispatch(t *testing.T) {
	srv := redistest.NewServer(t, func([]string) *redistest.Resp { return redistest.OK() })
	cfg := newProxyConfig()
	cfg.BackendNumberDatabases = 1
	d := NewRouter(cfg)
	defer d.Close()
	a := "{vip}:a"
	// 找到同一个 slot 中的不同 tag，不能依赖哈希结果相等。
	var collision string
	for i := 0; i < 100000; i++ {
		candidate := fmt.Sprintf("{v%d}:b", i)
		if Hash([]byte(candidate))%MaxSlotNum == Hash([]byte(a))%MaxSlotNum {
			collision = candidate
			break
		}
	}
	if collision == "" {
		t.Fatal("missing collision")
	}
	for _, k := range []string{a, "2", "{other}:b", "vip", "2e3", "-1", "0", "bad", "99999999999999999999"} {
		fillStreamSlot(t, d, k, &models.Slot{BackendAddr: srv.Addr()})
	}
	waitBackendConn(t, d, srv.Addr(), false)
	s := &Session{config: cfg}
	for _, args := range [][]string{
		{"SINTERCARD", "2", a, collision}, {"sintercard", "2", a, "vip"}, {"zinter", "2", a, "{other}:b"},
		{"LMPOP", "2", a, collision, "LEFT"}, {"ZDIFFSTORE", a, "2", a, collision},
		{"ZUNIONSTORE", "{other}:b", "1", a}, {"ZRANGESTORE", a, collision, "0", "1"},
		{"LMOVE", a, "{other}:b", "LEFT", "RIGHT"}, {"EVAL_RO", "return 1", "2", a, collision},
	} {
		streamRespErrorContains(t, streamCall(t, s, d, args...), "CROSSSLOT")
	}
	for _, n := range []string{"0", "2", "-1", "2e3", "bad", "99999999999999999999"} {
		streamRespErrorContains(t, streamCall(t, s, d, "zinter", n, a), "ERR")
	}
	if len(srv.Commands()) != 0 {
		t.Fatalf("forwarded %v", srv.Commands())
	}
}

func TestKeyRoutesMigration(t *testing.T) {
	key := "{vip}:a"
	cmds := [][]string{
		{"SINTERCARD", "2", key, "{vip}:b"}, {"ZDIFFSTORE", "{vip}:out", "2", key, "{vip}:b"},
		{"OBJECT", "ENCODING", key}, {"MEMORY", "USAGE", key}, {"GETDEL", key}, {"GETEX", key, "PX", "1000"}, {"DELEX", key, "IFEQ", "v"},
		{"HSETEX", key, "EX", "10", "FIELDS", "1", "a", "b"}, {"HTTL", key, "FIELDS", "1", "a"},
		{"HGETEX", key, "PERSIST", "FIELDS", "1", "a"}, {"HGETDEL", key, "FIELDS", "1", "a"},
	}
	for _, tc := range valkeyCommandCases {
		cmds = append(cmds, append([]string{tc.name, key}, tc.args...))
	}
	for _, method := range []int{models.ForwardSync, models.ForwardSemiAsync} {
		t.Run(fmt.Sprint(method), func(t *testing.T) {
			src := redistest.NewServer(t, func(args []string) *redistest.Resp {
				if args[0] == "SLOTSMGRTTAGONE" && len(args) == 5 && args[4] == key {
					return redistest.Int("1")
				}
				if args[0] == "SLOTSMGRT-EXEC-WRAPPER" && len(args) > 2 && args[1] == key {
					return redistest.Array(redistest.Int("2"), redistest.OK())
				}
				t.Errorf("unexpected route %q", args)
				return redistest.Error("ERR bad route")
			})
			dst := redistest.NewServer(t, func([]string) *redistest.Resp { return redistest.OK() })
			cfg := newProxyConfig()
			cfg.ObjectEnabled = true
			cfg.BackendNumberDatabases = 1
			d := NewRouter(cfg)
			defer d.Close()
			fillStreamSlot(t, d, key, &models.Slot{BackendAddr: dst.Addr(), MigrateFrom: src.Addr(), ForwardMethod: method})
			waitBackendConn(t, d, src.Addr(), false)
			waitBackendConn(t, d, dst.Addr(), false)
			s := &Session{config: cfg}
			for _, args := range cmds {
				if r := streamCall(t, s, d, args...); !r.IsString() || string(r.Value) != "OK" {
					t.Fatalf("%v -> %v", args, r)
				}
				if method == models.ForwardSync {
					if !commandExists(dst.Commands(), args) {
						t.Fatalf("missing target %v", args)
					}
				} else if !commandExists(src.Commands(), append([]string{"SLOTSMGRT-EXEC-WRAPPER", key}, args...)) {
					t.Fatalf("missing source wrapper %v", args)
				}
			}
			if len(src.Commands()) != len(cmds) || method == models.ForwardSemiAsync && len(dst.Commands()) != 0 {
				t.Fatalf("src=%v dst=%v", src.Commands(), dst.Commands())
			}
		})
	}
}

func TestKeyRoutesReactorAndRaw(t *testing.T) {
	correct := redistest.NewServer(t, func([]string) *redistest.Resp { return redistest.Int("1") })
	decoy := redistest.NewServer(t, func([]string) *redistest.Resp { return redistest.Int("0") })
	router := newReactorTestRouter(t, correct.Addr(), func(c *Config) { c.ProxyRawPassthrough = true })
	fillReactorSlot(t, router, decoy.Addr(), "2")
	fillReactorSlot(t, router, correct.Addr(), "{vip}:a")
	_, addr := startReactorEngine(t, router, reactorOptions{})
	c := dialReactorTest(t, addr)
	c.send("SINTERCARD", "2", "{vip}:a", "{vip}:b")
	if got := c.replyValue(); got != "1" {
		t.Fatalf("reply %q", got)
	}
	c.send("SINTERCARD", "2", "{vip}:a", "{foo}:b")
	streamRespErrorContains(t, c.reply(), "CROSSSLOT")
	if correct.CountCommand("SINTERCARD") != 1 || decoy.CountCommand("SINTERCARD") != 0 {
		t.Fatal("reactor bypassed key validation")
	}
}

func TestKeyRoutesInvalidationAndMirror(t *testing.T) {
	mirror := &mirrorSink{mode: MirrorModeWrite}
	cfg := newProxyConfig()
	cfg.HotKeyCacheEnabled = true
	cfg.HotKeyCacheKeys = []string{"{a}:hot", "{a}:other"}
	d := NewRouter(cfg)
	defer d.Close()
	for _, op := range []string{"HTTL", "HPTTL", "HPEXPIRETIME", "HRANDFIELD", "BITFIELD_RO", "ZMSCORE"} {
		name, flag, err := getOpInfo(redisMultiBulk(strings.ToLower(op), "{a}:hot"))
		if err != nil || name != op || flag.IsMasterOnly() || !flag.IsReadOnly() || mirror.acceptsKnown(flag) {
			t.Errorf("read %s flags=%v err=%v", name, flag, err)
		}
		if d.hotKeyCacheInvalidationPlanForRequest(&Request{OpStr: name, OpFlag: flag}).active() {
			t.Errorf("read %s cleared cache", name)
		}
	}
	for _, op := range []string{"GETEX", "DELEX", "GETDEL", "HGETEX", "HSETEX", "HEXPIRE", "HGETDEL"} {
		args := redisMultiBulk(op, "{a}:hot")
		name, flag, err := getOpInfo(args)
		if err != nil || flag != FlagWrite || !mirror.acceptsKnown(flag) {
			t.Fatalf("write %s flags=%v", name, flag)
		}
		plan := d.hotKeyCacheInvalidationPlanForRequest(&Request{OpStr: name, OpFlag: flag, Multi: args})
		if !plan.active() || plan.clearDB || len(plan.keys) != 1 || string(plan.keys[0]) != "{a}:hot" {
			t.Fatalf("cache plan for %s: %+v", name, plan)
		}
	}
	for _, name := range []string{"blmpop", "BZMPOP", "WAITAOF", "MSETEX", "FCALL_RO", "slotsmgrt-exec-wrapper", "SLOTSRESTORE-ASYNC-AUTH2", "hotkeys"} {
		op, f, err := getOpInfo(redisMultiBulk(name))
		if err != nil || op != strings.ToUpper(name) || !f.IsNotAllowed() {
			t.Fatalf("%s not denied", name)
		}
	}
}

func TestCheckedRoutesACLBeforeWrapper(t *testing.T) {
	cfg := newProxyConfig()
	cfg.CodisACLEnabled = true
	cfg.BackendNumberDatabases = 1
	src := redistest.NewServer(t, func(a []string) *redistest.Resp {
		if a[0] == "ACL" {
			return redistest.Bulk("no key access")
		}
		return redistest.OK()
	})
	dst := redistest.NewServer(t, nil)
	s, addr := openStartedProxy(t, cfg)
	defer s.Close()
	if err := s.SetACL(&models.ACL{Revision: 1, Enabled: true, Users: []*models.ACLUser{{Name: "reader", Enabled: true, PasswordHashes: []string{models.ACLPasswordHash([]byte("pwd"))}, Rules: []string{"+@read", "~{vip}:a"}}}}); err != nil {
		t.Fatal(err)
	}
	if err := s.FillSlot(&models.Slot{Id: int(Hash([]byte("{vip}:a")) % MaxSlotNum), BackendAddr: dst.Addr(), MigrateFrom: src.Addr(), ForwardMethod: models.ForwardSemiAsync}); err != nil {
		t.Fatal(err)
	}
	c := dialProxy(t, addr)
	defer c.Close()
	if !proxyCall(t, c, "AUTH", "reader", "pwd").IsString() {
		t.Fatal("auth")
	}
	streamRespErrorContains(t, proxyCall(t, c, "SINTERCARD", "2", "{vip}:a", "{vip}:b"), "NOPERM")
	if !commandExists(src.Commands(), []string{"ACL", "DRYRUN", "reader", "SINTERCARD", "2", "{vip}:a", "{vip}:b"}) || src.CountCommand("SLOTSMGRT-EXEC-WRAPPER") != 0 || dst.CountCommand("SINTERCARD") != 0 {
		t.Fatalf("source %v target %v", src.Commands(), dst.Commands())
	}
}
