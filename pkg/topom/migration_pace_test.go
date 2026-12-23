package topom

import (
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/balance"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/models/modelstest"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

func TestPaceWindowAndDecision(t *testing.T) {
	cfg := defaultPace()
	cfg.Mode = "adaptive"
	cfg.StartMinute = 23 * 60
	cfg.EndMinute = 60
	for hour, want := range map[int]bool{14: false, 15: true, 16: true, 17: false} {
		if cfg.inside(time.Date(2026, 10, 10, hour, 0, 0, 0, time.UTC)) != want {
			t.Fatal(hour)
		}
	}
	now := time.Now()
	cfg.StartMinute = 0
	cfg.EndMinute = 0
	p := &paceState{Config: cfg, Paused: true, Delay: cfg.MaxUS, Parallel: 1}
	s := &Topom{config: config}
	for i := range 3 {
		p = p.advance(paceSample{At: now.Unix(), P99: 100})
		if p.Paused != (i < 2) {
			t.Fatal(i, p)
		}
	}
	if p.Parallel != 2 || p.Delay != cfg.MaxUS/2 {
		t.Fatal(p)
	}
	p = p.advance(paceSample{At: now.Unix(), P99: cfg.SlowUS})
	if p.Parallel != 1 || p.Delay != cfg.MaxUS || p.Paused {
		t.Fatal(p)
	}
	if _, _, stop, why := s.paceDecision(p, now.Add(20*time.Second)); !stop || why != "stale" {
		t.Fatal(why)
	}
	for _, a := range []paceSample{{P99: cfg.PauseUS}, {ErrorPercent: float64(cfg.Errors)}, {Issue: "coverage"}} {
		x := p.advance(a)
		if !x.Paused || x.Parallel != 1 {
			t.Fatal(x)
		}
	}
	p.Config.Mode = "observe"
	s.pace.Store(p)
	if s.autoPaused() || s.paceInterval() != 0 {
		t.Fatal("observation altered execution")
	}
	s.SetSlotActionDisabled(true)
	if _, _, stop, why := s.paceDecision(p, now); !stop || why != "manual" {
		t.Fatal(why)
	}
}

func TestPaceStaleRecoveryNeedsConsecutiveSamples(t *testing.T) {
	cfg := defaultPace()
	cfg.Mode, cfg.Parallel = "adaptive", 8
	for _, tc := range []struct {
		name    string
		at, p99 int64
		clean   int
	}{
		{"gap", 116, 100, 1},
		{"clock-backwards", 98, 100, 1},
		{"slow-after-gap", 120, cfg.SlowUS, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &Topom{config: config}
			p := &paceState{Config: cfg, Sample: paceSample{At: 100}, Delay: cfg.MinUS, Parallel: cfg.Parallel, Clean: 2}
			if _, _, stop, why := s.paceDecision(p, time.Unix(tc.at, 0)); !stop || why != "stale" {
				t.Fatal("旧决策未暂停", stop, why)
			}
			p = p.advance(paceSample{At: tc.at, P99: tc.p99})
			if !p.Paused || p.Parallel != 1 || p.Delay != cfg.MaxUS || p.Clean != tc.clean {
				t.Fatal("采集恢复后过早恢复 slot 迁移", p)
			}
			for i := tc.clean + 1; i <= 3; i++ {
				p = p.advance(paceSample{At: p.Sample.At + 5, P99: 100})
				if p.Paused != (i < 3) {
					t.Fatal("应在连续三轮正常后恢复", i, p)
				}
			}
			if p.Parallel != 2 || p.Delay != cfg.MaxUS/2 {
				t.Fatal("恢复时应从最低速逐步提速", p)
			}
		})
	}
}

func TestPaceMeasurements(t *testing.T) {
	cfg := defaultPace()
	cfg.Mode = "adaptive"
	cfg.MinSamples = 10
	p := &paceState{Config: cfg}
	r := &proxy.LatencySnapshot{LatencyPolicy: proxy.LatencyPolicy{SampleEvery: 2}, WindowStart: 100, WindowEnd: 120, Active: true, Data: proxy.NewLatencyData()}
	h := &proxy.LatencyHistogram{}
	r.Data.Stages["total"] = h
	for range 10 {
		h.Observe(100)
	}
	r.Data.Outcomes["backend_io"] = 1
	r.Data.Outcomes["rate_limited"] = 5
	rows := map[string]*proxy.LatencySnapshot{"p": r}
	x := measurePace(121, p, rows)
	if x.P99 != 100 || x.ErrorPercent != 10 || x.Coverage != 1 || x.Issue != "" {
		t.Fatal(x)
	}
	r.Dropped = 1
	if a := measurePace(122, p, rows); a.Issue != "dropped" {
		t.Fatal(a)
	}
	if a := measurePace(132, p, rows); a.Issue != "coverage" {
		t.Fatal(a)
	}
	r.Dropped = 0
	h.Samples--
	if a := measurePace(123, p, rows); a.Issue != "samples" {
		t.Fatal(a)
	}
}

