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
