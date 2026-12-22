package main

import (
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/internal/oteltest"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/telemetry"
	"github.com/realli07kkk/kibikv/pkg/topom"
)

func TestOTelHACandidateSelection(t *testing.T) {
	recv := oteltest.Start(t)
	const primary, replica = "127.0.0.1:7000", "127.0.0.1:7001"
	stats := &topom.Stats{}
	stats.Group.Models = []*models.Group{haGroup(1, primary, replica)}
	stats.Group.Stats = map[string]*topom.RedisStats{primary: haTimeoutStats, replica: haSlaveStats(primary, "up", "0")}
	d := newFakeDashboard(t, stats)
	var timing haTiming
	p, err := telemetry.Open("ha", "", timing.collect)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	client := d.client(t)
	for _, lag := range []int64{100, 3} {
		d.setProbe(&topom.Health{Proxy: map[string]bool{}, Servers: map[string]*topom.ServerHealth{
			primary: {Timeout: true},
			replica: {Role: "slave", MasterAddr: primary, MasterLinkStatus: "down", MasterLinkDownSinceSeconds: lag},
		}})
		hc := newHealthyChecker(client)
		hc.otel, hc.timing = p, &timing
		hc.Maintains(client, 50)
	}
	p.Close()
	recv.Close()
	_, _, promoted, _ := d.summary()
	if len(promoted) != 1 || recv.HistogramCount("kibikv_ha_failure_detection_duration_seconds") != 1 {
		t.Fatal("expected a single confirmation and promotion", promoted)
	}
	h := recv.Metrics["kibikv_ha_election_duration_seconds"].GetHistogram()
	if len(h.GetDataPoints()) != 2 || h.DataPoints[0].Count != 1 || h.DataPoints[1].Count != 1 {
		t.Fatal("expected one unsuccessful and one successful selection", h)
	}
}

func TestOTelHAConfirmation(t *testing.T) {
	recv := oteltest.Start(t)
	var metrics haTiming
	p, err := telemetry.Open("ha", "", metrics.collect)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	hc := &HealthyChecker{groups: []*topom.GroupHealth{{Id: 1, Servers: []string{"a", "b"}}}, sstatus: map[string]int{"a": CodeTimeout}}
	now := time.Now()
	hc0 := &topom.ServerHealth{Probe: true, Timeout: true}
	metrics.suspect(hc, now)
	if metrics.confirm(1, &topom.ServerHealth{Missing: true}, now) {
		t.Fatal("missing is not confirmation")
	}
	metrics.suspect(hc, now.Add(time.Second))
	if !metrics.confirm(1, hc0, now.Add(2*time.Second)) {
		t.Fatal("missing detection")
	}
	metrics.suspect(hc, now.Add(3*time.Second))
	metrics.confirm(1, hc0, now.Add(4*time.Second))
	hc.sstatus["a"] = CodeSyncReady
	metrics.suspect(hc, now.Add(5*time.Second))
	if len(metrics.pending) != 0 {
		t.Fatal("stale event")
	}
	p.Close()
	recv.Close()
	h := recv.Metrics["kibikv_ha_failure_detection_duration_seconds"].GetHistogram()
	if len(h.GetDataPoints()) != 1 || h.DataPoints[0].Count != 1 || h.DataPoints[0].GetSum() != 2 {
		t.Fatal(h)
	}
}
