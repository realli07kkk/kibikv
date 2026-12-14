package topom

import (
	stdcontext "context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

func TestEmbeddedValkeyCapabilities(t *testing.T) {
	src, e := os.ReadFile("../../extern/valkey-9.2.1/src/version.h")
	if e != nil || !strings.Contains(string(src), `#define VALKEY_VERSION "`+embeddedValkeyVersion+`"`) {
		t.Fatal("engine version changed")
	}
	bin := migrationServerBinary(t)
	a := startMigrationRedis(t, bin, "--codis-enabled", "yes")
	b := startMigrationRedis(t, bin, "--codis-enabled", "yes", "--hz", "25")
	c := startMigrationRedis(t, bin, "--codis-enabled", "yes", "--databases", "8", "--rename-command", "MSETEX", "hidden-alias")
	s := newEngineTestTopom(t, a.addr, b.addr, c.addr)
	client := newApiClient(s)
	path := client.encodeURL("/api/topom/group/capabilities/%s", client.xauth)
	var v capabilityView
	if err := rpc.ApiGetJson(path, &v); err != nil || len(v.Nodes) != 3 {
		t.Fatal(err, v)
	}
	if v.Strict || v.Expected != 450 || v.Reference != a.addr || v.ReferenceStatus != "ready" || v.Nodes[0].Commands != v.Expected || v.Nodes[0].Additional != 0 {
		body, _ := json.Marshal(v.Nodes[0])
		t.Fatalf("baseline %s", body)
	}
	if v.Nodes[1].Status != "different" || !slices.Contains(v.Nodes[1].SettingDrift, "hz") || len(v.Nodes[1].CommandDrift) > 0 {
		body, _ := json.Marshal(v.Nodes[1])
		t.Fatalf("difference %s", body)
	}
	x := v.Nodes[2]
	if x.Status != "incompatible" || x.Databases != 8 || !slices.Contains(x.InvalidSettings, "databases") || !slices.Contains(x.Missing, "MSETEX") || x.Additional != 1 {
		body, _ := json.Marshal(x)
		t.Fatalf("mismatch %s", body)
	}
	data, _ := json.Marshal(v)
	if strings.Contains(string(data), "hidden-alias") || strings.Contains(string(data), "requirepass") {
		t.Fatal("unexpected metadata exposure")
	}
	for _, query := range []string{"?group=4", "?group=1&group=2", "?offset=4", "?offset=-1", "?group=bad"} {
		if err := rpc.ApiGetJson(path+query, nil); err == nil {
			t.Fatal(query)
		}
	}
	more, e := s.inspectCapabilities(stdcontext.Background(), 0, 1, v.Topology)
	if e != nil || len(more.Nodes) != 2 || more.Reference != a.addr || more.Nodes[0].Address != b.addr || more.Nodes[0].Status != "different" {
		t.Fatal(e, more)
	}
	if _, e := s.inspectCapabilities(stdcontext.Background(), 0, 1, "stale"); e == nil {
		t.Fatal("stale page")
	}
	one, e := s.inspectCapabilities(stdcontext.Background(), 2, 0, "")
	if e != nil || len(one.Nodes) != 1 || one.Reference != b.addr || one.Nodes[0].Status != "ready" {
		t.Fatal(e, one)
	}
}

func TestStrictValkeyAdmission(t *testing.T) {
	bin := migrationServerBinary(t)
	a := startMigrationRedis(t, bin, "--codis-enabled", "yes")
	b := startMigrationRedis(t, bin, "--codis-enabled", "yes", "--databases", "8")
	c := startMigrationRedis(t, bin, "--codis-enabled", "yes", "--rename-command", "HGETEX", "renamed-secret")
	cfg := newStatsTestConfig()
	cfg.ProductAuth = ""
	cfg.ValkeyStrictAdmissionEnabled = true
	s := openTopomWithConfig(t, cfg)
	defer s.Close()
	if e := s.CreateGroup(1); e != nil {
		t.Fatal(e)
	}
	for _, bad := range []*migrationRedis{b, c} {
		// 基础模式的热缓存不能免除严格验证。
		m, e := bad.c.Info()
		if e != nil {
			t.Fatal(e)
		}
		seedAdmissionStats(t, s, bad.addr, m["run_id"])
		serverAdmission.store(bad.addr, time.Now(), m["run_id"], 0)
		if e := s.checkSlotActionServers(10, a.addr, bad.addr, false); e == nil {
			t.Fatal("warm D12 cache accepted")
		}
		if e := s.GroupAddServer(1, "", bad.addr); e == nil || strings.Contains(e.Error(), "renamed-secret") {
			t.Fatal("invalid node", e)
		}
	}
	if e := s.GroupAddServer(1, "", a.addr); e != nil {
		t.Fatal(e)
	}
	if e := s.GroupAddServer(1, "", b.addr); e == nil {
		t.Fatal("replica accepted")
	}
	contextCreateGroup(t, s, statsTestGroup(2, b.addr))
	contextUpdateSlotMapping(t, s, &models.SlotMapping{Id: 15, GroupId: 1})
	if e := s.SlotCreateAction(15, 2); e != nil {
		t.Fatal(e)
	}
	if _, _, e := s.SlotActionPrepare(); e == nil || !strings.Contains(e.Error(), "databases") {
		t.Fatal("migration", e)
	}
	if g := s.topo.Load().group[1]; len(g.Servers) != 1 || g.Servers[0].Addr != a.addr {
		t.Fatal(g)
	}
}

func TestValkeyCommandDifference(t *testing.T) {
	row := func(name string, arity int64, flag string) []any {
		return []any{name, arity, []any{flag}, int64(1), int64(1), int64(1), []any{}, []any{}, []any{}, []any{}}
	}
	names := []string{"GET"}
	expected := map[string]int64{"GET": 2}
	var a, b nodeCapability
	if !a.parseCommands(names, expected, []any{row("get", 2, "readonly")}, true) || !b.parseCommands(names, expected, []any{row("get", 3, "write")}, true) {
		t.Fatal("parse")
	}
	b.compare(&a)
	if !slices.Equal(b.Arity, []string{"GET"}) || !slices.Equal(b.CommandDrift, []string{"GET"}) {
		t.Fatal(b.Arity, b.CommandDrift)
	}
	for _, bad := range []any{nil, []any{123}, []any{[]any{"get"}}, []any{row("get", 2, "readonly"), row("GET", 2, "readonly")}} {
		if (&nodeCapability{}).parseCommands(names, expected, bad, false) {
			t.Fatal(bad)
		}
	}
}

func TestStrictAdmissionRejectsIncompleteEvidence(t *testing.T) {
	cfg := NewDefaultConfig()
	if cfg.ValkeyStrictAdmissionEnabled || cfg.ValkeyAdmissionDatabases != 16 {
		t.Fatal("unexpected defaults")
	}
	cfg.ValkeyStrictAdmissionEnabled = true
	cfg.ValkeyAdmissionDatabases = 0
	if cfg.Validate() == nil {
		t.Fatal("strict admission without an explicit database count")
	}
	n := startMigrationRedis(t, migrationServerBinary(t), "--codis-enabled", "yes")
	s := newEngineTestTopom(t, n.addr)
	for _, tc := range []struct{ key, value string }{
		{"valkey_version", "9.2.1"}, {"valkey_version", ""}, {"valkey_version", "9.2.2 private-string"}, {"run_id", ""}, {"loading", "1"},
	} {
		info, e := n.c.Info()
		if e != nil {
			t.Fatal(e)
		}
		info["redis_version"] = embeddedValkeyVersion
		info[tc.key] = tc.value
		v := s.nodeCapabilities(n.c, info, true, false)
		if v.admissionError() == nil || !slices.Contains(v.Problems, tc.key) || strings.Contains(v.Version, "private-string") {
			t.Fatal(tc, v.Problems)
		}
	}
	at := time.Now()
	cache := &serverAdmissionCache{entries: map[string]serverAdmissionEntry{}}
	cache.store("node", at, "run", 16)
	if !cache.hit("node", at, "run", 16) || cache.hit("node", at, "run", 32) || cache.hit("node", at, "run", 0) {
		t.Fatal("strict cache mixed profiles")
	}
}
