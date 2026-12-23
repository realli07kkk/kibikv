package topom

import (
	"net/http"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/internal/oteltest"
)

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
