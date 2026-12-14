package topom

import (
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"testing"

	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

func TestFunctionLibraryRolloutValkey(t *testing.T) {
	bin := migrationServerBinary(t)
	node := func() *migrationRedis { return startMigrationRedis(t, bin, "--codis-enabled", "yes") }
	a, b := node(), node()
	host, port, _ := net.SplitHostPort(a.addr)
	replica := startMigrationRedis(t, bin, "--codis-enabled", "yes", "--replicaof", host, port)
	waitMigrationCheck(t, func() bool {
		m, e := replica.c.Info()
		return e == nil && (m["master_link_status"] == "up" || m["primary_link_status"] == "up")
	})
	cfg := NewDefaultConfig()
	cfg.ProductName, cfg.ProductAuth, cfg.AdminAddr = "deployment", "", "127.0.0.1:0"
	cfg.FunctionManagementEnabled, cfg.FunctionBackfillEnabled = true, true
	s := openTopomWithConfig(t, cfg)
	defer s.Close()
	contextCreateGroup(t, s, statsTestGroup(1, a.addr, replica.addr))
	contextCreateGroup(t, s, statsTestGroup(2, b.addr))
	api := newApiClient(s)
	path := api.encodeURL("/api/topom/parameters/functions/%s", api.xauth)
	const name = "shop"
	code := func(v int) string {
		return fmt.Sprintf("#!lua name=shop\n-- hidden-test-source\nredis.register_function{function_name='price',callback=function(k,a) return %d end,flags={'no-writes'}}", v)
	}
	check := func(data []byte) {
		t.Helper()
		for _, bad := range []string{"hidden-test-source", "register_function", "#!lua", "sources"} {
			if strings.Contains(string(data), bad) {
				t.Fatal("source leaked", bad)
			}
		}
	}
	get := func() functionView {
		t.Helper()
		var raw json.RawMessage
		if e := rpc.ApiGetJson(path, &raw); e != nil {
			t.Fatal(e)
		}
		check(raw)
		var v functionView
		if err := json.Unmarshal(raw, &v); err != nil || !v.Enabled || !v.Backfill {
			t.Fatal(err, v)
		}
		return v
	}
	request := func(action, src string, rollback int64, group int) functionRequest {
		t.Helper()
		v := get()
		q := functionRequest{Action: action, Source: src, Name: name, Confirm: strings.ToUpper(action), Topology: v.Topology, Expected: &v.Revision, Rollback: rollback, All: group == 0}
		for _, n := range v.Nodes {
			if n.Index != 0 || group > 0 && group != n.Group {
				continue
			}
			if n.Status != "ok" {
				t.Fatal(n)
			}
			q.Nodes = append(q.Nodes, functionCheck{Group: n.Group, Run: n.Run, Before: n.Libraries[name].Hash})
		}
		return q
	}
	put := func(q functionRequest, want bool) functionReceipt {
		t.Helper()
		var raw json.RawMessage
		e := rpc.ApiPutJson(path, q, &raw)
		if !want {
			if e == nil || strings.Contains(e.Error(), "hidden-test-source") {
				t.Fatal("unexpected deployment", e)
			}
			return functionReceipt{}
		}
		if e != nil {
			t.Fatal(e)
		}
		check(raw)
		var v functionReceipt
		if err := json.Unmarshal(raw, &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	if e := rpc.ApiGetJson(api.encodeURL("/api/topom/parameters/functions/wrong"), nil); e == nil {
		t.Fatal("xauth")
	}
	first := request("publish", code(1), 0, 1)
	bad := first
	bad.All = true
	put(bad, false)
	bad = first
	bad.Name = "mismatch"
	put(bad, false)
	bad = first
	bad.Topology = "changed"
	put(bad, false)
	if r := put(first, true); r.Revision != 1 || !r.Complete || len(r.Nodes) != 2 {
		t.Fatal(r)
	}
	put(first, false)
	v := get()
	if v.Targets[name].Default != "" || v.Nodes[1].Libraries[name].Hash != libraryDigest(code(1)) || len(v.Nodes[2].Libraries) != 0 {
		t.Fatal(v)
	}
	if r := put(request("publish", code(2), 0, 0), true); r.Revision != 2 || !r.Complete || len(r.Nodes) != 3 {
		t.Fatal(r)
	}
	if b.do("FCALL_RO", "price", 0) != int64(2) {
		t.Fatal("group 2 stale")
	}
	stale := request("publish", code(3), 0, 0)
	b.do("FUNCTION", "LOAD", "REPLACE", code(8))
	put(stale, false)
	if a.do("FCALL_RO", "price", 0) != int64(2) {
		t.Fatal("wrote first group before checking second")
	}
	v = get()
	if len(v.Nodes[2].Drift) != 1 || v.Revision != 2 {
		t.Fatal(v)
	}
	put(request("publish", code(3), 0, 0), false)
	if r := put(request("repair", "", 0, 2), true); r.Revision != 2 || !r.Complete || b.do("FCALL_RO", "price", 0) != int64(2) {
		t.Fatal(r)
	}
	if r := put(request("rollback", "", 1, 0), true); r.Revision != 3 || !r.Complete || replica.do("FCALL_RO", "price", 0) != int64(1) {
		t.Fatal(r)
	}
	added, conflict := node(), node()
	conflict.do("FUNCTION", "LOAD", code(99))
	if err := s.CreateGroup(3); err != nil {
		t.Fatal(err)
	}
	if err := s.GroupAddServer(3, "", conflict.addr); err == nil || !strings.Contains(err.Error(), "library conflict") || conflict.do("FCALL_RO", "price", 0) != int64(99) {
		t.Fatal("conflict", err)
	}
	if err := s.GroupAddServer(3, "", added.addr); err != nil {
		t.Fatal(err)
	}
	if added.do("FCALL_RO", "price", 0) != int64(1) {
		t.Fatal("backfill")
	}
	if err := s.ResyncGroup(3); err != nil {
		t.Fatal(err)
	}
	if r := put(request("remove", "", 0, 3), true); r.Revision != 4 || !r.Complete || len(added.do("FUNCTION", "LIST").([]any)) != 0 || a.do("FCALL_RO", "price", 0) != int64(1) {
		t.Fatal(r)
	}
	rejected := request("publish", "#!lua name=shop\ninvalid hidden-test-source !", 0, 3)
	if r := put(rejected, true); r.Complete || r.Revision != 5 || r.Nodes[0].Status != "rejected" {
		t.Fatal(r)
	}
	if r := put(request("rollback", "", 3, 3), true); !r.Complete || r.Revision != 6 {
		t.Fatal(r)
	}
	if err := rpc.ApiGetJson(api.encodeURL("/api/topom/policies/%s/valkey-functions", api.xauth), nil); err == nil {
		t.Fatal("generic policy read")
	}
}

func TestFunctionManagementDefaults(t *testing.T) {
	s := newEngineTestTopom(t)
	api := newApiClient(s)
	path := api.encodeURL("/api/topom/parameters/functions/%s", api.xauth)
	var v functionView
	if e := rpc.ApiGetJson(path, &v); e != nil || v.Enabled || rpc.ApiPutJson(path, functionRequest{}, nil) == nil {
		t.Fatal(e, v)
	}
	cfg := NewDefaultConfig()
	cfg.FunctionBackfillEnabled = true
	if cfg.Validate() == nil {
		t.Fatal("backfill without management")
	}
	for _, code := range []string{"#!lua name=foo name=bar\nreturn 1", "#!lua name=foo\n", "#!lua name=bar\nreturn 1", "#!lua name=foo\n\x00", "#!lua name=foo\n" + strings.Repeat("x", 49<<10)} {
		if validLibrary("foo", code) {
			t.Fatal("accepted invalid source")
		}
	}
}
