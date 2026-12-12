package proxy

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
)

func TestFunctionsGuards(t *testing.T) {
	srv := redistest.NewServer(t, nil)
	defaults := newTestRouterWith(t, srv.Addr(), nil)
	s := &Session{config: defaults.config}
	for _, cmd := range []string{"FCALL", "FCALL_RO", "FUNCTION"} {
		if e := s.handleRequest(&Request{Multi: queryArgs(cmd, "f", "1", "k")}, defaults); e == nil || opTable[cmd].Flag&FlagMirrorDeny == 0 {
			t.Fatal(cmd)
		}
	}
	ro := newTestRouterWith(t, srv.Addr(), func(c *Config) { c.FunctionReadEnabled = true })
	s = &Session{config: ro.config}
	if e := s.handleRequest(&Request{Multi: queryArgs("FCALL", "f", "1", "k")}, ro); e == nil {
		t.Fatal("read-only opened write")
	}
	for _, a := range [][]string{
		{"FCALL_RO", "f", "-1"}, {"FCALL_RO", "f", "2", "k"}, {"FCALL_RO", "", "1", "k"},
		{"FUNCTION", "LIST", "WITHCODE"}, {"FUNCTION", "LIST", "WITHCODE\x00"}, {"FUNCTION", "DELETE", "test"}, {"FUNCTION", "LOAD", "source"},
		{"FUNCTION", "STATS", "ON", "127.0.0.1:1"}, {"FUNCTION", "LIST", "LIBRARYNAME", "a", "WITHCODE"},
		{"FUNCTION", "KILL"}, {"FUNCTION", "RESTORE", "payload"}, {"FUNCTION", "DUMP"}, {"FUNCTION", "FLUSH"},
	} {
		streamRespErrorContains(t, streamCall(t, s, ro, a...), "ERR")
	}
	streamRespErrorContains(t, streamCall(t, s, ro, "FCALL_RO", "f", "2", "x", "{x}"), "CROSSSLOT")
	if srv.CountCommand("FUNCTION") != 0 || srv.CountCommand("FCALL_RO") != 0 || srv.CountCommand("FCALL") != 0 {
		t.Fatal("reached backend")
	}
	for _, sel := range []string{"FUNCTION|LIST", "FUNCTION|STATS", "@script", "FCALL_RO"} {
		p, err := compileCommandPolicy([]byte(`[{"id":"deny","mode":"enforce","commands":["` + sel + `"],"action":"deny"}]`))
		if err != nil {
			t.Fatal(err)
		}
		p.install(ro, "")
		cmd := strings.Split(sel, "|")
		if len(cmd) == 1 {
			cmd = []string{"FCALL_RO", "f", "1", "k"}
		}
		streamRespErrorContains(t, streamCall(t, s, ro, cmd...), "NOPERM")
	}
	ro.commands.Store(nil)
	if !streamCall(t, s, ro, "FCALL_RO", "f", "1", "a", "value").IsString() {
		t.Fatal("read denied")
	}
	r := &Request{Multi: queryArgs("FCALL", "name", "2", "a", "b", "value"), OpStr: "FCALL"}
	if k := r.keysForPolicy(); k.n != 2 || string(k.at(0)) != "a" || string(k.at(1)) != "b" || string(getHashKey(r.Multi, r.OpStr)) != "a" {
		t.Fatal("key layout")
	}
	r.Multi = queryArgs("FCALL", "name", "0", "arg")
	if getHashKey(r.Multi, r.OpStr) != nil || r.keysForPolicy().n != 0 {
		t.Fatal("argument treated as a key")
	}
}

func TestFunctionsMetadata(t *testing.T) {
	active := arrayReply(bulkReply("name"), bulkReply("fn"), bulkReply("command"), arrayReply(bulkReply("FCALL"), bulkReply("sensitive")), bulkReply("duration_ms"), intReply(9))
	counts := arrayReply(bulkReply("libraries_count"), intReply(1), bulkReply("functions_count"), intReply(2))
	stats := arrayReply(bulkReply("running_script"), active, bulkReply("engines"), arrayReply(bulkReply("LUA"), counts))
	if ms, ok := cleanFunctionStats(stats); !ok || ms != 9 {
		t.Fatal(ms, ok)
	}
	data, e := redis.EncodeToBytes(stats)
	if e != nil || bytes.Contains(data, []byte("sensitive")) {
		t.Fatal("arguments leaked")
	}
	if _, ok := cleanFunctionStats(arrayReply(bulkReply("x"))); ok {
		t.Fatal("invalid stats")
	}
	if sortFunctionList(arrayReply(arrayReply(queryArgs("library_name", "lib", "engine", "lua", "functions", "bad", "library_code", "private")...))) {
		t.Fatal("unexpected fields")
	}
	srv := redistest.NewServer(t, func(a []string) *redis.Resp {
		if a[0] == "FUNCTION" {
			return redis.NewErrorf("NOPERM denied")
		}
		return redistest.OK()
	})
	d := newTestRouterWith(t, srv.Addr(), func(c *Config) { c.FunctionReadEnabled = true; c.CodisACLEnabled = true })
	if e := d.SetACL(aclTestACL(1, true, "app_ro", "secret")); e != nil {
		t.Fatal(e)
	}
	s := &Session{config: d.config}
	s.setACLIdentity(aclTestIdentity(1))
	streamRespErrorContains(t, streamCall(t, s, d, "FUNCTION", "LIST", "ON", srv.Addr()), "NOPERM")
	if !commandExists(srv.Commands(), []string{"AUTH", "app_ro", "secret"}) || !commandExists(srv.Commands(), []string{"FUNCTION", "LIST"}) || d.dedicated.active.Load() != 0 {
		t.Fatal("wrong ACL or leaked target")
	}
}

func TestFunctionsCache(t *testing.T) {
	srv := redistest.NewServer(t, func(a []string) *redis.Resp {
		if a[0] == "GET" {
			return bulkReply("value")
		}
		return RespOK
	})
	cfg := newHotKeyCacheTestConfig("a", "b")
	cfg.FunctionCallEnabled = true
	cfg.HotKeyCacheTTL.Set(time.Minute)
	d := newHotKeyCacheTestRouter(t, cfg, srv.Addr(), "a", "b")
	defer d.Close()
	s := &Session{config: cfg}
	read := func() {
		for _, k := range []string{"a", "b"} {
			hotKeyCacheCall(t, s, d, "GET", k)
		}
	}
	read()
	hotKeyCacheCall(t, s, d, "FCALL_RO", "f", "1", "a")
	read()
	if srv.CountCommand("GET") != 2 {
		t.Fatal("read evicted cache")
	}
	hotKeyCacheCall(t, s, d, "FCALL", "f", "1", "a")
	read()
	if srv.CountCommand("GET") != 4 {
		t.Fatal("stale cache after function write")
	}
}
