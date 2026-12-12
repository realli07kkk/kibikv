package topom

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/monitor"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

func TestHistoryAPI(t *testing.T) {
	cfg := *config
	cfg.HistoryEnabled = true
	cfg.HistoryDirectory = t.TempDir()
	s, e := New(newDiskClient(t), &cfg)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	if e = s.Start(false); e != nil {
		t.Fatal(e)
	}
	p, c := openProxy(t)
	defer c.Shutdown()
	contextCreateProxy(t, s, p)
	if e = c.Start(); e != nil {
		t.Fatal(e)
	}
	a := sessionSocket(t, p.ProxyAddr)
	v, e := c.Monitor()
	if e != nil || v.Input < 23 || v.Output < 5 || v.Stats.Runtime == nil || v.Boot == "" {
		t.Fatal(e, v)
	}
	a.Close()
	if _, e := proxy.NewApiClient(p.AdminAddr).Monitor(); e == nil {
		t.Fatal("monitor requires xauth")
	}
	now := time.Now()
	s.captureHistory(now.Add(-time.Minute))
	s.recordEvent("test", "cluster/total", "changed")
	s.captureHistory(now)
	api := newApiClient(s)
	prefix := func(k string) string { return api.encodeURL("/api/topom/monitor/%s/%s", k, api.xauth) }
	var v1 monitor.Result
	if e = rpc.ApiGetJson(prefix("history")+"?scope=proxy&metric=connections&range=5m&forward=topom_test", &v1); e != nil || v1.Frames != 2 || len(v1.Rows) != 1 ||
		v1.Rows[0].Name != p.ProxyAddr || len(v1.Rows[0].Points) != 2 || len(v1.Events) != 1 || v1.Status != "ready" {
		t.Fatal(e, v1)
	}
	var snap monitor.Frame
	if e = rpc.ApiGetJson(prefix("snapshot"), &snap); e != nil || snap.Values[clusterResource]["proxies_online"] != 1 || snap.Values[clusterResource]["monitor_coverage"] != 1 {
		t.Fatal(e, snap)
	}
	for u, needle := range map[string]string{prefix("history") + "?format=csv": "timestamp,scope", prefix("metrics"): "codis_qps{"} {
		res, e := http.Get(u)
		if e != nil {
			t.Fatal(e)
		}
		b, e := io.ReadAll(res.Body)
		res.Body.Close()
		if e != nil || res.StatusCode != 200 || !bytes.Contains(b, []byte(needle)) || bytes.Contains(b, []byte(cfg.ProductAuth)) {
			t.Fatal(e, res.StatusCode, needle)
		}
	}
	if rpc.ApiGetJson(api.encodeURL("/api/topom/monitor/history/bad"), &v1) == nil {
		t.Fatal("history xauth")
	}
	if rpc.ApiGetJson(prefix("history")+"?range=5y", &v1) == nil {
		t.Fatal("invalid period")
	}
}

func TestHistoryDisabledAndFailure(t *testing.T) {
	s := openTopom(t)
	defer s.Close()
	c := newApiClient(s)
	var res monitor.Result
	if e := rpc.ApiGetJson(c.encodeURL("/api/topom/monitor/history/%s", c.xauth), &res); e != nil || res.Enabled || res.Status != "disabled" {
		t.Fatal(e, res)
	}
	cfg := *config
	cfg.HistoryEnabled = true
	cfg.HistoryDirectory = filepath.Join(t.TempDir(), "blocked")
	if e := os.WriteFile(cfg.HistoryDirectory, []byte("do not replace"), 0600); e != nil {
		t.Fatal(e)
	}
	x, e := New(newDiskClient(t), &cfg)
	if e != nil {
		t.Fatal(e)
	}
	defer x.Close()
	if e = x.Start(false); e != nil {
		t.Fatal(e)
	}
	x.captureHistory(time.Now())
	if !x.history.degraded.Load() || x.history.latest.Load() == nil {
		t.Fatal("storage failure hidden")
	}
	if _, e := x.Stats(); e != nil {
		t.Fatal(e)
	}
	cfg.HistoryPeriod = 1
	if e := cfg.Validate(); e == nil || !strings.Contains(e.Error(), "history") {
		t.Fatal(e)
	}
}

