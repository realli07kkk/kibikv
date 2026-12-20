// Package alert 用现有监控帧评估阈值与运维事件，不访问业务节点。
package alert

import (
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/realli07kkk/kibikv/internal/identifier"
)

const (
	maxRules   = 128
	maxActive  = 512
	maxRecords = 512
)

var nameRE = identifier.MustCompile(1, 64, "[a-zA-Z0-9][a-zA-Z0-9_.-]*")
var metricRE = identifier.MustCompile(1, 96, "[a-z][a-z0-9_]*")
var scopes = []string{"cluster", "proxy", "server", "group", "slot", "command", "rule", "error", "migration"}
var events = []string{"offline", "recovered", "primary", "restart", "replication", "acl", "qps_limit", "policy", "slot_queue", "migration", "cache", "disconnect", "diagnostics", "auth_unlock", "task_result", "task_failed", "smart_balance", "migration_pace", "migration_reconnect", "migration_check", "backup_failed", "backup_done", "persistence_done", "persistence_failed"}

type Rule struct {
	ID        string   `json:"id"`
	Severity  string   `json:"severity"`
	Scope     string   `json:"scope,omitempty"`
	Resource  string   `json:"resource,omitempty"`
	Metric    string   `json:"metric,omitempty"`
	Op        string   `json:"op,omitempty"`
	Threshold float64  `json:"threshold"`
	For       int64    `json:"for_seconds"`
	Repeat    int64    `json:"repeat_seconds"`
	Event     string   `json:"event,omitempty"`
	InhibitBy string   `json:"inhibit_by,omitempty"`
	Disabled  bool     `json:"disabled,omitempty"`
	Channels  []string `json:"channels,omitempty"`
}

