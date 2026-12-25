package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/route"
	"github.com/realli07kkk/kibikv/pkg/topom"
)

func examplePlan(t *testing.T, name string) (clusterPlan, planLayout) {
	t.Helper()
	p, ok := readClusterPlan("../../deploy/plans/" + name + ".json")
	r := &planReport{Passed: true}
	l := p.validate(r)
	if !ok || p.Purpose != name || !r.Passed || r.Assigned != 1024 {
		t.Fatalf("invalid %s %+v", name, r)
	}
	return p, l
}

func TestClusterPlanTemplatesAndBoundaries(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "://bad")
	for _, name := range []string{"demo", "development", "ha", "secure", "observed", "restore"} {
		p, _ := examplePlan(t, name)
		run := func(args ...string) planReport {
			t.Helper()
			cfg, _, err := parseAdminArgs(append([]string{"--cluster-plan=../../deploy/plans/" + name + ".json"}, args...))
			if err != nil || cfg.Command != "cluster-plan" {
				t.Fatal(err)
			}
			var b bytes.Buffer
			code := runClusterPlan(cfg, &b)
			var r planReport
			if json.Unmarshal(b.Bytes(), &r) != nil || r.Passed != (code == 0) || len(r.Manual) == 0 {
				t.Fatalf("unexpected %s", b.String())
			}
			return r
		}
		if r := run(); !r.Passed || r.Phase != "offline" || r.Assigned != 1024 {
			t.Fatal(r)
		}
		if r := run("--core=127.0.0.1:99"); r.Passed || r.Phase != "online" || r.Findings[len(r.Findings)-1].Check != "live.endpoint" {
			t.Fatal("target mismatch should not connect")
		}
		p.Hosts[0].Console = p.Hosts[0].Core
		r := &planReport{Passed: true}
		p.validate(r)
		if r.Passed {
			t.Fatal("port collision")
		}
	}
	for _, edit := range []func(*clusterPlan){
		func(p *clusterPlan) { p.Hosts[1].Domain = p.Hosts[2].Domain },
		func(p *clusterPlan) { p.Hosts[1].Proxies = nil },
		func(p *clusterPlan) { p.Hosts[2].Sentinel = 0 },
		func(p *clusterPlan) { p.Hosts[1].Servers[1].Role = "primary" },
		func(p *clusterPlan) { p.Hosts[1].Servers = p.Hosts[1].Servers[:1] },
		func(p *clusterPlan) { p.Hosts[2].Peer = 0 },
		func(p *clusterPlan) { p.Hosts[0].IP = "::1" },
		func(p *clusterPlan) { p.Slots[0].Start = nil },
		func(p *clusterPlan) { *p.Slots[1].Start = 511 },
		func(p *clusterPlan) { *p.Slots[1].Start = 513 },
		func(p *clusterPlan) { p.Purpose = "restore" },
	} {
		p, _ := examplePlan(t, "ha")
		edit(&p)
		r := &planReport{Passed: true}
		p.validate(r)
		if r.Passed {
			t.Fatal("invalid reference topology accepted")
		}
	}
	for _, args := range [][]string{{"--cluster-plan=a", "--force"}, {"--cluster-plan=a", "--core=aa", "--remove-proxy"}, {"--cluster-plan=a", "--proxy=b"}, {"--cluster-plan=a", "x"}, {"--cluster-plan="}} {
		if _, _, err := parseAdminArgs(args); err == nil {
			t.Fatal(args)
		}
	}
	path := filepath.Join(t.TempDir(), "plan")
	for _, s := range []string{`{"Schema":1,"schema":1}`, `{"hosts":null}`, `{"secret":"do-not-reflect"}`, `{}{}`, strings.Repeat(" ", 1<<20) + "{}"} {
		if err := os.WriteFile(path, []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
		if _, ok := readClusterPlan(path); ok {
			t.Fatal("accepted unsafe inventory")
		}
		cfg, _, _ := parseAdminArgs([]string{"--cluster-plan=" + path})
		var b bytes.Buffer
		if runClusterPlan(cfg, &b) == 0 || strings.Contains(b.String(), "do-not-reflect") {
			t.Fatal(b.String())
		}
	}
}

