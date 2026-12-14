package topom

import (
	"encoding/json"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

func TestValkeyCatalog(t *testing.T) {
	a := startMigrationRedis(t, migrationServerBinary(t), "--codis-enabled", "yes")
	meta, values, e := valkeyConfig(a.c)
	if e != nil {
		t.Fatal(e)
	}
	for name, d := range valkeySettings {
		m, ok := meta[name]
		if !ok || !validValkeyValue(name, d.Default, m) {
			t.Errorf("%s missing or invalid default %+v", name, m)
		}
		if v, ok := values[name]; !ok || v != d.Default && name != "save" && name != "maxclients" {
			t.Errorf("%s got %q, want %q", name, v, d.Default)
		}
	}
	if len(values) != len(valkeySettings) {
		t.Fatal(len(values))
	}
	for name, v := range map[string]string{"maxmemory-scripts": "50%", "maxmemory": "34359738368", "priority-subnets": "10.1.0.0/16,::1/128", "save": "30 2 60 1", "commandlog-request-larger-than": "-1", "hotkeys-top-k": "1000", "repl-compression": "zstd"} {
		if !validValkeyValue(name, v, meta[name]) {
			t.Error(name, v)
		}
	}
	for name, v := range map[string]string{"maxmemory-scripts": "-5", "maxmemory-clients": "101%", "maxmemory": "10MB", "priority-subnets": "private\nname", "save": "60", "hotkeys-top-k": "1001", "latency-monitor-threshold": "-1", "io-threads": "0", "appendfsync": "on", "repl-backlog-size": "32", "hz": "0", "requirepass": "secret", "aclfile": "/a"} {
		if validValkeyValue(name, v, meta[name]) {
			t.Error(name, v)
		}
	}
	for _, flag := range []string{"protected", "sensitive", "alias", "hidden", "new-flag", "immutable"} {
		x, e := parseConfigInfo([]any{[]any{"name", "appendonly", "type", "bool", "flags", []any{flag}}})
		if e != nil || len(x) > 0 {
			t.Fatal(flag, x, e)
		}
	}
	for _, bad := range []any{nil, []any{"maxmemory"}, []any{[]any{"name", "requirepass", "type", "string", "flags", []any{}}}, []any{[]any{"name", "maxmemory", "type", "numeric", "flags", []any{}}}} {
		if _, e := parseConfigInfo(bad); e == nil {
			t.Fatal(bad)
		}
	}
}

func TestValkeyParameterBatch(t *testing.T) {
	bin := migrationServerBinary(t)
	a, b := startMigrationRedis(t, bin, "--codis-enabled", "yes"), startMigrationRedis(t, bin, "--codis-enabled", "yes", "--hz", "20")
	s := newEngineTestTopom(t, a.addr, b.addr)
	client := newApiClient(s)
	path := client.encodeURL("/api/topom/parameters/valkey/%s", client.xauth)
	get := func() valkeyView {
		t.Helper()
		var v valkeyView
		if e := rpc.ApiGetJson(path, &v); e != nil || len(v.Nodes) != 2 {
			t.Fatal(e)
		}
		data, _ := json.Marshal(v)
		if strings.Contains(string(data), "requirepass") || strings.Contains(string(data), "masterauth") {
			t.Fatal("credential exposure")
		}
		return v
	}
	request := func(v valkeyView, values map[string]string) valkeyRequest {
		q := valkeyRequest{Topology: v.Topology, Expected: &v.Revision, Values: values, Confirm: "APPLY"}
		for _, n := range v.Nodes {
			before := map[string]string{}
			for k := range values {
				before[k] = n.Current[k]
			}
			q.Nodes = append(q.Nodes, valkeyCheck{n.Group, &n.Index, n.RunID, before})
		}
		return q
	}
	put := func(q valkeyRequest) valkeyReceipt {
		t.Helper()
		var v valkeyReceipt
		if e := rpc.ApiPutJson(path, q, &v); e != nil {
			t.Fatal(e)
		}
		return v
	}
	v := get()
	if v.Revision != 0 || v.Nodes[0].Current["hz"] != "10" || v.Nodes[1].Current["hz"] != "20" {
		t.Fatal(v.Nodes[0].Status, v.Nodes[1].Status)
	}
	for _, bad := range []valkeyRequest{request(v, map[string]string{"requirepass": "secret"}), request(v, nil), {}} {
		if e := rpc.ApiPutJson(path, bad, nil); e == nil {
			t.Fatal("invalid request")
		}
	}
	for _, bad := range []map[string]string{{"hz": "9999"}, {"maxclients-reserved": "2"}, {"priority-subnets": "::1", "maxclients-reserved": "10", "maxclients": "5"}} {
		if r := put(request(v, bad)); r.Complete || r.Revision != 0 {
			t.Fatal(r)
		}
	}
	values := map[string]string{"hz": "15", "priority-subnets": "127.0.0.1/32", "maxclients-reserved": "2", "hotkeys-top-k": "16", "save": "30 5 60 2"}
	stale := request(v, values)
	stale.Nodes[1].RunID = "wrong"
	if r := put(stale); r.Complete || r.Revision != 0 || r.Nodes[0].Status != "not_sent" || r.Nodes[1].Status != "stale" {
		t.Fatal(r)
	}
	if get().Nodes[0].Current["hz"] != "10" {
		t.Fatal("preflight mutated node")
	}
	q := request(v, values)
	if r := put(q); !r.Complete || r.Revision != 1 {
		t.Fatal(r)
	}
	if e := rpc.ApiPutJson(path, q, nil); e == nil {
		t.Fatal("stale revision")
	}
	v = get()
	if len(v.Batches) != 1 || !maps.Equal(v.Nodes[0].Target, values) || len(v.Nodes[0].Drift) != 0 || v.Nodes[1].Current["hz"] != "15" {
		t.Fatal(v.Batches)
	}
	undo := request(v, values)
	undo.Rollback = 1
	undo.Values = nil
	b.do("CONFIG", "SET", "hz", "21")
	if r := put(undo); r.Complete || r.Revision != 1 {
		t.Fatal(r)
	}
	if !slices.Contains(get().Nodes[1].Drift, "hz") {
		t.Fatal("expected drift")
	}
	b.do("CONFIG", "SET", "hz", "15")
	if r := put(undo); !r.Complete || r.Revision != 2 {
		t.Fatal(r)
	}
	v = get()
	if v.Nodes[0].Current["hz"] != "10" || v.Nodes[1].Current["hz"] != "20" || v.Nodes[1].Current["priority-subnets"] != "" {
		t.Fatal(v.Nodes[1].Current)
	}
	q = request(v, map[string]string{"hz": "13"})
	q.Nodes = q.Nodes[:1]
	q.Rewrite = true
	if e := rpc.ApiPutJson(path, q, nil); e == nil {
		t.Fatal("rewrite needs confirmation")
	}
	q.Confirm = "REWRITE"
	if r := put(q); r.Complete || r.Nodes[0].Status != "rewrite_unconfirmed" || r.Revision != 3 {
		t.Fatal(r)
	}
	v = get()
	if v.Nodes[0].Current["hz"] != "13" || v.Nodes[1].Current["hz"] != "20" {
		t.Fatal("wrong rollout scope")
	}
}

func TestValkeyReplicaRewrite(t *testing.T) {
	bin := migrationServerBinary(t)
	conf := filepath.Join(t.TempDir(), "node.conf")
	if e := os.WriteFile(conf, []byte("hz 21\n"), 0600); e != nil {
		t.Fatal(e)
	}
	a := startMigrationRedis(t, bin, "--codis-enabled", "yes")
	host, port, _ := net.SplitHostPort(a.addr)
	b := startMigrationRedisWithConfig(t, bin, conf, "--codis-enabled", "yes", "--replicaof", host, port)
	waitMigrationCheck(t, func() bool {
		m, e := b.c.Info()
		return e == nil && (m["master_link_status"] == "up" || m["primary_link_status"] == "up")
	})
	s := newEngineTestTopom(t)
	contextCreateGroup(t, s, statsTestGroup(1, a.addr, b.addr))
	v, e := s.readValkeyParameters(t.Context(), 0)
	if e != nil || len(v.Nodes) != 2 || v.Nodes[1].Status != "ok" {
		t.Fatal(v, e)
	}
	n := v.Nodes[1]
	r, e := s.writeValkeyParameters(t.Context(), valkeyRequest{Expected: &v.Revision, Topology: v.Topology, Confirm: "REWRITE", Rewrite: true, Nodes: []valkeyCheck{{1, &n.Index, n.RunID, map[string]string{"hz": "21"}}}, Values: map[string]string{"hz": "24"}})
	if e != nil || !r.Complete {
		t.Fatal(r, e)
	}
	data, e := os.ReadFile(conf)
	if e != nil || !strings.Contains(string(data), "hz 24\n") {
		t.Error("rewrite did not update the replica config", e)
	}
	_, current, e := valkeyConfig(a.c)
	if e != nil || current["hz"] != "10" {
		t.Fatal(e, "unexpected change on primary")
	}
}
