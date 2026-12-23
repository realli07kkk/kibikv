package topom

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/monitor"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

func reportFixture(now time.Time) (*Topom, *topoSnapshot, *statsSnapshot) {
	s := &Topom{config: NewDefaultConfig()}
	s.onlineFlag.Store(true)
	snap := &topoSnapshot{proxy: map[string]*models.Proxy{"p": {Token: "p", ProxyAddr: "edge:123"}}, group: map[int]*models.Group{1: {Id: 1, Servers: []*models.GroupServer{{Addr: "master:20"}, {Addr: "replica:21"}}}}, acl: &models.ACL{}}
	for i := range MaxSlotNum {
		snap.slots = append(snap.slots, &models.SlotMapping{Id: i, GroupId: 1})
	}
	st := &statsSnapshot{
		proxies: map[string]*ProxyStats{"p": {Stats: &proxy.Stats{Online: true}, UnixTime: now.Unix()}},
		servers: map[string]*RedisStats{
			"master:20":  {UnixTime: now.Unix(), Stats: map[string]string{"role": "master", "used_memory": "10", "maxmemory": "100", "master_repl_offset": "25000000", "master_replid": "origin"}},
			"replica:21": {UnixTime: now.Unix(), Stats: map[string]string{"role": "slave", "master_addr": "master:20", "master_link_status": "up", "master_replid": "origin", "slave_repl_offset": "24000000"}},
		},
	}
	s.topo.Store(snap)
	s.statsView.Store(st)
	return s, snap, st
}

func reportHas(r HealthReport, code string) bool {
	for _, v := range r.Findings {
		if v.Code == code {
			return true
		}
	}
	return false
}
func TestHealthReportSnapshotAndCoverage(t *testing.T) {
	now := time.Now()
	s, snap, st := reportFixture(now)
	v, e := s.healthReport(now)
	if e != nil || v.Level != "ok" || v.Coverage.ServerSamples != 2 || v.Coverage.Assigned != 1024 || v.Coverage.SnapshotState != "disabled" {
		t.Fatal(v, e)
	}
	st.servers["replica:21"].Stats["slave_repl_offset"] = "1"
	st.servers["master:20"].Stats["used_memory"] = "97"
	snap.acl.Enabled = true
	snap.acl.Revision = 4
	snap.acl.Users = []*models.ACLUser{{Name: "private-user", PasswordHashes: []string{"private-hash"}}}
	snap.slots[71].GroupId = 0
	st.proxies["p"].Stats.Ops.Latency = &proxy.LatencyPercentiles{Samples: 100, P99: 30001}
	v, e = s.healthReport(now)
	if e != nil || v.Level != "critical" || v.Coverage.Latency != 1 {
		t.Fatal(v, e)
	}
	for _, c := range []string{"missing_slots", "request_p99", "acl_drift", "memory_pressure", "replica_lag"} {
		if !reportHas(v, c) {
			t.Fatal(c, v)
		}
	}
	z, _ := json.Marshal(v)
	if bytes.Contains(z, []byte("private-")) {
		t.Fatal("sensitive fields")
	}
	st.servers["replica:21"].Stats["master_replid"] = "other"
	st.servers["master:20"].UnixTime = now.Add(-time.Hour).Unix()
	st.proxies["p"].Error = rpc.NewRemoteError(fmt.Errorf("private-diagnostic"))
	v, _ = s.healthReport(now)
	if reportHas(v, "memory_pressure") || reportHas(v, "replica_lag") || !reportHas(v, "missing_sample") || !reportHas(v, "proxy_unreachable") {
		t.Fatal(v)
	}
	z, _ = json.Marshal(v)
	if bytes.Contains(z, []byte("private-")) {
		t.Fatal("raw error")
	}
}

