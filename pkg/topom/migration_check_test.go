package topom

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/migration"
	"github.com/realli07kkk/kibikv/pkg/shake/commands"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

func TestMigrationInspectionAPI(t *testing.T) {
	_, h, auth := newDataMigrationAPIServer(t)
	rec := serveTopomAPIRequest(t, h, topomAPIRequest{method: "GET", path: "/api/topom/data-migration/commands/" + auth})
	var list []commands.Definition
	decodeTopomAPIResponse(t, rec, &list)
	if !slices.ContainsFunc(list, func(x commands.Definition) bool { return x.Name == "SET" && x.HasKeys }) {
		t.Fatal("missing SET")
	}
	for _, q := range []topomAPIRequest{
		{method: "GET", path: "/api/topom/data-migration/commands/bad"},
		{method: "GET", path: "/api/topom/data-migration/report/bad/task"},
		{method: "POST", path: "/api/topom/data-migration/preflight/" + auth, body: `{"name":"no source"}`},
		{method: "GET", path: "/api/topom/data-migration/check/" + auth + "/nonexistent"},
		{method: "PUT", path: "/api/topom/data-migration/check/" + auth + "/nonexistent", body: `{"action":"start","password":"hidden"}`},
	} {
		rec := serveTopomAPIRequest(t, h, q)
		requireTopomAPIStatus(t, rec, 800)
		if strings.Contains(rec.Body.String(), "hidden") {
			t.Fatal("echoed input")
		}
	}
}

func TestMigrationInspectionValkey(t *testing.T) {
	server := migrationServerBinary(t)
	bin := filepath.Join(t.TempDir(), "kibikv-shake")
	if out, e := exec.Command("go", "build", "-mod=readonly", "-o", bin, "../../cmd/shake").CombinedOutput(); e != nil {
		t.Fatal(string(out), e)
	}
	src := startMigrationRedis(t, server)
	dst := startMigrationRedis(t, server)
	cfg := *config
	cfg.DataMigrationEnabled = true
	cfg.DataMigrationWorkspace = t.TempDir()
	cfg.DataMigrationShakeBin = bin
	s := openTopomWithConfig(t, &cfg)
	defer s.Close()
	m := s.dataMigration
	m.pollInterval = 40 * time.Millisecond
	req := &DataMigrationCreateRequest{Name: "check", Mode: "scan", Source: standaloneEndpoint(src.addr), Target: standaloneEndpoint(dst.addr),
		Filter: migration.Filter{AllowKeyPrefix: []string{"in:"}, BlockDB: []int{}}}
	src.do("SET", "ignored", "data")
	src.do("SET", "in:string", "private-value")
	src.do("SET", "in:ttl", "v", "PX", 600000)
	src.do("HSET", "in:hash", "b", "x", "a", "y")
	src.do("LPUSH", "in:list", "x", "y")
	src.do("SADD", "in:set", "z", "a", "m")
	src.do("ZADD", "in:zset", "2.5", "x", "4", "y")
	src.do("XADD", "in:stream", "1-0", "name", "value")
	src.do("SELECT", "2")
	src.do("SET", "in:two", "v")
	src.do("SELECT", "0")
	dst.do("SET", "ignore", "preserve")
	req.EmptyDBBeforeSync = true
	api := newApiClient(s)
	pre := api.encodeURL("/api/topom/data-migration/preflight/%s", api.xauth)
	var v migration.CheckResult
	raw, _ := json.Marshal(req)
	rsp, e := http.Post(pre, "application/json", strings.NewReader(string(raw)))
	if e != nil {
		t.Fatal(e)
	}
	if rsp.StatusCode != 200 {
		rsp.Body.Close()
		t.Fatal("preflight response", rsp.Status)
	}
	e = json.NewDecoder(rsp.Body).Decode(&v)
	rsp.Body.Close()
	if e != nil || v.State != "passed" || !slices.Contains(v.Warnings, "flush") || !slices.Contains(v.Target.Required, "FLUSHALL") || dst.get("ignore") != "preserve" || dst.do("DBSIZE") != int64(1) {
		t.Fatal("unsafe or invalid preflight", v, e)
	}
	req.EmptyDBBeforeSync = false
	j, e := m.Create(req)
	if e != nil {
		t.Fatal(e)
	}
	j = waitForDataMigrationState(t, m, j.ID, true)
	if j.State != "succeeded" {
		t.Fatal(j.Error, j.ConsoleTail)
	}
	url := api.encodeURL("/api/topom/data-migration/check/%s/%s", api.xauth, j.ID)
	run := func() migration.CheckResult {
		t.Helper()
		if e := rpc.ApiPutJson(url, map[string]any{"action": "start", "keys_per_second": 1000}, nil); e != nil {
			t.Fatal(e)
		}
		var result migration.CheckResult
		waitMigrationCheck(t, func() bool {
			result = migration.CheckResult{}
			if e := rpc.ApiGetJson(url, &result); e != nil {
				t.Fatal(e)
			}
			return result.State != "running"
		})
		return result
	}
	if v = run(); v.State != "equal" || v.Equal != 8 || v.Source.Keys != 8 || v.Target.Keys != 8 {
		t.Fatalf("verification: %+v", v)
	}
	export := api.encodeURL("/api/topom/data-migration/report/%s/%s", api.xauth, j.ID)
	var summary migrationReport
	if err := rpc.ApiGetJson(export, &summary); err != nil || summary.Equal != 8 || len(summary.Checks) != 4 || summary.Recovery != "finished" {
		t.Fatal(summary, err)
	}
	for name, passed := range summary.Checks {
		if !passed {
			t.Fatal(name, summary)
		}
	}
	dst.do("SET", "in:string", "other")
	dst.do("PERSIST", "in:ttl")
	dst.do("DEL", "in:hash")
	dst.do("HSET", "in:hash", "a", "y", "b", "x")
	dst.do("SET", "in:list", "v")
	dst.do("DEL", "in:set")
	dst.do("SET", "in:extra", "extra")
	v = run()
	if v.State != "different" || v.Types != 1 || v.Content != 1 || v.TTL != 1 || v.Missing != 1 || v.Extra != 1 || v.Different != 5 || v.Equal != 4 {
		t.Fatalf("diff: %+v", v)
	}
	if err := rpc.ApiGetJson(export, &summary); err != nil || summary.Checks["verification"] || summary.Different != 5 {
		t.Fatal(summary, err)
	}
	if b, e := json.Marshal(summary); e != nil || strings.Contains(string(b), "in:string") || strings.Contains(string(b), j.Dir) {
		t.Fatal("unsafe report", e)
	}
	b, e := os.ReadFile(filepath.Join(j.Dir, "check.json"))
	if e != nil || strings.Contains(string(b), "private-value") || strings.Contains(string(b), "ignored") {
		t.Fatal("sensitive result", e)
	}
	recovered := newDataMigrationManager(&cfg, s)
	defer recovered.Close()
	if x, e := recovered.verification(j.ID, "get", migration.CheckOptions{}); e != nil || x.State != "different" || x.Different != 5 {
		t.Fatal(e, x)
	}
	if e := rpc.ApiPutJson(url, map[string]any{"action": "start", "keys_per_second": 1}, nil); e != nil {
		t.Fatal(e)
	}
	if m.Remove(j.ID) == nil {
		t.Fatal("removed while checking")
	}
	if e := rpc.ApiPutJson(url, map[string]any{"action": "cancel"}, nil); e != nil {
		t.Fatal(e)
	}
	waitMigrationCheck(t, func() bool {
		v, _ := m.verification(j.ID, "get", migration.CheckOptions{})
		return v.State == "canceled"
	})
}
