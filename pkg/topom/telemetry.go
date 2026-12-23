package topom

import (
	stdcontext "context"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/monitor"
	"github.com/realli07kkk/kibikv/pkg/telemetry"
	"go.opentelemetry.io/otel/attribute"
)

type dashboardMetrics struct {
	rpc                                                                                        telemetry.Coordinator
	capture                                                                                    telemetry.Durations
	captureFailures, proxyProbeFailures, lockAcquireFailures, lockCheckFailures, lockConfirmed atomic.Int64
	failover                                                                                   failoverMetrics
}

type exportFrame struct {
	frame  *monitor.Frame
	period time.Duration
}

func (s *Topom) monitorPeriod() time.Duration {
	if s.config.HistoryEnabled || s.config.AlertsEnabled || !s.otel.MetricsEnabled() {
		return s.config.HistoryPeriod.Duration()
	}
	// 导出周期可以很短，扩展监控仍保留五秒的最小采集间隔。
	return max(5*time.Second, s.otel.Interval())
}

func (s *Topom) telemetryEvent(kind string) {
	if s.otel == nil {
		return
	}
	// 事件详情可能包含任务、账号、文件或外部错误，固定类别足以关联运维时间线。
	switch kind {
	case "acl", "auth_unlock", "smart_balance", "cache", "diagnostics", "parameters", "tls_reload",
		"migration_check", "disconnect", "functions", "task_result", "task_failed", "failover_lock",
		"failover_dispatch", "failover_finish", "slots", "migration_pace", "migration_reconnect", "policy", "backup", "backup_failed":
		s.otel.Event(stdcontext.Background(), "dashboard.event", strings.HasSuffix(kind, "_failed"), attribute.String("event", kind))
	}
}

// INFO 原始累计值复用速率字段表。当前连接汇总、队列、窗口值和比例不累加。
func cumulativeField(key string) bool {
	if _, ok := engineRates[key]; ok {
		return true
	}
	switch key {
	case "expired_total", "evicted_total", "audit_dropped_total", "ha_switches", "reconnect_attempts", "reconnects":
		return true
	}
	return false
}

// 只读已发布的拓扑，不在采集线程获取调度锁。补写期间仍以持久化的状态为准。
func (s *Topom) collectReplicationActions(m *telemetry.Snapshot) {
	snap := s.topo.Load()
	if snap == nil {
		return
	}
	var pending, syncing, failed int
	for _, group := range snap.group {
		for _, server := range group.Servers {
			switch server.Action.State {
			case models.ActionPending:
				pending++
			case models.ActionSyncing:
				syncing++
			case "synced_failed":
				failed++
			}
		}
	}
	const metric = "kibikv_dashboard_replication_actions"
	m.Gauge(metric, float64(pending), attribute.String("state", models.ActionPending))
	m.Gauge(metric, float64(syncing), attribute.String("state", models.ActionSyncing))
	m.Gauge(metric, float64(failed), attribute.String("state", "synced_failed"))
}

func (s *Topom) collectTelemetry(m *telemetry.Snapshot) {
	d := &s.observations
	m.Gauge("kibikv_coordinator_lock_held", float64(d.lockConfirmed.Load()))
	m.Counter("kibikv_coordinator_lock_acquire_failures_total", d.lockAcquireFailures.Load())
	m.Counter("kibikv_coordinator_lock_check_failures_total", d.lockCheckFailures.Load())
	m.Durations("kibikv_monitor_collect_duration_seconds", &d.capture)
	m.Counter("kibikv_monitor_collect_failures_total", d.captureFailures.Load())
	m.Counter("kibikv_monitor_proxy_probe_failures_total", d.proxyProbeFailures.Load())
	if a := s.alerts.Load(); a != nil {
		queued, failed, dropped := a.NotificationStats()
		m.Gauge("kibikv_alert_queue_depth", float64(queued))
		m.Counter("kibikv_alert_delivery_failures_total", failed)
		m.Counter("kibikv_alert_queue_dropped_total", dropped)
	}
	d.failover.collect(m)
	s.ha.probe.Collect(m)
	if _, ok := s.store.Client().(telemetry.RPCObserver); ok {
		d.rpc.Collect(m)
	}
	m.Gauge("kibikv_dashboard_pending_slots", float64(s.pendingSlotCount.Load()))
	s.collectReplicationActions(m)
	m.Counter("kibikv_dashboard_deferred_probes_total", int64(s.stats.deferredProbes.Load()))
	m.Counter("kibikv_dashboard_skipped_probes_total", int64(s.stats.skippedProbes.Load()))
	if reporter, ok := s.store.Client().(models.CoordinatorReporter); ok {
		if r := reporter.CoordinatorStats(); r != nil {
			m.Counter("kibikv_coordinator_rpc_total", int64(r.Requests))
			m.Counter("kibikv_coordinator_duration_microseconds_total", int64(r.DurationUS))
			m.Counter("kibikv_coordinator_timeouts_total", int64(r.Timeouts))
			m.Counter("kibikv_coordinator_rejected_total", int64(r.Rejected))
			m.Counter("kibikv_coordinator_unknown_writes_total", int64(r.UnknownWrites))
			m.Counter("kibikv_coordinator_confirmed_writes_total", int64(r.ConfirmedWrites))
		}
	}
	current := s.history.export.Load()
	if current == nil {
		m.Gauge("kibikv_monitor_fresh", 0)
		return
	}
	f := current.frame
	age := time.Since(time.Unix(f.At, 0))
	m.Gauge("kibikv_monitor_age_seconds", age.Seconds())
	if age < 0 || age > 3*current.period {
		m.Gauge("kibikv_monitor_fresh", 0)
		return
	}
	m.Gauge("kibikv_monitor_fresh", 1)
	m.Gauge("kibikv_monitor_dropped", float64(f.Dropped))
	// 每轮只导出最新数值。先给集群和节点留出预算，再处理命令和 slot 等维度。
	keys := slices.Sorted(maps.Keys(f.Values))
	for _, scope := range []string{"cluster", "server", "proxy", "group", "command", "rule", "error", "migration", "slot"} {
		for _, id := range keys {
			name, ok := strings.CutPrefix(id, scope+"/")
			if !ok {
				continue
			}
			attrs := []attribute.KeyValue{attribute.String("scope", scope), attribute.String("resource", name)}
			row := f.Values[id]
			for _, key := range slices.Sorted(maps.Keys(row)) {
				if cumulativeField(key) {
					m.Counter("kibikv_monitor_"+key, int64(row[key]), attrs...)
				} else {
					m.Gauge("kibikv_monitor_"+key, row[key], attrs...)
				}
			}
		}
	}
}