func TestHealthReportPartialHistory(t *testing.T) {
	now := time.Now()
	s, snap, _ := reportFixture(now)
	s.config.HistoryEnabled = true
	v, _ := s.healthReport(now)
	if v.Level != "unknown" || v.Coverage.SnapshotState != "missing" {
		t.Fatal(v)
	}
	f := monitor.NewFrame(now.Unix())
	f.Topology = topologyDigest(snap)
	f.Set(clusterResource, "slot_data_stable", 1)
	f.Set("proxy/edge:123", "error_percent", 5)
	f.Set("proxy/edge:123", "calls_per_second", 21)
	key := proxy.TrafficKey{DB: 1, ID: strings.Repeat("a", 32), Slot: 22, Owner: proxy.TrafficOwner{User: "private-user"}, TrafficCount: proxy.TrafficCount{MaxReply: 3 << 20}}
	f.Diagnostics, _ = json.Marshal([]historyDiagnostic{{Address: "edge:123", Stable: true, SampleEvery: 100, CaptureID: "one", Seconds: 60, Keys: []proxy.TrafficKey{key}}})
	s.history.latest.Store(f)
	v, _ = s.healthReport(now)
	if !reportHas(v, "large_reply") || !reportHas(v, "partial_monitor") || !reportHas(v, "error_rate") {
		t.Fatal(v)
	}
	data, _ := json.Marshal(v)
	if bytes.Contains(data, []byte("private-user")) || !bytes.Contains(data, []byte("DB 1")) {
		t.Fatal("fingerprint output")
	}
	again, _ := s.healthReport(now)
	if !reflect.DeepEqual(v, again) {
		t.Fatal("inconsistent ordering")
	}
	other := *f
	other.Topology = "old"
	s.history.latest.Store(&other)
	v, _ = s.healthReport(now)
	if reportHas(v, "large_reply") || reportHas(v, "error_rate") || !reportHas(v, "snapshot_changed") {
		t.Fatal(v)
	}
	old := *f
	old.At = now.Add(-time.Hour).Unix()
	s.history.latest.Store(&old)
	v, _ = s.healthReport(now)
	if reportHas(v, "large_reply") || !reportHas(v, "old_snapshot") {
		t.Fatal(v)
	}
}

func TestHealthReportBoundedAndAuthenticated(t *testing.T) {
	now := time.Now()
	s, snap, st := reportFixture(now)
	for i := range 250 {
		token := fmt.Sprint(i)
		snap.proxy[token] = &models.Proxy{ProxyAddr: token}
	}
	st.servers["master:20"].Stats["used_memory"] = "98"
	v, _ := s.healthReport(now)
	if v.Omitted != 123 || len(v.Findings) != 128 || v.Findings[0].Code != "memory_pressure" || v.Totals["unknown"] != 250 {
		t.Fatal(v.Totals, v.Omitted)
	}
	dash := openTopom(t)
	defer dash.Close()
	c := newApiClient(dash)
	var out HealthReport
	if e := rpc.ApiGetJson(c.encodeURL("/api/topom/diagnostics/report/%s", c.xauth), &out); e != nil || !reportHas(out, "no_proxy") || out.Product != config.ProductName {
		t.Fatal(out, e)
	}
	if e := rpc.ApiGetJson(c.encodeURL("/api/topom/diagnostics/report/wrong"), nil); e == nil {
		t.Fatal("missing auth")
	}
}

func BenchmarkHealthReport(b *testing.B) {
	now := time.Now()
	s, _, _ := reportFixture(now)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if _, e := s.healthReport(now); e != nil {
			b.Fatal(e)
		}
	}
}

func TestMonitorSummaryPrivacyAndFreshness(t *testing.T) {
	now := time.Now()
	s, ss, _ := reportFixture(now)
	s.config.AlertsEnabled = true
	s.config.BackupEnabled = true
	s.config.ProductAuth = "secret-do-not-share"
	h := monitor.NewFrame(now.Unix())
	h.Topology = topologyDigest(ss)
	h.Set(clusterResource, "qps", 20)
	h.Set(clusterResource, "internal_value", 1)
	h.Set("proxy/secret", "connections", 3)
	h.Event("primary", "group/secret", "secret")
	h.Event("private", "secret", "secret")
	s.history.latest.Store(h)
	r, err := s.healthReport(now)
	if err != nil || r.Monitor.Metrics["qps"] != 20 || r.Monitor.Events["primary"] != 1 || r.Monitor.Alerts.Status != "unavailable" || !r.Monitor.Features["backup"] {
		t.Fatal(r.Monitor, err)
	}
	raw, err := json.Marshal(r.Monitor)
	if err != nil || strings.Contains(string(raw), "secret") || strings.Contains(string(raw), "private") || strings.Contains(string(raw), "internal_value") {
		t.Fatal(string(raw), err)
	}
	r, _ = s.healthReport(now.Add(time.Hour))
	if r.Monitor.Metrics != nil || r.Monitor.Events != nil {
		t.Fatal("stale frame reused")
	}
	s.config.AlertsEnabled = false
	r, _ = s.healthReport(now)
	if r.Monitor.Metrics != nil || r.Monitor.Period != 0 || r.Monitor.Alerts.Status != "disabled" {
		t.Fatal(r.Monitor)
	}
}
