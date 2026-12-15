package cluster

import (
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/realli07kkk/kibikv/tools/kibikv-bench/internal/keyspace"
)

func TestCounterDeltasRequireStableViews(t *testing.T) {
	const addr = "10.0.0.3:19000"
	var first ProxyView
	first.Model.Start = "boot"
	first.Stats.Policies = map[string]PolicyVersion{"read-routing": {Revision: 1, Digest: "first"}}
	first.Stats.HotKey.Hits = 3
	next := first
	next.Stats.HotKey.Hits += 91
	next.Stats.QPS.Rejected += 4
	next.Stats.Mirror.Dropped += 10
	before := Snapshot{Proxies: map[string]ProxyView{addr: first}, ReadRouting: map[string]RoutingCounters{addr: {Replica: 80, Primary: 3}}}
	after := Snapshot{Proxies: map[string]ProxyView{addr: next}, ReadRouting: map[string]RoutingCounters{addr: {Replica: 180, Primary: 6, Fallback: 2}}}
	deltas, err := after.Delta(&before)
	d := deltas[addr]
	if err != nil || d.CacheHits != 91 || d.QPSRejected != 4 || d.MirrorDropped != 10 || d.Reads == nil || d.Reads.Replica != 100 || d.Reads.Primary != 3 || d.Reads.Fallback != 2 {
		t.Fatalf("delta %+v err=%v", d, err)
	}
	for _, change := range []func(*ProxyView){
		func(p *ProxyView) { p.Model.Start = "other" },
		func(p *ProxyView) { p.Stats.Policies = map[string]PolicyVersion{"read-routing": {Revision: 2}} },
		func(p *ProxyView) { p.Stats.ACLRevision++ },
		func(p *ProxyView) { p.Stats.HotKey.Hits = 0 },
	} {
		p := next
		change(&p)
		after.Proxies[addr] = p
		if got, err := after.Delta(&before); err == nil || len(got) > 0 {
			t.Fatalf("invalid sample accepted: %v", got)
		}
	}
}

func TestStaticNonContiguousMapAndProxyValidation(t *testing.T) {
	s := testSpec()
	for i := range keyspace.MaxSlotNum {
		g := i % 2
		s.Slots = append(s.Slots, slotRow{ID: &i, BackendGroup: s.Groups[g].GID, Backend: s.Groups[g].Servers[0].Addr})
	}
	topo, err := NewControl(s, "", "").FetchTopology()
	if err != nil || topo.Source != "manifest.slots" || len(topo.Groups) != 2 || topo.Groups[1].Slots != 512 {
		t.Fatalf("static: %+v %v", topo.Groups, err)
	}
	if err := topo.checkProxySlots(s.Slots); err != nil {
		t.Fatal(err)
	}
	s.Slots[42].Backend = "unknown:6379"
	if err := topo.checkProxySlots(s.Slots); err == nil {
		t.Fatal("wrong proxy master accepted")
	}
	s.Slots[42].Backend = s.Groups[0].Servers[0].Addr
	s.Slots[42].MigrateFrom = "node4:6379"
	if err := topo.checkProxySlots(s.Slots); err == nil {
		t.Fatal("migrating proxy slot accepted")
	}
}

func TestReadRoutingUsesOnlyCounters(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || !strings.HasSuffix(r.URL.Path, "/read-routing") {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		fmt.Fprint(w, `{"rules":[{"prefix":"private-rule"}],"history":[{"secret":"old-rule"}],"proxies":[
		{"address":"10.0.0.2:19000","revision":8,"digest":"hash","status":"ready","counters":[{"matched":6,"reads":{"primary":3,"replica":3}},{"matched":4,"rejected":1,"reads":{"replica":3}}]},
		{"address":"10.0.0.3:19000","status":"behind"}]}`)
	}))
	defer srv.Close()
	ctrl := NewControl(&Spec{Dashboard: &DashboardSpec{Addr: strings.TrimPrefix(srv.URL, "http://")}, XAuth: "test"}, "", "")
	const addr = "10.0.0.2:19000"
	p := ProxyView{}
	p.Stats.Policies = map[string]PolicyVersion{"read-routing": {Revision: 8, Digest: "hash"}}
	s := Snapshot{Proxies: map[string]ProxyView{addr: p}}
	if err := ctrl.readCounters(&s); err != nil {
		t.Fatal(err)
	}
	if v := s.ReadRouting[addr]; v.Replica != 6 || v.Primary != 3 || v.Matched != 10 || v.Rejected != 1 || len(s.ReadRouting) != 1 {
		t.Fatalf("unexpected totals: %v", s.ReadRouting)
	}
	raw, _ := json.Marshal(s)
	if strings.Contains(string(raw), "-rule") {
		t.Fatal("leaked raw rules")
	}
	p.Stats.Policies["read-routing"] = PolicyVersion{Revision: 9}
	if err := ctrl.readCounters(&s); err == nil {
		t.Fatal("accepted stale counters")
	}
}

func TestDashboardTLSWithRedirectAndXAuthProtection(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/next", 302)
			return
		}
		if r.URL.Path == "/next" {
			t.Error("followed redirect")
		}
		json.NewEncoder(w).Encode(testDashboardStats())
	}))
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	s := testSpec()
	s.XAuth = "secret-token"
	s.Dashboard = &DashboardSpec{Addr: strings.TrimPrefix(srv.URL, "https://")}
	t.Setenv("KIBIKV_DASHBOARD_TLS_CA_FILE", path)
	t.Setenv("CODIS_DASHBOARD_TLS_CA_FILE", "unused")
	for _, prefix := range []string{"KIBIKV", "CODIS"} {
		t.Setenv(prefix+"_DASHBOARD_TLS_CERT_FILE", "")
		t.Setenv(prefix+"_DASHBOARD_TLS_KEY_FILE", "")
	}
	ctrl := NewControl(s, "", "")
	if err := ctrl.ConfigureTLS(); err != nil {
		t.Fatal(err)
	}
	if _, err := ctrl.FetchTopology(); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.dashboardView("redirect", new(any)); err == nil || !strings.Contains(err.Error(), "302") {
		t.Fatalf("redirect handling: %v", err)
	}
	srv.Close()
	if _, err := ctrl.FetchTopology(); err == nil || strings.Contains(err.Error(), s.XAuth) {
		t.Fatalf("unsafe transport error: %v", err)
	}
}

func TestLocalProcessGuard(t *testing.T) {
	s := testSpec()
	s.Dashboard = &DashboardSpec{Addr: "host1:18080"}
	s.Proxies = []ProxySpec{{Addr: "10.0.0.2:19000", AdminAddr: "10.0.0.2:11080", PID: 123, Conf: "/tmp/none"}}
	ctrl := NewControl(s, "", "")
	if err := ctrl.CheckLocalProxy(0); err == nil {
		t.Fatal("remote PID accepted")
	}
}
