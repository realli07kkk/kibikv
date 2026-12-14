package topom

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/realli07kkk/kibikv/pkg/monitor"
)

func (s *Topom) healthReport(now time.Time) (HealthReport, error) {
	snap, e := s.readTopoSnapshot()
	if e != nil {
		return HealthReport{}, e
	}
	st := s.readStatsView()
	b := reportBuilder{rows: make(map[string][]HealthFinding)}
	b.Product = s.config.ProductName
	b.At = now.Unix()
	b.Topology = topologyDigest(snap)
	b.Totals = map[string]int{"critical": 0, "warning": 0, "unknown": 0, "notice": 0}
	b.Coverage.FreshSeconds = int64(max(3*s.statsRefreshPeriod(), 10*time.Second).Seconds())
	b.proxies(snap, st)
	b.groups(snap, st)
	b.slotInspection(s.slotWarnings.Load())
	if v := s.currentACLInspection(b.Topology, snap.acl.Revision, b.At); v != nil {
		if v.Distinct > 1 {
			b.add("notice", "安全", "acl_digest", "Dashboard", "节点 ACL 摘要不一致", "全量摘要包含手工账号，请分别核对托管对象。")
		}
		for _, n := range v.Nodes {
			if n.Drift {
				b.add("critical", "安全", "acl_drift", n.Address, "托管 ACL 与已发布版本不同", "在访问控制中重新巡检并核对角色、账号和节点后修复。")
			} else if n.Status != "ok" && n.Status != "unmanaged" {
				b.add("unknown", "安全", "acl_unverified", n.Address, "未能确认托管 ACL", "检查节点权限、角色与已保存的发布基线。")
			}
		}
	}
	if s.model != nil {
		b.certificate("Dashboard", s.model.TLS)
	}
	if n := s.pendingSlotCount.Load(); n > 0 {
		b.add("critical", "变更", "pending_dispatch", "Dashboard", fmt.Sprintf("有 %d 个待同步槽", n), "先检查各 Proxy 路由同步与重试状态，避免追加同槽操作。")
	}
	if s.GetSlotActionDisabled() && b.Coverage.Pending > 0 {
		b.add("notice", "变更", "paused_queue", "Dashboard", "迁槽执行已暂停，队列仍有任务", "核对维护窗口和暂停原因后决定是否恢复。")
	}
	if snap.aclPending {
		b.add("warning", "安全", "pending_acl", "Dashboard", "ACL 变更仍待同步", "核对管理页面的后端同步进度和失败节点。")
	}
	if a := s.audit.Status(); a.StorageError || a.Dropped > 0 || a.Failures > 0 {
		b.add("warning", "安全", "audit_gap", "Dashboard", fmt.Sprintf("本次启动后审计丢弃 %d 条、存储失败 %d 次", a.Dropped, a.Failures), "核对审计目录空间、写入失败记录和队列积压，标记可能缺失的时间段。")
	}
	if s.config.AlertsEnabled {
		if a := s.alerts.Load(); a != nil {
			v := a.View()
			var fired, gaps int
			for _, incident := range v.Active {
				if incident.Fired > 0 {
					fired++
					if incident.Missing {
						gaps++
					}
				}
			}
			if fired > 0 {
				b.add("warning", "告警", "open_alerts", "集群", fmt.Sprintf("未恢复告警 %d 条，其中 %d 条缺少新样本", fired, gaps), "查看告警历史中的资源、持续时间和最后一次采集结果。")
			}
			if v.Status != "ready" {
				b.add("warning", "告警", "alert_store", "Dashboard", "告警状态持久化异常", "检查告警目录权限和磁盘空间。")
			}
		} else {
			b.add("unknown", "告警", "alerts_unavailable", "Dashboard", "告警已配置但尚未就绪", "检查 Dashboard 启动日志和告警存储。")
		}
	}
	if s.history.degraded.Load() {
		b.add("warning", "采集", "history_degraded", "Dashboard", "近期历史快照保存失败", "检查历史目录和磁盘配额。")
	}
	b.snapshot(snap, s.history.latest.Load(), s.config.HistoryEnabled || s.config.AlertsEnabled, max(3*s.config.HistoryPeriod.Duration(), 15*time.Second))
	return b.finish(), nil
}