func templates() []Rule {
	return []Rule{
		{ID: "memory", Severity: "warning", Scope: "group", Metric: "memory_percent", Op: "ge", Threshold: 85, For: 120, Repeat: 1800},
		{ID: "proxy-down", Severity: "critical", Scope: "proxy", Metric: "online", Op: "eq", For: 30, Repeat: 300},
		{ID: "server-down", Severity: "critical", Scope: "server", Metric: "online", Op: "eq", For: 30, Repeat: 300},
		{ID: "lag", Severity: "warning", Scope: "group", Metric: "lag_bytes", Op: "gt", Threshold: 16 << 20, For: 60, Repeat: 900},
		{ID: "errors", Severity: "critical", Scope: "cluster", Metric: "error_percent", Op: "gt", Threshold: 1, For: 60, Repeat: 600},
		{ID: "latency", Severity: "warning", Scope: "proxy", Metric: "p99_us", Op: "gt", Threshold: 10000, For: 60},
		{ID: "migration-failed", Severity: "critical", Scope: "migration", Metric: "failed", Op: "eq", Threshold: 1},
		{ID: "primary-changed", Severity: "info", Event: "primary"},
		{ID: "audit-storage", Severity: "critical", Scope: "proxy", Metric: "audit_storage_error", Op: "eq", Threshold: 1, Repeat: 300},
		{ID: "audit-drops", Severity: "critical", Scope: "proxy", Metric: "audit_dropped_per_second", Op: "gt", Repeat: 300},
		{ID: "audit-queue", Severity: "warning", Scope: "proxy", Metric: "audit_queue_percent", Op: "ge", Threshold: 80, For: 30, Repeat: 600},
		{ID: "task-failed", Severity: "warning", Event: "task_failed"},
		{ID: "task-finished", Severity: "info", Event: "task_result"},
		{ID: "backup-missing", Severity: "critical", Scope: "cluster", Metric: "backup_missing", Op: "gt", For: 60, Repeat: 1800},
		{ID: "backup-stale", Severity: "warning", Scope: "cluster", Metric: "backup_stale", Op: "gt", For: 60, Repeat: 1800},
		{ID: "backup-unavailable", Severity: "critical", Scope: "cluster", Metric: "backup_unavailable", Op: "gt", For: 60, Repeat: 1800},
		{ID: "backup-failed", Severity: "critical", Event: "backup_failed"},
		{ID: "migration-lag", Severity: "warning", Scope: "migration", Metric: "lag_bytes", Op: "gt", Threshold: 16 << 20, For: 60, Repeat: 900},
		{ID: "migration-stale", Severity: "critical", Scope: "migration", Metric: "stale", Op: "eq", Threshold: 1, For: 30, Repeat: 300},
		{ID: "migration-reconnect", Severity: "warning", Event: "migration_reconnect"},
		{ID: "migration-check", Severity: "warning", Event: "migration_check"},
		{ID: "acl-drift", Severity: "critical", Scope: "server", Metric: "acl_managed_drift", Op: "eq", Threshold: 1, Repeat: 900},
		{ID: "rdb-save", Severity: "critical", Scope: "server", Metric: "rdb_save_failed", Op: "eq", Threshold: 1, For: 0, Repeat: 900},
		{ID: "aof-write", Severity: "critical", Scope: "server", Metric: "aof_write_failed", Op: "eq", Threshold: 1, For: 0, Repeat: 900},
		{ID: "aof-rewrite", Severity: "critical", Scope: "server", Metric: "aof_rewrite_failed", Op: "eq", Threshold: 1, For: 0, Repeat: 900},
		{ID: "aof-duration", Severity: "warning", Scope: "server", Metric: "aof_current_rewrite_time_sec", Op: "ge", Threshold: 600, For: 0, Repeat: 900},
		{ID: "rdb-duration", Severity: "warning", Scope: "server", Metric: "rdb_current_bgsave_time_sec", Op: "ge", Threshold: 600, For: 0, Repeat: 900},
		{ID: "fork-latency", Severity: "warning", Scope: "server", Metric: "latest_fork_usec", Op: "ge", Threshold: 100000, For: 0, Repeat: 900},
		{ID: "script-evictions", Severity: "warning", Scope: "server", Metric: "script_evictions_per_second", Op: "gt", Threshold: 0, For: 60, Repeat: 900},
		{ID: "priority-refused", Severity: "critical", Scope: "server", Metric: "priority_rejections_per_second", Op: "gt", Threshold: 0, For: 0, Repeat: 900},
		{ID: "persistence-failed", Severity: "critical", Event: "persistence_failed"},
		{ID: "fragmentation", Severity: "warning", Scope: "server", Metric: "mem_fragmentation_ratio", Op: "ge", Threshold: 1.5, For: 300, Repeat: 900},
	}
}
func (r Rule) matches(v float64) bool {
	switch r.Op {
	case "gt":
		return v > r.Threshold
	case "ge":
		return v >= r.Threshold
	case "lt":
		return v < r.Threshold
	case "le":
		return v <= r.Threshold
	case "eq":
		return v == r.Threshold
	}
	return false
}
func validate(rules map[string]Rule) error {
	if len(rules) > maxRules {
		return fmt.Errorf("too many rules")
	}
	for key, r := range rules {
		if key != r.ID || !nameRE.MatchString(key) || !slices.Contains([]string{"critical", "warning", "info"}, r.Severity) || len(r.Resource) > 256 || strings.ContainsAny(r.Resource, "\r\n\x00") || len(r.Channels) > 8 {
			return fmt.Errorf("invalid rule identity, severity, resource or channel count")
		}
		if r.Event != "" {
			if !slices.Contains(events, r.Event) || r.For != 0 || r.Repeat != 0 || r.Op != "" || r.Metric != "" || r.Scope != "" || r.Threshold != 0 {
				return fmt.Errorf("event rule cannot have metric or duration")
			}
		} else if !slices.Contains(scopes, r.Scope) || !metricRE.MatchString(r.Metric) || !slices.Contains([]string{"gt", "ge", "lt", "le", "eq"}, r.Op) ||
			(r.Resource != "" && !strings.HasPrefix(r.Resource, r.Scope+"/")) || math.IsNaN(r.Threshold) || math.IsInf(r.Threshold, 0) || r.For < 0 || r.For > 86400 ||
			(r.Repeat != 0 && (r.Repeat < 60 || r.Repeat > 86400)) {
			return fmt.Errorf("invalid metric rule or duration")
		}
		for i, c := range r.Channels {
			if !nameRE.MatchString(c) || slices.Contains(r.Channels[:i], c) {
				return fmt.Errorf("unknown or duplicate alert channel")
			}
		}
		for parent, n := r.InhibitBy, 0; parent != ""; n++ {
			p, ok := rules[parent]
			if !ok || p.Event != "" || n >= len(rules) {
				return fmt.Errorf("invalid or cyclic inhibition")
			}
			parent = p.InhibitBy
		}
	}
	return nil
}
