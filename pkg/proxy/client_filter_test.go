package proxy

import (
	"strings"
	"testing"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
)

func TestValkeyClientFilters(t *testing.T) {
	r := benchmarkClients(3)
	caller := r.sessions[1]
	b := r.sessions[2]
	b.setDatabase(4)
	b.clientNames.Store(&clientNames{"queue", "lib", "v1"})
	b.blocked.Store(true)
	c := r.sessions[3]
	c.subCounts.Store(&subscriptionCounts{1})
	call := func(a ...string) *redis.Resp {
		req := &Request{Multi: redisMultiBulk(append([]string{"CLIENT", "LIST"}, a...)...)}
		if e := r.handleRequestClient(caller, req); e != nil {
			t.Fatal(e)
		}
		return req.Resp
	}
	for _, filters := range []string{
		"ID 1 2 3 SKIPME yes NOT-ID 3 TYPE NORMAL USER default",
		"FLAGS b DB 4 NOT-TYPE pubsub LIB-NAME lib LIB-VER v1",
		"NAME queue NOT-FLAGS P NOT-USER other NOT-DB 0",
		"ADDR 10.24.0.3:35002 IP 10.24.0.3 LADDR 10.24.0.7:19000 NOT-IP 192.0.2.3",
		"IDLE 1 MAXAGE 50 NOT-LIB-NAME test NOT-LIB-VER v2 NOT-NAME other NOT-CAPA r ID 2",
	} {
		result := call(strings.Fields(filters)...)
		rows := parseClientList(result.Value)
		if result.IsError() || len(rows) != 1 || rows[0]["id"] != "2" || rows[0]["flags"] != "b" {
			t.Fatalf("%s %s", filters, result.Value)
		}
	}
	for _, arg := range []string{"TYPE primary", "TYPE replica", "CAPA r", "FLAGS H", "NOT-ADDR 10.24.0.3:35002 ID 2"} {
		v := call(strings.Fields(arg)...)
		if !v.IsBulkBytes() || v.Value != nil {
			t.Fatal(arg, v)
		}
	}
	for _, arg := range []string{"FLAGS ?", "CAPA z", "MAXAGE 0", "IDLE -1", "IP 10.0.0", "TYPE pubsub TYPE normal", "SKIPME true", "DB -2", "NOT-ID", "ID 1 DB", "NOT-MAXAGE 1"} {
		if v := call(strings.Fields(arg)...); !v.IsError() {
			t.Fatal(arg, v)
		}
	}
	if rows := parseClientList(call("type", "PUBSUB").Value); len(rows) != 1 || rows[0]["id"] != "3" {
		t.Fatal(rows)
	}
}

func TestValkeyFilteredKill(t *testing.T) {
	cfg := newProxyConfig()
	cfg.ProxyAddr = "127.0.0.1:0"
	cfg.ClientExtensionsEnabled = true
	cfg.ClientKillEnabled = true
	cfg.ClientKillFilterEnabled = true
	p, addr := openStartedProxy(t, cfg)
	defer p.Close()
	caller, other, keep := dialProxy(t, addr), dialProxy(t, addr), dialProxy(t, addr)
	defer caller.Close()
	defer other.Close()
	defer keep.Close()
	if !proxyCall(t, other, "CLIENT", "SETNAME", "old").IsString() || !proxyCall(t, keep, "CLIENT", "SETNAME", "keep").IsString() {
		t.Fatal("name")
	}
	if !proxyCall(t, caller, "CLIENT", "KILL", "SKIPME", "no").IsError() {
		t.Fatal("missing filter")
	}
	if v := proxyCall(t, caller, "CLIENT", "KILL", "NAME", "old", "TYPE", "normal", "USER", "default", "SKIPME", "no"); !v.IsInt() || string(v.Value) != "1" {
		t.Fatal(v)
	}
	if !proxyCall(t, keep, "CLIENT", "ID").IsInt() || !proxyCall(t, caller, "CLIENT", "ID").IsInt() {
		t.Fatal("wrong target")
	}
}

