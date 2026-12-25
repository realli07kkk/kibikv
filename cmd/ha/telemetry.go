package main

import (
	"time"

	"github.com/realli07kkk/kibikv/pkg/telemetry"
	"github.com/realli07kkk/kibikv/pkg/topom"
	"go.opentelemetry.io/otel/attribute"
)

// 单个 HA 轮询协程拥有 pending。只在再次探测确认后记一次，成员变化或恢复时丢弃旧起点。
type haTiming struct {
	pending   map[int]suspicion
	detection telemetry.Durations
	selection [2]telemetry.Durations
}
type suspicion struct {
	master    string
	since     time.Time
	confirmed bool
}

func (h *haTiming) suspect(hc *HealthyChecker, now time.Time) {
	next := make(map[int]suspicion)
	for _, g := range hc.groups {
		if g.Promoting != "" || g.Maintenance || g.Syncing || g.Sentinel || !hc.masterFaulty(g) {
			continue
		}
		v := h.pending[g.Id]
		if v.master != g.Servers[0] {
			v = suspicion{master: g.Servers[0], since: now}
		}
		next[g.Id] = v
	}
	h.pending = next
}

func (h *haTiming) confirm(gid int, master *topom.ServerHealth, now time.Time) bool {
	v, ok := h.pending[gid]
	if !ok || master == nil || master.Missing || master.CommandError {
		return false
	}
	if !master.Timeout && master.Error == "" {
		delete(h.pending, gid)
		return false
	}
	if !v.confirmed {
		h.detection.Observe(now.Sub(v.since))
		v.confirmed = true
		h.pending[gid] = v
	}
	return true
}

func (h *haTiming) collect(m *telemetry.Snapshot) {
	source := attribute.String("source", "ha")
	m.Durations("kibikv_ha_failure_detection_duration_seconds", &h.detection, source)
	for i := range h.selection {
		m.Durations("kibikv_ha_election_duration_seconds", &h.selection[i], source, attribute.Bool("success", i == 0))
	}
}