func TestPaceAPIRestartAndRollback(t *testing.T) {
	state := modelstest.NewState()
	s := openTopomOn(t, state.NewClient())
	api := newApiClient(s)
	put := api.encodeURL("/api/topom/slots/migration-pace/%s", api.xauth)
	raw := json.RawMessage(`{"expected_revision":0,"config":{"mode":"fixed","parallel":3,"min_us":999,"max_us":1000}}`)
	var v paceView
	v.paceState = &paceState{}
	if e := rpc.ApiPutJson(put, raw, &v); e != nil || v.Revision != 1 || v.EffectiveDelay != 999 || v.EffectiveParallel != 3 {
		t.Fatal(v, e)
	}
	if rpc.ApiPutJson(put, raw, nil) == nil {
		t.Fatal("stale update")
	}
	s.SetSlotActionInterval(4000)
	if s.paceInterval() != 4000 || s.GetSlotActionInterval() != 4000 {
		t.Fatal("overrode manual interval")
	}
	if e := s.Close(); e != nil {
		t.Fatal(e)
	}
	next := openTopomOn(t, state.NewClient())
	if next.paceInterval() != 999 {
		t.Fatal("missing persistent configuration")
	}
	api = newApiClient(next)
	if e := rpc.ApiPutJson(api.encodeURL("/api/topom/slots/migration-pace/%s", api.xauth), json.RawMessage(`{"expected_revision":1,"rollback":0}`), nil); e != nil {
		t.Fatal(e)
	}
	if e := rpc.ApiGetJson(api.encodeURL("/api/topom/monitor/migration-pace/%s", api.xauth), &v); e != nil || v.Config.Mode != "off" || v.Revision != 2 || len(v.History) != 2 {
		t.Fatal(v, e)
	}
}

func TestPaceBatchPauseResume(t *testing.T) {
	serverAdmission.reset()
	s := openTopom(t)
	defer s.Close()
	src := newAdmissionFakeServer(t, "valkey", "run-src")
	defer src.Close()
	dst := newAdmissionFakeServer(t, "valkey", "run-dst")
	defer dst.Close()
	var remaining atomic.Int64
	remaining.Store(1 << 20)
	batchRemaining(src, &remaining)
	done := migratingSlot(t, s, src, dst)()
	waitBatches(t, src, 3, 5*time.Second, "before pause")
	cfg := defaultPace()
	cfg.Mode = "adaptive"
	if e := s.updatePace(0, &cfg, nil); e != nil {
		t.Fatal(e)
	}
	s.refreshPace()
	if !s.autoPaused() || s.GetSlotActionDisabled() || s.currentPace().EffectiveReason != "coverage" {
		t.Fatal(s.currentPace())
	}
	time.Sleep(100 * time.Millisecond)
	n := src.batchRPCs.Load()
	time.Sleep(120 * time.Millisecond)
	if src.batchRPCs.Load() != n {
		t.Fatal("continued while paused")
	}
	remaining.Store(1)
	cfg.Mode = "off"
	if e := s.updatePace(1, &cfg, nil); e != nil {
		t.Fatal(e)
	}
	if e := waitDone(t, done, 4*time.Second); e != nil {
		t.Fatal(e)
	}
}

func TestBalanceEffect(t *testing.T) {
	s := openTopom(t)
	defer s.Close()
	snap, _ := balanceFixture(time.Now())
	v := &balancePreview{Plan: &balance.Result{Options: balance.Options{Mode: balance.Capacity}, Groups: []balance.Group{{ID: 1}, {ID: 2}}, Moves: []balance.Step{{Slot: balance.Slot{ID: 0, From: 1}, To: 2}}}}
	s.trackBalance(v, snap)
	s.topo.Store(snap)
	snap.slots[0].Action.State = models.ActionPending
	snap.slots[0].Action.TargetId = 2
	if x, _ := s.balanceEffect(); x.Status != "moving" {
		t.Fatal(x)
	}
	snap.slots[0] = &models.SlotMapping{Id: 0, GroupId: 2}
	x, e := s.balanceEffect()
	if e != nil || x.Completed != 1 || x.Groups[0].Current.Slots != 699 || x.Status != "stats" {
		t.Fatal(x, e)
	}
	snap.slots[1].GroupId = 2
	if x, _ := s.balanceEffect(); x.Status != "changed" {
		t.Fatal(x)
	}
}