func (b *reportBuilder) snapshot(snap *topoSnapshot, f *monitor.Frame, enabled bool, maxAge time.Duration) {
	switch {
	case !enabled:
		b.Coverage.SnapshotState = "disabled"
		return
	case f == nil:
		b.Coverage.SnapshotState = "missing"
		b.add("unknown", "采集", "no_snapshot", "Dashboard", "尚无扩展指标快照", "等待下一次监控采集后重新生成报告。")
		return
	}
	b.Coverage.SnapshotAt = f.At
	if f.At > b.At+1 || b.At-f.At > int64(maxAge.Seconds()) {
		b.Coverage.SnapshotState = "stale"
		b.add("unknown", "采集", "old_snapshot", "Dashboard", "监控快照超出新鲜度上限", "核对历史采集周期和最近一次成功的采样时间。")
		return
	}
	if f.Topology == "" || f.Topology != b.Topology {
		b.Coverage.SnapshotState = "changed"
		b.add("unknown", "采集", "snapshot_changed", "集群", "快照与当前拓扑不一致", "等待新拓扑的完整采样后再比较负载。")
		return
	}
	b.Coverage.SnapshotState = "ready"
	if f.Dropped > 0 {
		b.add("unknown", "采集", "snapshot_truncated", "Dashboard", fmt.Sprintf("快照达到上限，跳过 %d 项", f.Dropped), "缩小排查范围并查看各节点的实时数据。")
	}
	m := f.Values[clusterResource]
	if m["monitor_coverage"] < float64(len(snap.proxy)) {
		b.add("unknown", "采集", "partial_monitor", "集群", fmt.Sprintf("扩展采样覆盖 %.0f / %d 台 Proxy", m["monitor_coverage"], len(snap.proxy)), "检查未响应节点的版本和管理链路，只解读已采集节点。")
	}
	for _, key := range slices.Sorted(maps.Keys(f.Values)) {
		row := f.Values[key]
		switch {
		case strings.HasPrefix(key, "proxy/"):
			if x := row["error_percent"]; x >= 1 && row["calls_per_second"] >= 1 {
				b.add("warning", "性能", "error_rate", key, fmt.Sprintf("最近增量错误率 %.2f%%，调用 %.1f 次/秒", x, row["calls_per_second"]), "结合错误码和慢请求区分权限、应用参数和后端故障。")
			}
			if x := row["cache_broadcast_failures_per_second"]; x > 0 {
				b.add("warning", "治理", "broadcast_failures", key, fmt.Sprintf("失效广播失败或丢弃 %.2f 次/秒", x), "核对目标节点、回调地址和队列，优先缩小缓存范围。")
			}
			if x := row["rate_reject_percent"]; x >= 1 {
				b.add("notice", "治理", "qps_rejections", key, fmt.Sprintf("请求限流拒绝比例 %.2f%%", x), "对照配额和客户端重试曲线，区分预期保护与容量不足。")
			}
			if row["audit_storage_error"] > 0 || row["audit_dropped_per_second"] > 0 {
				b.add("warning", "安全", "proxy_audit", key, "业务审计存储失败或有丢弃", "核实审计路径、磁盘余量和采集范围。")
			}
		case strings.HasPrefix(key, "server/"):
			if row["primary"] == 1 && row["evictions_per_second"] > 0 {
				b.add("warning", "容量", "evictions", key, fmt.Sprintf("近期主节点淘汰 %.2f 键/秒", row["evictions_per_second"]), "结合使用量、命中率和大对象分析，核实淘汰是否符合业务预期。")
			}
		case strings.HasPrefix(key, "migration/") && row["failed"] > 0:
			b.add("warning", "变更", "migration_failed", key, "最近快照显示迁移任务失败", "核对任务日志和目标端已有数据，评估重试前的校验范围。")
		}
	}
	if m["slot_data_stable"] != 1 || len(f.Diagnostics) == 0 {
		return
	}
	var ds []historyDiagnostic
	if json.Unmarshal(f.Diagnostics, &ds) != nil {
		return
	}
	// 每个热点只在原始节点、DB 和采样窗口内解释，绝不拼接不同采样率的排行。
	for _, d := range ds {
		if !d.Stable || d.CaptureID == "" || d.SampleEvery <= 0 || d.Seconds < 1 {
			continue
		}
		for _, k := range d.Keys {
			if k.Slot < 0 || k.Slot >= len(snap.slots) || snap.slots[k.Slot] == nil || snap.slots[k.Slot].GroupId == 0 || snap.slots[k.Slot].Action.State != "" {
				continue
			}
			if x, e := hex.DecodeString(k.ID); e != nil || len(x) != 16 {
				continue
			}
			code := trafficSuggestion(k)
			advice := ""
			switch code {
			case "large_request":
				advice = "核对批量写入大小，分批验证延迟和带宽变化。"
			case "large_reply":
				advice = "检查返回条数和分页。大响应不足以证明单键内存过大，可按候选做内存确认。"
			case "negative":
				advice = "核实缺失键、类型和重复查询，区分正常空值与穿透。"
			case "split_writes":
				advice = "检查单键写放大与原子性需求，评估业务侧分拆。"
			case "cache_candidate":
				advice = "核对热点持续性与读写一致性要求，允许短时旧读时再评估小范围缓存。"
			case "errors":
				advice = "按相同 DB 和时间窗口追踪错误码。"
			default:
				continue
			}
			if k.Visits() < 10 && k.MaxReply <= 64<<10 && k.MaxRequest <= 64<<10 {
				continue
			}
			target := fmt.Sprintf("Proxy %s · Group %d · 槽 %d · DB %d · %s", d.Address, snap.slots[k.Slot].GroupId, k.Slot, k.DB, k.ID[:12])
			evidence := fmt.Sprintf("%.1f 秒内采样 1/%d，读 %d 写 %d，最大请求 / 回复 %d / %d B", d.Seconds, d.SampleEvery, k.Reads, k.Writes, k.MaxRequest, k.MaxReply)
			b.add("notice", "热点", code, target, evidence, advice)
		}
	}
}