func TestHistoryFrameRatesAndHA(t *testing.T) {
	h := new(historyCollector)
	now := time.Now()
	snap := &topoSnapshot{group: map[int]*models.Group{1: {Id: 1, Servers: []*models.GroupServer{{Addr: "node:1"}, {Addr: "node:2"}}}},
		proxy: map[string]*models.Proxy{"one": {ProxyAddr: "p:1"}}}
	info := func(addr string) *RedisStats {
		return &RedisStats{UnixTime: now.Unix(), Stats: map[string]string{
			"run_id": addr, "used_memory": "80", "maxmemory": "100", "used_cpu_sys": "40", "used_cpu_user": "20", "master_repl_offset": "100",
			"slave_repl_offset": "85", "master_addr": "node:1", "master_link_status": "up", "keyspace_hits": "100", "keyspace_misses": "10",
		}}
	}
	prim, rep := info("node:1"), info("node:2")
	st := &statsSnapshot{servers: map[string]*RedisStats{"node:1": prim, "node:2": rep}}
	v := &proxy.MonitorSnapshot{Stats: &proxy.Stats{Online: true}, Boot: "first", Input: 500}
	v.Stats.Ops.Cmd = []*proxy.OpStats{{OpStr: "GET", Calls: 1, Usecs: 30}}
	reads := &proxy.ReadCounts{}
	v.Rules = map[string][]proxy.RuleCounters{proxy.ReadRoutingPolicy: {{ID: "test", Reads: reads}}}
	build := func() *frameBuilder {
		f := h.frame(now)
		f.proxyMetrics(snap, st, map[string]*proxy.MonitorSnapshot{"one": v}, time.Minute)
		f.serverMetrics(snap, st, time.Minute)
		h.up, h.previous, h.state = f.up, f.counters, f.state
		now = now.Add(10 * time.Second)
		return f
	}
	f := build()
	if _, ok := f.Values["proxy/p:1"]["input_bps"]; ok || f.Values[clusterResource]["used_bytes"] != 80 || f.Values[clusterResource]["memory_percent"] != 80 ||
		f.Values["group/1"]["lag_bytes"] != 15 {
		t.Fatal(f.Values)
	}
	prim.Stats["keyspace_hits"] = "109"
	prim.Stats["keyspace_misses"] = "11"
	v.Stats.Ops.Cmd[0].Calls = 11
	v.Stats.Ops.Cmd[0].Usecs = 130
	v.Input += 1000
	reads.Replica = 100
	reads.Fallback = 20
	reads.Reduced = 30
	reads.Primary = 60
	v.Stats.Ops.Total = 20
	v.Stats.Ops.Fails = 2
	f = build()
	if f.Values["proxy/p:1"]["input_bps"] != 100 || f.Values[clusterResource]["error_percent"] != 10 || f.Values["server/node:1"]["hit_percent"] != 90 ||
		f.Values["command/GET"]["avg_us"] != 10 {
		t.Fatal(f.Values)
	}
	rates := f.Values["rule/read-routing:test"]
	if rates["replica_reads_per_second"] != 10 || rates["replica_fallback_per_second"] != 2 || rates["replica_reduced_per_second"] != 3 || rates["primary_reads_per_second"] != 6 {
		t.Fatal(rates)
	}
	v.Boot = "new"
	rep.Timeout = true
	f = build()
	if _, ok := f.Values["proxy/p:1"]["input_bps"]; ok || len(f.Events) < 2 {
		t.Fatal(f.Events)
	}
	rep.Timeout = false
	snap.group[1].Servers = []*models.GroupServer{{Addr: "node:2"}, {Addr: "node:1"}}
	f = build()
	if f.Values["server/node:2"]["recovery_seconds"] != 10 || f.Values[clusterResource]["ha_switches"] != 1 {
		t.Fatal(f.Values)
	}
}