func TestSDKProbeBackend(t *testing.T) {
	be := redistest.NewServer(t, func(a []string) *redis.Resp {
		if a[0] == "INFO" && len(a) > 1 {
			return redistest.Bulk(strings.Join(a[1:], ","))
		}
		if a[0] == "PING" && len(a) == 2 {
			return redistest.Bulk(a[1])
		}
		return redistest.OK()
	})
	d := newTestRouterWith(t, be.Addr(), nil)
	s := &Session{config: d.config}
	for _, args := range [][]string{{"PING", "sdk\x00\r\n"}, {"PING", be.Addr(), "sdk"}, {"INFO", "server"}, {"INFO", "stats", "clients"}, {"INFO", be.Addr(), "memory"}} {
		v := streamCall(t, s, d, args...)
		want := strings.Join(args[1:], ",")
		if len(args) > 2 && args[1] == be.Addr() {
			want = args[2]
		}
		if !v.IsBulkBytes() || string(v.Value) != want {
			t.Fatalf("%q %s", args, v.Value)
		}
	}
	for _, args := range [][]string{{"PING", "a", "b"}, {"INFO", "127.0.0.1:0"}, {"PING", "bad\r\n:123"}} {
		v := streamCall(t, s, d, args...)
		if !v.IsError() || strings.ContainsAny(string(v.Value), "\r\n") {
			t.Fatal(args, v)
		}
	}
}
func TestProtocolPolicyAliases(t *testing.T) {
	p, e := compileCommandPolicy([]byte(`[{"id":"a","mode":"enforce","action":"deny","commands":["SENTINEL|GET-MASTER-ADDR-BY-NAME","PUBSUB|NUMSUB","COMMAND|INFO"]}]`))
	if e != nil {
		t.Fatal(e)
	}
	for _, a := range [][]string{{"SENTINEL", "get-primary-addr-by-name"}, {"PUBSUB", "numsub"}, {"COMMAND", "info"}} {
		if !p.rules[0].selected(&Request{OpStr: a[0], Multi: queryArgs(a...)}) {
			t.Fatal(a)
		}
	}
}

func TestReactorCommandCatalog(t *testing.T) {
	be := redistest.NewServer(t, func(a []string) *redis.Resp {
		if a[0] == "COMMAND" {
			if len(a) > 1 && a[1] == "LIST" {
				return redis.NewArray(queryArgs("get", "flushall", "config|set", "memory|usage", "client|kill"))
			}
			return redis.NewErrorf("NOPERM test")
		}
		return redistest.OK()
	})
	d := newReactorTestRouter(t, be.Addr(), func(c *Config) { c.ProxyRawPassthrough = true })
	_, addr := startReactorEngine(t, d, reactorOptions{})
	c := dialReactorTest(t, addr)
	c.send("COMMAND", "LIST")
	c.send("COMMAND", "COUNT")
	rows := c.reply().Array
	if len(rows) != 3 || string(rows[0].Value) != "get" || string(rows[1].Value) != "memory|usage" || string(rows[2].Value) != "slotsmapping" {
		t.Fatal(rows)
	}
	streamRespErrorContains(t, c.reply(), "NOPERM")
}
func TestCommandCatalogRejectsMalformed(t *testing.T) {
	v := commandCatalog{config: newProxyConfig()}
	if v.infoRows(redis.NewArray(queryArgs("get")), nil, "", false) != nil || v.docsRows(redis.NewArray(queryArgs("get")), nil, "", false) != nil {
		t.Fatal("invalid structure")
	}
	for _, k := range []string{"ACL", "client|kill", "script|debug", "cluster|nodes", "memory|purge", "command|fake", "ping|message", "flUshDB", "sdk.ext"} {
		if v.visible(k) {
			t.Error(k)
		}
	}
}

func TestSessionControlGates(t *testing.T) {
	cfg := NewDefaultConfig()
	view := commandCatalog{config: cfg}
	if view.visible("RESET") || view.visible("CLIENT|UNBLOCK") {
		t.Fatal("enabled by default")
	}
	cfg.ClientUnblockEnabled = true
	if cfg.Validate() == nil || view.visible("CLIENT|UNBLOCK") {
		t.Fatal("missing prerequisites")
	}
	cfg.ClientExtensionsEnabled = true
	cfg.BlockingCommandsEnabled = true
	cfg.SessionResetEnabled = true
	if !view.visible("RESET") || !view.visible("CLIENT|UNBLOCK") || view.visible("CLIENT|KILL") {
		t.Fatal("incorrect visibility")
	}
}

func TestReactorSessionReset(t *testing.T) {
	be := redistest.NewServer(t, func(a []string) *redis.Resp { return redistest.OK() })
	d := newReactorTestRouter(t, be.Addr(), func(c *Config) {
		c.ProxyRawPassthrough = true
		c.SessionResetEnabled = true
		c.ClientExtensionsEnabled = true
	})
	_, addr := startReactorEngine(t, d, reactorOptions{})
	c := dialReactorTest(t, addr)
	c.send("CLIENT", "SETNAME", "before")
	c.send("RESET")
	c.send("CLIENT", "GETNAME")
	if v := c.reply(); string(v.Value) != "OK" {
		t.Fatal(v)
	}
	if v := c.reply(); string(v.Value) != "RESET" {
		t.Fatal(v)
	}
	if v := c.reply(); !v.IsBulkBytes() || v.Value != nil {
		t.Fatal(v)
	}
}
