package main

import (
	"strconv"
	"sync/atomic"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/telemetry"
	"go.opentelemetry.io/otel/attribute"
)

// 对外只投影本版本支持的静态选项和已知阻断项。肯定的操作许可只由实际提交路径给出。
type featureStatus struct {
	Name      string `json:"name"`
	Stage     string `json:"stage"`
	Supported bool   `json:"supported"`
	Intent    string `json:"intent"`
	Check     string `json:"check"`
	Reason    string `json:"reason"`
	Message   string `json:"message"`
}

func (c *clusterElection) featureStatus(ready, writable, draining, compatible bool, checks []condition) []featureStatus {
	routes := false
	for _, x := range checks {
		if x.Type == "proxy_routes" {
			routes = x.Status == "true"
		}
	}
	var result []featureStatus
	for _, rule := range models.ManagedFeatures() {
		item := featureStatus{Name: rule.Name, Stage: rule.Stage, Supported: true}
		switch rule.Name {
		case "online_slot_moves":
			item.Intent = strconv.FormatBool(c.plan.OnlineSlotMoves)
		case "rebalance_masters":
			item.Intent = strconv.FormatBool(c.n.manifest.RebalanceMasters)
		case "shared_tasks":
			item.Intent = strconv.FormatBool(c.plan.Work.Enabled)
		case "failover_mode":
			item.Intent = c.plan.Failover.EffectiveMode()
		default:
			continue
		}
		switch {
		case item.Intent == rule.Default:
			item.Check, item.Reason, item.Message = "disabled", "disabled", "未启用。"
		case rule.Name == "failover_mode" && item.Intent == models.FailoverObserve:
			item.Check, item.Reason, item.Message = "observe", "observe", "仅观察，不自动提升副本。"
		case rule.Name == "rebalance_masters" && !compatible:
			item.Check, item.Reason, item.Message = "blocked", placementUnavailable, "请核对所有候选节点的版本、配置与探测结果。"
		case !ready || draining:
			item.Check, item.Reason, item.Message = "blocked", "leadership_uncertain", "请向 Master 核对接管及排空进度。"
		case rule.Name == "online_slot_moves" && (!writable || !routes):
			item.Check, item.Reason, item.Message = "blocked", "slot_move_preflight", "请核对受限资源和每个入口的路由。"
		default:
			item.Check, item.Reason, item.Message = "required", "preflight_required", "操作前须重新核对身份、版本和资源。"
		}
		result = append(result, item)
	}
	return result
}

// 计数只在实际拒绝时递增。观察页面没有副作用，能力未启用时保留原有 HTTP 行为。
type featureRejections struct {
	candidate, restarted, disabledMove, move, occupied, peer, task, conflict atomic.Int64
}

func (f *featureRejections) collect(s *telemetry.Snapshot, attrs []attribute.KeyValue) {
	for _, v := range []struct {
		reason string
		n      *atomic.Int64
	}{
		{placementUnavailable, &f.candidate}, {"candidate_restarted", &f.restarted}, {"slot_move_disabled", &f.disabledMove},
		{"slot_move_preflight", &f.move}, {"slot_target_not_empty", &f.occupied},
		{"slot_peer_unverified", &f.peer}, {"task_scope_blocked", &f.task}, {"task_conflict", &f.conflict},
	} {
		s.Counter("kibikv_core_feature_rejections_total", v.n.Load(), append(attrs, attribute.String("reason", v.reason))...)
	}
}

// 只在本任有新鲜入口样本时输出差额。缺测、无入口和全体停服都不能等价于差额为零。
func (t *tenure) collectRoutes(s *telemetry.Snapshot, attrs []attribute.KeyValue, now time.Time) {
	sample := t.checks.Load()
	if sample == nil || !sample.routesChecked || t.controller.current.Load() != t || sample.owner != t.view.Load().Term ||
		now.Sub(sample.observed) > 2*t.controller.plan.Interval() || t.ctx.Err() != nil || t.expired() != "" || !t.leaseOK.Load() || !t.kvOK.Load() {
		return
	}
	for _, x := range sample.checks {
		if x.Type == "proxy_routes" && x.Required > 0 && x.Confirmed <= x.Required && x.Reason != "routes_conflict" {
			s.Gauge("kibikv_core_proxy_routes_pending", float64(x.Required-x.Confirmed), attrs...)
		}
	}
}
