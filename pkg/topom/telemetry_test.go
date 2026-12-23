package topom

import (
	"net/http"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/internal/oteltest"
	"github.com/realli07kkk/kibikv/pkg/models"
)

func TestOTelReplicationActions(t *testing.T) {
	recv := oteltest.Start(t)
	s := openTopom(t)
	defer s.Close()
	g := statsTestGroup(1, "private-a:6379", "private-b:6379", "private-c:6379", "private-d:6379")
	g.Servers[0].Action.State = "synced"
	g.Servers[1].Action.State = models.ActionSyncing
	g.Servers[2].Action.State = "synced_failed"
	g.Servers[3].Action.State = models.ActionSyncing
	contextCreateGroup(t, s, g)
	if _, err := s.readTopoSnapshot(); err != nil {
		t.Fatal(err)
	}
	s.Close()
	recv.Close()
	points := recv.Metrics["kibikv_dashboard_replication_actions"].GetGauge().GetDataPoints()
	want := map[string]float64{models.ActionPending: 0, models.ActionSyncing: 2, "synced_failed": 1}
	for _, point := range points {
		for _, attr := range point.Attributes {
			if attr.Key == "state" {
				state := attr.Value.GetStringValue()
				if expected, ok := want[state]; !ok || point.GetAsDouble() != expected {
					t.Fatalf("复制动作数量不符 state=%q value=%v", state, point.GetAsDouble())
				}
				delete(want, state)
			}
		}
	}
	if len(want) != 0 || len(points) != 3 || recv.Contains("private-") {
		t.Fatalf("复制状态缺测或标签异常 missing=%v points=%d", want, len(points))
	}
}

func TestOTelDashboardIndependent(t *testing.T) {
	recv := oteltest.Start(t)
	t.Setenv("OTEL_METRIC_EXPORT_INTERVAL", "1000")
	s := openTopom(t)
	defer s.Close()
	s.captureHistory(time.Now())
	s.recordEvent("backup_failed", "private-resource", "private-reason")
	x := s.history.export.Load()
	if x == nil || x.period != 5*time.Second || s.history.latest.Load() != nil || s.history.store.Load() != nil || s.alerts.Load() != nil {
		t.Fatal("OTel must not enable local history, alerts or Prometheus")
	}
	c := newApiClient(s)
	res, err := http.Get(c.encodeURL("/api/topom/monitor/metrics/%s", c.xauth))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 503 {
		t.Fatal(res.StatusCode)
	}
	s.Close()
	recv.Close()
	if recv.Metrics["kibikv_monitor_slots_unassigned"] == nil || recv.Metrics["kibikv_monitor_groups"] == nil || recv.Logs["dashboard.event"] == nil || !recv.Contains("backup_failed") {
		t.Fatal("missing dashboard signals")
	}
	if recv.Contains("private-") || recv.Contains(config.ProductAuth) || recv.Contains(c.xauth) {
		t.Fatal("sensitive attributes")
	}
}

func TestOTelDashboardShared(t *testing.T) {
	recv := oteltest.Start(t)
	cfg := *config
	cfg.HistoryEnabled = true
	cfg.HistoryDirectory = t.TempDir()
	s, err := New(newDiskClient(t), &cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.Start(false); err != nil {
		t.Fatal(err)
	}
	s.captureHistory(time.Now().Add(-4 * cfg.HistoryPeriod.Duration()))
	x := s.history.export.Load()
	if x == nil || x.frame != s.history.latest.Load() || x.period != cfg.HistoryPeriod.Duration() {
		t.Fatal("frame not shared")
	}
	s.Close()
	recv.Close()
	fresh := recv.Metrics["kibikv_monitor_fresh"].GetGauge()
	if len(fresh.GetDataPoints()) != 1 || fresh.DataPoints[0].GetAsDouble() != 0 || recv.Metrics["kibikv_monitor_groups"] != nil {
		t.Fatal("stale frame exported")
	}
}

func TestOTelAlertCounters(t *testing.T) {
	recv := oteltest.Start(t)
	cfg := *config
	cfg.AlertsEnabled = true
	cfg.AlertDirectory = t.TempDir()
	s, err := New(newDiskClient(t), &cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.Start(false); err != nil {
		t.Fatal(err)
	}
	s.captureHistory(time.Now())
	v, err := s.healthReport(time.Now())
	if err != nil || v.Monitor.Alerts.Status != "ready" || v.Monitor.Alerts.EvaluatedAt == 0 || len(v.Monitor.Signals) != 3 {
		t.Fatal(v.Monitor, err)
	}
	s.Close()
	recv.Close()
	for _, name := range []string{"kibikv_alert_delivery_failures_total", "kibikv_alert_queue_depth", "kibikv_alert_queue_dropped_total"} {
		if recv.Metrics[name] == nil {
			t.Fatal(name)
		}
	}
}