func sampledCluster(p clusterPlan, l planLayout) *topom.RecoveryView {
	c := &topom.ClusterPlacement{Product: p.Product, Dashboard: l.core, Owners: slices.Clone(l.owners[:]), Proxies: map[string][2]string{}, Sentinels: slices.Clone(l.sentinels)}
	v := &topom.RecoveryView{Placement: c, Owner: true, Sampled: time.Now().Unix()}
	for addr, admin := range l.proxies {
		c.Proxies[admin] = [2]string{addr, admin}
		v.Proxies = append(v.Proxies, topom.RecoveryProxy{Token: admin, State: "matched", Boot: "identity", Start: "start", ExpectedStart: "start", Serving: true, Accepting: true, Comparison: route.Comparison{Expected: "A", Effective: "A"}})
	}
	for _, id := range sortedGroupIDs(l.groups) {
		g := topom.RecoveryGroup{ID: id}
		for _, role := range []string{"primary", "replica"} {
			for addr, want := range l.groups[id] {
				if role != want {
					continue
				}
				s := topom.RecoveryServer{Address: addr, State: "matched", RunID: "id", ReplID: "h", Role: "master", Loading: "0", Offset: "9"}
				if want == "replica" {
					s.Action = "synced"
					s.Role = "slave"
					s.Upstream = g.Servers[0].Address
					s.ReplicaOffset = "9"
					s.Link = "up"
					s.Syncing = "0"
				}
				g.Servers = append(g.Servers, s)
			}
		}
		v.Groups = append(v.Groups, g)
	}
	return v
}

func TestClusterPlanOnlineUnknownsBlock(t *testing.T) {
	p, l := examplePlan(t, "ha")
	check := func(v *topom.RecoveryView, want bool) {
		t.Helper()
		r := &planReport{Passed: true}
		l.compare(p, v, r)
		if r.Passed != want {
			t.Fatalf("expected %v: %+v", want, r)
		}
	}
	check(sampledCluster(p, l), true)
	v := sampledCluster(p, l)
	v.Groups[0].Servers[1].ReplicaOffset = "6"
	r := &planReport{Passed: true}
	l.compare(p, v, r)
	if !r.Passed || len(r.Findings) != 1 || r.Findings[0].Level != "warning" {
		t.Fatal("unbudgeted lag should be visible")
	}
	for _, edit := range []func(*topom.RecoveryView){
		func(v *topom.RecoveryView) { v.Placement = nil },
		func(v *topom.RecoveryView) { v.Owner = false },
		func(v *topom.RecoveryView) { v.Changed = true },
		func(v *topom.RecoveryView) { v.OperationsUncertain = true },
		func(v *topom.RecoveryView) { v.Review = []string{"id"} },
		func(v *topom.RecoveryView) { v.Uncertain = true },
		func(v *topom.RecoveryView) { v.PendingSlots = 1 },
		func(v *topom.RecoveryView) { v.Placement.Owners[1023] = 1 },
		func(v *topom.RecoveryView) { v.Placement.Sentinels = nil },
		func(v *topom.RecoveryView) { v.Proxies[0].Accepting = false },
		func(v *topom.RecoveryView) { v.Proxies[0].Legacy = true },
		func(v *topom.RecoveryView) { v.Proxies[0].Comparison.Effective = "B" },
		func(v *topom.RecoveryView) { v.Proxies[1] = v.Proxies[0] },
		func(v *topom.RecoveryView) { v.Groups[0] = v.Groups[1] },
		func(v *topom.RecoveryView) { v.Groups[0].Maintenance = "job" },
		func(v *topom.RecoveryView) { v.Groups[0].Servers[1].Action = "synced_failed" },
		func(v *topom.RecoveryView) { v.Groups[0].Servers[1].Action = "syncing" },
		func(v *topom.RecoveryView) { v.Groups[0].Servers[1].Syncing = "1" },
		func(v *topom.RecoveryView) { v.Groups[0].Servers[1].Upstream = "other" },
		func(v *topom.RecoveryView) { v.Groups[0].Servers[0].Loading = "" },
	} {
		v := sampledCluster(p, l)
		edit(v)
		check(v, false)
	}
	for _, name := range []string{"observed", "secure", "restore"} {
		p, l = examplePlan(t, name)
		v := sampledCluster(p, l)
		check(v, false)
		v.Placement.Secure = true
		v.Placement.Metrics = true
		v.Placement.Restore = true
		check(v, true)
	}
}

