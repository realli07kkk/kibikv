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

	"github.com/realli07kkk/kibikv/pkg/alert"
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
	if _, ok := snap.Values[clusterResource]["input_bps"]; ok {
		t.Error("采集中断一分钟后不应再沿用上一轮计数")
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
	prim.Stats["role"], rep.Stats["role"] = "master", "slave"
	prim.Stats["loading"], rep.Stats["loading"] = "0", "0"
	prim.Stats["master_replid"], rep.Stats["master_replid"] = "history", "history"
	rep.Stats["master_sync_in_progress"] = "0"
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

func TestHistoryLagRequiresComparableOffsets(t *testing.T) {
	now := time.Now()
	g, st := replicaFixture("a", "b", now)
	snap := &topoSnapshot{group: map[int]*models.Group{1: g}}
	engine, err := alert.Open(t.TempDir(), "demo", 5*time.Second, nil)
	if err != nil {
		t.Fatal(err)
	}
	rule := alert.Rule{ID: "lag", Scope: "group", Severity: "warning", Metric: "lag_bytes", Op: "gt", Threshold: 2}
	rev := engine.Revision()
	if err := engine.Apply(alert.Change{Op: "save", Rule: &rule, Expected: &rev}, now.Unix()); err != nil {
		t.Fatal(err)
	}
	build := func() *monitor.Frame {
		st.servers["a"].UnixTime, st.servers["b"].UnixTime = now.Unix(), now.Unix()
		f := new(historyCollector).frame(now)
		f.serverMetrics(snap, st, time.Minute)
		engine.Observe(f.Frame)
		now = now.Add(5 * time.Second)
		return f.Frame
	}
	if build().Values["group/1"]["lag_bytes"] != 5 || len(engine.View().Active) != 1 {
		t.Fatal("应先触发复制积压告警")
	}
	rep := st.servers["b"].Stats
	for _, tc := range []struct{ key, value string }{
		{"slave_repl_offset", "101"}, {"slave_repl_offset", "-1"}, {"master_replid", "other"},
		{"master_link_status", "down"}, {"master_sync_in_progress", "1"}, {"role", "master"}, {"loading", "1"},
	} {
		old := rep[tc.key]
		rep[tc.key] = tc.value
		f := build()
		for _, id := range []string{"server/b", "group/1", clusterResource} {
			if v, ok := f.Values[id]["lag_bytes"]; ok {
				t.Errorf("%s=%s 时 %s 应缺测，得到 %v", tc.key, tc.value, id, v)
			}
		}
		if active := engine.View().Active["lag/group/1"]; !active.Missing || active.Fired == 0 {
			t.Errorf("%s=%s 时已触发的告警未保留为缺测", tc.key, tc.value)
		}
		rep[tc.key] = old
	}
	st.servers["a"].Stats["master_repl_offset"] = "9007199254740993"
	rep["slave_repl_offset"] = "9007199254740992"
	if f := build(); f.Values["group/1"]["lag_bytes"] != 1 || len(engine.View().Active) != 0 {
		t.Fatal("恢复同源复制后应精确计算偏移差并恢复告警", f.Values)
	}
}

func TestHistoryUnknownProcessHasNoDelta(t *testing.T) {
	h := new(historyCollector)
	now := time.Now()
	f := h.frame(now)
	f.delta("server/a", "", map[string]float64{"hits": 10})
	v := &proxy.MonitorSnapshot{Stats: &proxy.Stats{}, Rules: map[string][]proxy.RuleCounters{proxy.ReadRoutingPolicy: {{ID: "test", Matched: 1}}}}
	f.proxyBase("proxy/p", v, true)
	h.previous = f.counters
	f = h.frame(now.Add(5 * time.Second))
	if rates := f.delta("server/a", "", map[string]float64{"hits": 20}); len(rates) > 0 {
		t.Fatal("无法确认进程身份时仍计算增量", rates)
	}
	v.Rules[proxy.ReadRoutingPolicy][0].Matched++
	f.proxyBase("proxy/p", v, true)
	if _, ok := f.Values["rule/read-routing:test"]["matched_per_second"]; ok {
		t.Fatal("不能只依靠规则版本确定代理未重启")
	}
}

func TestHistoryProxySessionMetrics(t *testing.T) {
	h := new(historyCollector)
	v := &proxy.MonitorSnapshot{Stats: &proxy.Stats{Online: true}, Boot: "one"}
	now := time.Unix(200, 0)
	const id = "proxy/example"
	sample := func() map[string]float64 {
		f := h.frame(now)
		f.proxyBase(id, v, false)
		h.previous = f.counters
		now = now.Add(5 * time.Second)
		return f.Values[id]
	}
	if _, ok := sample()["pipeline_pending_bytes"]; ok {
		t.Fatal("旧版本没有报告字节数")
	}
	v.Stats.SessionFailures = &proxy.SessionFailures{ExecInvalidated: 15, WaitLost: 1}
	v.Stats.Pipeline.Live = 700
	v.Stats.ACLPool.Active = 7
	v.Stats.Sentinels.Routes = map[int]proxy.MasterRoute{1: {Since: 180}, 2: {}}
	a := sample()
	if _, ok := a["wait_lost_per_second"]; ok || a["master_pending_groups"] != 1 || a["master_oldest_pending_seconds"] != 25 || a["pipeline_pending_bytes"] != 700 || a["acl_backend_connections"] != 7 {
		t.Fatal(a)
	}
	v.Stats.SessionFailures.ExecInvalidated += 5
	v.Stats.SessionFailures.WaitLost += 10
	v.Stats.Pipeline.Disconnected = 15
	v.Stats.ACLPool.Reconnects = 20
	v.Stats.ACLPool.Evicted = 25
	b := sample()
	if b["wait_lost_per_second"] != 2 || b["exec_invalidated_per_second"] != 1 || b["pipeline_slow_clients_per_second"] != 3 || b["acl_backend_reconnects_per_second"] != 4 || b["acl_backend_evicted_per_second"] != 5 {
		t.Fatal(b)
	}
	v.Boot = "two"
	if _, ok := sample()["wait_lost_per_second"]; ok {
		t.Fatal("进程变化后不得计算增量")
	}
}
