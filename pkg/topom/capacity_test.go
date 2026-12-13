package topom

import (
	"math"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/monitor"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

func TestCapacityHistoryAndShrink(t *testing.T) {
	cfg := *config
	cfg.HistoryEnabled = true
	cfg.HistoryDirectory = t.TempDir()
	s := openTopomWithConfig(t, &cfg)
	defer s.Close()
	now := time.Now()
	store, e := monitor.Open(cfg.HistoryDirectory, cfg.ProductName, 7, 4<<20, now)
	if e != nil {
		t.Fatal(e)
	}
	s.history.store.Store(store)
	snap := &topoSnapshot{proxy: map[string]*models.Proxy{"p": {}}, group: map[int]*models.Group{1: {Id: 1, Servers: []*models.GroupServer{{Addr: "a"}, {Addr: "r"}}}, 2: {Id: 2, Servers: []*models.GroupServer{{Addr: "b"}}}}}
	for i := range MaxSlotNum {
		snap.slots = append(snap.slots, &models.SlotMapping{Id: i, GroupId: 1 + i%2})
	}
	sample := func(name string, n, q int) *RedisStats {
		return &RedisStats{UnixTime: now.Unix(), Stats: map[string]string{"role": "master", "loading": "0", "run_id": name, "used_memory": strconv.Itoa(n), "maxmemory": "1000", "instantaneous_ops_per_sec": strconv.Itoa(q)}}
	}
	st := &statsSnapshot{servers: map[string]*RedisStats{"a": sample("a", 600, 70), "b": sample("b", 200, 30), "r": sample("r", 900, 99)}}
	s.statsView.Store(st)
	s.topo.Store(snap)
	for i := 14; i >= 0; i-- {
		frame := monitor.NewFrame(now.Unix() - int64(300*i))
		frame.Topology = topologyDigest(snap)
		if i == 13 {
			frame.Topology = "prior"
		}
		frame.GroupRuns = map[int]string{1: capacityGeneration(st.servers["a"].Stats), 2: capacityGeneration(st.servers["b"].Stats)}
		for _, k := range []string{"group/1", "group/2"} {
			frame.Set(k, "online", 1)
			frame.Set(k, "capacity_bytes", 1000)
		}
		frame.Set("group/1", "used_bytes", 600-float64(i))
		frame.Set("group/2", "used_bytes", 200)
		frame.Set(clusterResource, "monitor_coverage", 1)
		frame.Set(clusterResource, "slot_data_stable", 1)
		frame.Set("slot/5", "key_bytes_per_second", 400)
		if e := store.Append(frame); e != nil {
			t.Fatal(e)
		}
		s.history.latest.Store(frame)
	}
	api := newApiClient(s)
	path := api.encodeURL("/api/topom/monitor/capacity/%s", api.xauth)
	var v capacityReport
	if e := rpc.ApiGetJson(path+"?range=6h&remove=2&days=1&target=75&forward=demo", &v); e != nil {
		t.Fatal(e)
	}
	if v.Limit != 2000 || v.Used != 800 || v.Risk != "shortfall" || v.Predicted != 2 || *v.CurrentGap != 67 || *v.ForecastGap != 451 || len(v.Hot) != 1 || v.Hot[0].Group != 2 || *v.Skew != 1.5 || *v.LoadSkew != 1.4 {
		t.Fatal(v)
	}
	g := v.Groups[0]
	if g.ID != 1 || g.Slots != 512 || len(g.Points) != 13 || math.Abs(*g.Daily-288) > 1e-6 || math.Abs(*g.FullDays-400.0/288) > 1e-6 || g.Boundary != "topology" || v.Groups[1].FullDays != nil {
		t.Fatal(g)
	}
	st.servers["a"] = sample("new", 600, 70)
	next, e := s.capacityReport(t.Context(), capacityQuery{Days: 1, Target: 75, Window: 21600}, now)
	if e != nil || next.Predicted != 1 || next.Groups[0].Boundary != "generation" || next.ForecastGap != nil {
		t.Fatal(next, e)
	}
	st.servers["b"].UnixTime -= 3600
	incomplete, e := s.capacityReport(t.Context(), capacityQuery{Days: 1, Target: 75, Window: 21600}, now)
	if e != nil || incomplete.CurrentGap != nil || incomplete.Risk != "unknown" || incomplete.Complete != 1 {
		t.Fatal(incomplete, e)
	}
	for _, q := range []string{"remove=3", "target=96", "range=90d", "days=0", "days=1&days=2"} {
		if rpc.ApiGetJson(path+"?"+q, nil) == nil {
			t.Fatal(q)
		}
	}
}

func TestCapacityForecastQuality(t *testing.T) {
	for _, tc := range []struct {
		vals      []float64
		trend     string
		projected bool
	}{
		{[]float64{100, 100, 100, 100, 100, 100}, "stable", true},
		{[]float64{100, 120, 10, 190, 12, 150}, "volatile", false},
		{[]float64{150, 140, 130, 120, 110, 100}, "declining", true},
		{[]float64{100, 120}, "insufficient", false},
	} {
		g := capacityGroup{Used: finiteNumber(100), Limit: finiteNumber(500), Status: "ready", Trend: "insufficient"}
		for i, v := range tc.vals {
			g.Points = append(g.Points, monitor.Point{float64(i * 360), v})
		}
		g.forecast(7)
		if g.Trend != tc.trend || (g.Forecast != nil) != tc.projected || g.FullDays != nil || g.Forecast != nil && *g.Forecast != 100 {
			t.Fatal(g)
		}
	}
	if q, e := parseCapacity(url.Values{}); e != nil || q.Target != 75 || q.Days != 7 || q.Window != 86400 {
		t.Fatal(q, e)
	}
}

func TestCapacityRequiresConfirmedPrimary(t *testing.T) {
	now := time.Now().Unix()
	g := &models.Group{Id: 1, Servers: []*models.GroupServer{{Addr: "node"}}}
	for _, tc := range []struct{ role, loading string }{{"", "0"}, {"master", ""}, {"replica", "0"}, {"primary", "1"}} {
		info := map[string]string{"role": tc.role, "loading": tc.loading, "used_memory": "70", "maxmemory": "100"}
		st := &statsSnapshot{servers: map[string]*RedisStats{"node": {UnixTime: now, Stats: info}}}
		row := groupCapacity(g, st, now, 30)
		v := capacityReport{Groups: []capacityGroup{row}, capacityQuery: capacityQuery{Target: 75}}
		v.finish()
		if row.Status == "ready" || v.Complete != 0 || v.CurrentGap != nil || v.Risk != "unknown" {
			t.Errorf("角色或加载状态未确认时仍计算了整体容量 %v %+v", tc, v)
		}
	}
}

func TestCapacityLimitsAndExactTarget(t *testing.T) {
	now := time.Now().Unix()
	g := &models.Group{Id: 1, Servers: []*models.GroupServer{{Addr: "node"}}}
	info := map[string]string{"role": "master", "loading": "0", "used_memory": "57", "maxmemory": "100"}
	st := &statsSnapshot{servers: map[string]*RedisStats{"node": {UnixTime: now, Stats: info}}}
	row := groupCapacity(g, st, now, 30)
	for i := range 6 {
		row.Points = append(row.Points, monitor.Point{float64(i * 360), 57})
	}
	v := capacityReport{Groups: []capacityGroup{row}, History: "ready", capacityQuery: capacityQuery{Target: 57, Days: 1}}
	v.finish()
	if v.Risk != "within" || v.CurrentGap == nil || *v.CurrentGap != 0 || v.ForecastGap == nil || *v.ForecastGap != 0 {
		t.Errorf("恰好达到目标时不应产生扩容缺口 %+v", v)
	}
	info["maxmemory"] = "1e-308"
	if row := groupCapacity(g, st, now, 30); row.Status == "ready" || row.Percent != nil {
		t.Fatalf("无效容量上限 %+v", row)
	}
}

func TestCapacityStopsAtEvictionsBetweenBuckets(t *testing.T) {
	now := time.Now()
	store, err := monitor.Open(t.TempDir(), "demo", 1, 4<<20, now)
	if err != nil {
		t.Fatal(err)
	}
	g := &models.Group{Id: 1, Servers: []*models.GroupServer{{Addr: "node"}}}
	info := map[string]string{"role": "master", "loading": "0", "run_id": "same", "used_memory": "100", "maxmemory": "500", "evicted_keys": "1"}
	st := &statsSnapshot{servers: map[string]*RedisStats{"node": {UnixTime: now.Unix(), Stats: info}}}
	row := groupCapacity(g, st, now.Unix(), 30)
	appendFrame := func(age int64, total, rate float64) {
		f := monitor.NewFrame(now.Unix() - age)
		f.GroupRuns = map[int]string{1: row.generation}
		f.Set("group/1", "online", 1)
		f.Set("group/1", "capacity_bytes", 500)
		f.Set("group/1", "used_bytes", 100-float64(age)/1000)
		f.Set("group/1", "evictions_per_second", rate)
		f.Set("server/node", "evicted_total", total)
		if err := store.Append(f); err != nil {
			t.Fatal(err)
		}
	}
	for i := int64(7); i >= 2; i-- {
		appendFrame(i*1000, 0, 0)
	}
	// 1 天窗口的每个桶只取最后一帧，发生淘汰的这一帧会被跳过。
	appendFrame(1250, 1, 1)
	appendFrame(1000, 1, 0)
	appendFrame(0, 1, 0)
	v := capacityReport{At: now.Unix(), History: "ready", Groups: []capacityGroup{row}, capacityQuery: capacityQuery{Window: 86400, Target: 75, Days: 7}}
	v.trend(t.Context(), store, 15)
	v.finish()
	if got := v.Groups[0]; got.Boundary != "evicted" || len(got.Points) != 2 || v.ForecastGap != nil {
		t.Fatal("不应跨越淘汰点预测", got)
	}
}
