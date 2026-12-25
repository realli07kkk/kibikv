package topom

import (
	"sync/atomic"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/telemetry"
	"go.opentelemetry.io/otel/attribute"
)

// 累计量随本机集群实例，每次重新选主后重置健康样本和故障确认起点。备节点不上报巡检状态。
type FailoverMetrics struct {
	observed, blocked, submitted, completed atomic.Int64
	detection                               telemetry.Durations
	election, route                         [2]telemetry.Durations
}

type failoverSample struct {
	at                             time.Time
	proxies, alive, servers, ready int
}

func (c *FailoverController) sampleHealth(h *Health, now time.Time) {
	v := &failoverSample{at: now, proxies: len(h.Proxies), servers: len(h.Servers)}
	fresh := func(ns int64) bool {
		return ns > 0 && now.Sub(time.Unix(0, ns)) <= max(c.timing.Interval*2, 5*time.Second)
	}
	for _, p := range h.Proxies {
		if fresh(p.SampledAt) && h.Proxy[p.Token] {
			v.alive++
		}
	}
	for _, g := range h.Groups {
		for i, addr := range g.Servers {
			s := h.Servers[addr]
			if s == nil || !fresh(s.SampledAt) || s.Missing || s.Timeout || s.Error != "" || s.Loading || s.CommandError {
				continue
			}
			if i == 0 && s.Role == "master" || i > 0 && (s.Role == "slave" || s.Role == "replica") && !s.Syncing && s.MasterAddr == g.Servers[0] && s.MasterLinkStatus == "up" {
				v.ready++
			}
		}
	}
	c.sample.Store(v)
}

func (m *FailoverMetrics) Collect(s *telemetry.Snapshot, c *FailoverController, attrs []attribute.KeyValue) {
	val := func(v bool) float64 {
		if v {
			return 1
		}
		return 0
	}
	for _, x := range []struct {
		result string
		count  int64
	}{{"observe", m.observed.Load()}, {"blocked", m.blocked.Load()}, {"submitted", m.submitted.Load()}, {"completed", m.completed.Load()}} {
		s.Counter("kibikv_core_failover_decisions_total", x.count, append(attrs, attribute.String("result", x.result))...)
	}
	if c == nil {
		return
	}
	a := append(attrs, attribute.String("source", "core"))
	s.Durations("kibikv_ha_failure_detection_duration_seconds", &m.detection, a...)
	for i := range m.election {
		labels := append(a, attribute.Bool("success", i == 0))
		s.Durations("kibikv_ha_election_duration_seconds", &m.election[i], labels...)
		s.Durations("kibikv_ha_route_convergence_duration_seconds", &m.route[i], labels...)
	}
	status := c.Status()
	v := c.sample.Load()
	stale := v == nil || time.Since(v.at) > max(2*c.timing.Interval, 5*time.Second)
	s.Gauge("kibikv_core_failover_sample_stale", val(stale), attrs...)
	s.Gauge("kibikv_core_failover_fenced_pending", val(status != nil && (status.Phase == models.OldPrimaryFenced || status.Phase == models.PromotionPermitted || status.Phase == models.PromotionPossiblySubmitted || status.Blocked == "fence_result_unknown" || status.Blocked == "old_writer_unknown" || status.Blocked == "old_writer_unknown_freeze_pending")), attrs...)
	s.Gauge("kibikv_core_failover_drain_pending", val(status != nil && (status.Blocked == "drain_pending" || status.Blocked == "old_writer_unknown_freeze_pending")), attrs...)
	s.Gauge("kibikv_ha_health_available", val(!stale), attrs...)
	if v == nil {
		return
	}
	s.Gauge("kibikv_core_failover_sample_age_seconds", time.Since(v.at).Seconds(), attrs...)
	if stale {
		return
	}
	s.Gauge("kibikv_ha_proxies", float64(v.proxies), attrs...)
	s.Gauge("kibikv_ha_proxies_alive", float64(v.alive), attrs...)
	s.Gauge("kibikv_ha_servers", float64(v.servers), attrs...)
	s.Gauge("kibikv_ha_servers_ready", float64(v.ready), attrs...)
}
