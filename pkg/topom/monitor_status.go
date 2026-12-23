package topom

import (
	"time"

	"github.com/realli07kkk/kibikv/pkg/alert"
	"github.com/realli07kkk/kibikv/pkg/monitor"
	"github.com/realli07kkk/kibikv/pkg/telemetry"
)

// MonitorStatus 复用只读诊断权限。只汇总已发布的数据，绝不代用户向下游发测试消息。
type MonitorStatus struct {
	Period       int64                             `json:"period_seconds"`
	History      bool                              `json:"history"`
	StorageError bool                              `json:"storage_error"`
	Alerts       alert.Summary                     `json:"alerts"`
	Signals      map[string]telemetry.ExportStatus `json:"signals,omitempty"`
	Features     map[string]bool                   `json:"features"`
	Metrics      map[string]float64                `json:"metrics,omitempty"`
	Events       map[string]int                    `json:"events,omitempty"`
}

func (s *Topom) monitorStatus() MonitorStatus {
	c := s.config
	out := MonitorStatus{
		History: c.HistoryEnabled, StorageError: s.history.degraded.Load(),
		Signals: s.otel.ExportStatus(),
		Features: map[string]bool{
			"audit": c.AuditEnabled, "backup": c.BackupEnabled, "tasks": c.TasksEnabled, "pitr": c.PitrEnabled,
			"migration": c.DataMigrationEnabled, "planned_failover": c.PlannedFailoverEnabled,
		},
	}
	if c.HistoryEnabled || c.AlertsEnabled || s.otel.MetricsEnabled() {
		out.Period = int64(s.monitorPeriod() / time.Second)
	}
	out.Alerts.Status = "disabled"
	if c.AlertsEnabled {
		out.Alerts.Status = "unavailable"
		if a := s.alerts.Load(); a != nil {
			out.Alerts = a.Summary()
		}
	}
	return out
}

// 仅收录与拓扑、时效匹配的本地扩展帧。资源标识、事件详情、业务样本不得进入脱敏摘要。
func (s *MonitorStatus) addFrame(f *monitor.Frame) {
	s.Metrics = map[string]float64{}
	row := f.Values[clusterResource]
	for _, key := range []string{"monitor_coverage", "proxies_online", "primaries_online", "replicas_down", "qps", "connections", "error_percent", "memory_percent", "lag_bytes", "slots_migrating", "backup_missing", "backup_stale", "backup_unavailable"} {
		if n, ok := row[key]; ok {
			s.Metrics[key] = n
		}
	}
	s.Events = map[string]int{}
	for _, evt := range f.Events {
		switch evt.Kind {
		case "offline", "recovered", "primary", "restart", "replication", "acl", "qps_limit", "policy", "slot_queue", "migration", "task_result", "task_failed", "backup_done", "backup_failed", "persistence_done", "persistence_failed":
			s.Events[evt.Kind]++
		}
	}
}