func TestClusterPlanOnlineOneRead(t *testing.T) {
	p, l := examplePlan(t, "demo")
	var requests atomic.Int32
	var v *topom.RecoveryView
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != "GET" || !strings.HasPrefix(r.URL.Path, "/api/topom/recovery/") || r.URL.Query().Get("placement") != "1" {
			http.Error(w, "unexpected", 400)
			return
		}
		json.NewEncoder(w).Encode(v)
	}))
	defer srv.Close()
	l.core = srv.Listener.Addr().String()
	p.Hosts[0].Core = int(netip.MustParseAddrPort(l.core).Port())
	v = sampledCluster(p, l)
	path := filepath.Join(t.TempDir(), "plan")
	b, _ := json.Marshal(p)
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
	cfg, _, err := parseAdminArgs([]string{"--cluster-plan=" + path, "--core=" + l.core})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if runClusterPlan(cfg, &out) != 0 || requests.Load() != 1 {
		t.Fatal(out.String(), requests.Load())
	}
}

func TestClusterPlanKeepsBlockingFindings(t *testing.T) {
	r := planReport{Passed: true}
	for range 130 {
		r.note("warning", "secondary", "check")
	}
	r.note("error", "live.slots", "mismatch")
	r.note("error", "live.owner", "stale")
	if r.Passed || len(r.Findings) != 128 || r.Omitted != 4 {
		t.Fatal("report not bounded")
	}
	for _, key := range []string{"live.slots", "live.owner"} {
		if !slices.ContainsFunc(r.Findings, func(x deploymentFinding) bool { return x.Level == "error" && x.Check == key }) {
			t.Fatalf("lost blocking evidence for %s", key)
		}
	}
}

func TestRenamedPlanFields(t *testing.T) {
	f := filepath.Join(t.TempDir(), "plan.json")
	for _, tt := range []struct {
		host string
		ok   bool
	}{
		{`{"core":18080,"console":9090}`, true},
		{`{"dashboard":18080,"fe":9090}`, true},
		{`{"core":18080,"dashboard":10000}`, false},
		{`{"console":9090,"fe":10000}`, false},
		{`{"dashboard":18080,"unknown":1}`, false},
	} {
		if err := os.WriteFile(f, []byte(`{"hosts":[`+tt.host+`]}`), 0600); err != nil {
			t.Fatal(err)
		}
		p, ok := readClusterPlan(f)
		if ok != tt.ok || ok && (len(p.Hosts) != 1 || p.Hosts[0].Core != 18080 || p.Hosts[0].Console != 9090) {
			t.Fatal(tt.host, p, ok)
		}
	}
}

func TestAdminCoreOptions(t *testing.T) {
	if c := parseAdminUsage(t, "--dashboard", "localhost:18080", "stats"); c.Core.Value != "localhost:18080" {
		t.Fatal(c.Core)
	}
	if parseAdminUsageError(t, "--core=a", "--dashboard=b", "--shutdown") == nil {
		t.Fatal("地址冲突")
	}
	if c := parseAdminUsage(t, "--deployment-preflight=development", "--dashboard-config=old.toml"); !c.legacyCoreConfig || c.CoreConfig.Value != "old.toml" {
		t.Fatal(c.CoreConfig)
	}
	for _, flag := range []string{"core", "dashboard"} {
		cfg := parseAdminUsage(t, "--"+flag+"-list", "--etcd=http://localhost:2379")
		b, err := marshalCoreList([]*coreListEntry{{Name: "demo", Core: "a"}}, cfg.legacyCoreList)
		if err != nil || strings.Join(strings.Fields(string(b)), "") != `[{"name":"demo","`+flag+`":"a"}]` {
			t.Fatal(string(b), err)
		}
	}
}

func TestClusterPlanSchemaTwo(t *testing.T) {
	raw, err := os.ReadFile("../../deploy/plans/demo.json")
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "v2.json")
	read := func(b string) (clusterPlan, bool) {
		if err := os.WriteFile(out, []byte(b), 0600); err != nil {
			t.Fatal(err)
		}
		return readClusterPlan(out)
	}
	v2 := strings.NewReplacer(`"schema": 1`, `"schema": 2`, `"product"`, `"cluster_name"`).Replace(string(raw))
	p, ok := read(v2)
	r := &planReport{Passed: true}
	p.validate(r)
	if !ok || !r.Passed || p.Product != "kibikv-demo" || p.Schema != 2 {
		t.Fatal("schema 2 mismatch")
	}
	encoded, err := json.Marshal(p)
	if err != nil || bytes.Contains(encoded, []byte(`"product"`)) || !bytes.Contains(encoded, []byte(`"cluster_name"`)) {
		t.Fatal("wrong plan output")
	}
	for _, test := range []string{strings.Replace(v2, "cluster_name", "product", 1), strings.Replace(v2, `"schema": 2`, `"schema": 1`, 1), strings.Replace(v2, "{", `{"product":"",`, 1)} {
		if _, ok := read(test); ok {
			t.Fatal("mixed plan accepted")
		}
	}
}
