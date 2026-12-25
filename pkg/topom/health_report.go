package topom

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/utils/tlsconfig"
)

const maxReportFindings = 128

type HealthFinding struct {
	Level    string `json:"level"`
	Area     string `json:"area"`
	Code     string `json:"code"`
	Resource string `json:"resource"`
	Evidence string `json:"evidence"`
	Advice   string `json:"advice"`
}

type ReportCoverage struct {
	Proxies        int    `json:"proxies"`
	ProxySamples   int    `json:"proxy_samples"`
	Groups         int    `json:"groups"`
	Servers        int    `json:"servers"`
	ServerSamples  int    `json:"server_samples"`
	PrimarySamples int    `json:"primary_samples"`
	Assigned       int    `json:"assigned"`
	Pending        int    `json:"pending"`
	Latency        int    `json:"latency"`
	FreshSeconds   int64  `json:"fresh_seconds"`
	SnapshotAt     int64  `json:"snapshot_at,omitempty"`
	SnapshotState  string `json:"snapshot_state"`
}

type HealthReport struct {
	Monitor  MonitorStatus   `json:"monitor"`
	Product  string          `json:"product"`
	At       int64           `json:"at"`
	Topology string          `json:"topology"`
	Level    string          `json:"level"`
	Coverage ReportCoverage  `json:"coverage"`
	Totals   map[string]int  `json:"totals"`
	Findings []HealthFinding `json:"findings"`
	Omitted  int             `json:"omitted"`
}

type reportBuilder struct {
	HealthReport
	rows map[string][]HealthFinding
}

// 先按严重度分桶，保证大量低优先级提示不会挤掉主库不可用等风险。
func (b *reportBuilder) add(level, area, code, target, detail, advice string) {
	b.Totals[level]++
	if len(b.rows[level]) < maxReportFindings {
		b.rows[level] = append(b.rows[level], HealthFinding{level, area, code, target, detail, advice})
	}
}
func (b *reportBuilder) finish() HealthReport {
	b.Level = "ok"
	b.Findings = []HealthFinding{}
	for _, level := range []string{"critical", "warning", "unknown", "notice"} {
		if b.Level == "ok" && level != "notice" && b.Totals[level] > 0 {
			b.Level = level
		}
		n := min(maxReportFindings-len(b.Findings), len(b.rows[level]))
		b.Findings = append(b.Findings, b.rows[level][:n]...)
		b.Omitted += b.Totals[level] - n
	}
	return b.HealthReport
}

func (b *reportBuilder) fresh(resource string, at int64) bool {
	if at > 0 && at <= b.At+1 && b.At-at <= b.Coverage.FreshSeconds {
		return true
	}
	evidence := "尚无周期样本"
	if at > 0 {
		evidence = fmt.Sprintf("样本距今 %d 秒，样本最长有效时间 %d 秒", b.At-at, b.Coverage.FreshSeconds)
	}
	b.add("unknown", "采集", "missing_sample", resource, evidence, "检查 Core 周期采集和主机时钟，重新采集后核对。")
	return false
}

func (b *reportBuilder) certificate(resource string, v *tlsconfig.Status) {
	if v == nil {
		return
	}
	left := v.ExpiresAt - b.At*1000
	if left > int64(30*24*time.Hour/time.Millisecond) {
		return
	}
	level := "warning"
	if left <= 0 {
		level = "critical"
	}
	b.add(level, "安全", "certificate", resource, "登记证书到期时间 "+time.UnixMilli(v.ExpiresAt).UTC().Format(time.RFC3339), "核实当前进程证书指纹，安排轮换并验证新连接。")
}
func (b *reportBuilder) proxies(snap *topoSnapshot, st *statsSnapshot) {
	b.Coverage.Proxies = len(snap.proxy)
	if len(snap.proxy) == 0 {
		b.add("critical", "可用性", "no_proxy", "集群", "没有已注册 Proxy", "检查接入地址，先恢复至少一个在线 Proxy。")
	}
	versions := map[string]proxy.PolicyVersion{}
	for k, h := range snap.policies {
		if h != nil && h.Revision > 0 {
			versions[k] = proxy.PolicyVersion{Revision: h.Revision, Digest: h.Digest()}
		}
	}
	kinds := slices.Sorted(maps.Keys(versions))
	for _, token := range slices.Sorted(maps.Keys(snap.proxy)) {
		p := snap.proxy[token]
		id := "Proxy " + p.ProxyAddr
		b.certificate(id, p.TLS)
		x := st.proxies[token]
		if p.ReinitRequired {
			b.add("warning", "治理", "pending_reinit", id, "需要完整重新初始化", "检查最近的路由下发结果，确认节点可用后重新初始化。")
		}
		if x == nil {
			b.fresh(id, 0)
			continue
		}
		if !b.fresh(id, x.UnixTime) {
			continue
		}
		if x.Error != nil || x.Timeout || x.Stats == nil {
			b.add("critical", "可用性", "proxy_unreachable", id, "管理端探测失败或超时", "核对进程、管理端口和网络，再从业务侧确认连接。")
			continue
		}
		b.Coverage.ProxySamples++
		v := x.Stats
		if !v.Online || v.Closed {
			b.add("critical", "可用性", "proxy_offline", id, "管理接口可达，转发未上线", "核对路由初始化和上线结果，恢复后再接入流量。")
			continue
		}
		if l := v.Ops.Latency; l != nil && l.Samples > 0 {
			b.Coverage.Latency++
			if l.Samples >= 100 && l.P99 >= 20000 {
				b.add("warning", "性能", "request_p99", id, fmt.Sprintf("采样 P99 为 %d µs，共 %d 条", l.P99, l.Samples), "从请求延迟页比较排队、后端往返和写回耗时，再核对同窗口慢请求。")
			}
		}
		if a := snap.acl; a != nil && a.Enabled {
			if v.ACLRevision == nil || v.ACLAuthEnabled == nil || !*v.ACLAuthEnabled || *v.ACLRevision != a.Revision {
				b.add("critical", "安全", "acl_drift", id, fmt.Sprintf("未确认生效的 ACL 目标版本 #%d", a.Revision), "核查该节点认证状态和版本，确认同步前限制其接入。")
			}
		}
		for _, kind := range kinds {
			if v.Policies[kind] != versions[kind] {
				b.add("warning", "治理", "policy_drift", id, fmt.Sprintf("%s 目标版本 #%d 未同步或内容不一致", kind, versions[kind].Revision), "核对节点版本与策略下发结果，必要时重新同步当前策略。")
			}
		}
		if q := snap.proxyQPSLimit; q != nil && q.Revision > 0 && (v.QPSLimit == nil || v.QPSLimit.Revision != q.Revision || v.QPSLimit.Limit != q.Limit) {
			b.add("warning", "治理", "qps_drift", id, fmt.Sprintf("QPS 目标 #%d 未确认", q.Revision), "核对各节点实际阈值，再决定是否重发。")
		}
		if u := v.CacheUsage; u != nil && u.Budget > 0 && float64(u.Resident)/float64(u.Budget) >= 0.9 {
			b.add("notice", "性能", "cache_pressure", id, fmt.Sprintf("缓存计费 %d / %d B", u.Resident, u.Budget), "核对驻留条目、命中收益及预算拒绝，再调整准入范围。")
		}
		if v.AutoCacheBlockedUntil > b.At*1000 {
			b.add("warning", "治理", "cache_paused", id, "自动缓存因失效广播问题暂停", "检查广播队列丢弃、回调地址、网络及失联节点。")
		}
	}
}
func (b *reportBuilder) groups(snap *topoSnapshot, st *statsSnapshot) {
	b.Coverage.Groups = len(snap.group)
	for _, m := range snap.slots {
		if m == nil {
			continue
		}
		if m.GroupId > 0 && snap.group[m.GroupId] != nil && len(snap.group[m.GroupId].Servers) > 0 {
			b.Coverage.Assigned++
		}
		if m.Action.State != "" {
			b.Coverage.Pending++
		}
	}
	if n := models.MaxSlotNum - b.Coverage.Assigned; n > 0 {
		b.add("critical", "可用性", "missing_slots", "集群", fmt.Sprintf("%d 个 slot 没有有效归属", n), "核对离线 slot 及空 Group，确认数据位置后修复映射。")
	}
	if n := b.Coverage.Pending; n > 0 {
		b.add("notice", "变更", "slot_queue", "集群", fmt.Sprintf("%d 个 slot 已有迁移任务", n), "检查队列进度和目标容量，避免叠加其他拓扑变更。")
	}
	for _, gid := range slices.Sorted(maps.Keys(snap.group)) {
		g := snap.group[gid]
		group := "Group " + strconv.Itoa(gid)
		if g.OutOfSync {
			b.add("warning", "变更", "group_drift", group, "路由同步未完成", "检查 Proxy 在线状态及下发失败详情，再同步 Group。")
		}
		if g.Promoting.State != "" || g.PitrJobID != "" {
			b.add("notice", "变更", "maintenance", group, "正在切换或恢复主库", "等待当前任务结束后重新诊断，期间谨慎判断复制状态。")
		}
		if len(g.Servers) == 0 {
			b.add("warning", "高可用", "empty_group", group, "尚未配置服务节点", "核对该组是否仍需要承载数据。")
			continue
		}
		if len(g.Servers) == 1 {
			b.add("warning", "高可用", "no_replica", group, "没有已登记副本", "核实可接受的恢复时间，评估跨故障域副本。")
		}
		primary := g.Servers[0].Addr
		if v := st.masters[gid]; v != "" && v != primary {
			b.add("critical", "高可用", "master_mismatch", group, "Sentinel 报告的主库地址与拓扑不符", "先核对正在进行的主库切换和运维任务，核实写入目标。")
		}
		var masterInfo map[string]string
		for i, node := range g.Servers {
			id := group + " · " + node.Addr
			b.Coverage.Servers++
			x := st.servers[node.Addr]
			if x == nil {
				b.fresh(id, 0)
				continue
			}
			if !b.fresh(id, x.UnixTime) {
				continue
			}
			if x.Stats == nil || x.Timeout || x.Error != nil {
				level := "warning"
				if i == 0 {
					level = "critical"
				}
				b.add(level, "可用性", "server_unreachable", id, "本轮节点探测失败", "先复查监听、管理凭据和网络。探测失败不能单独作为主库切换依据。")
				continue
			}
			b.Coverage.ServerSamples++
			b.engineHealth(id, x.Stats)
			m := x.Stats
			if m["loading"] == "1" {
				b.add("warning", "可用性", "loading", id, "节点仍在加载数据", "观察加载进度和磁盘吞吐，待恢复后复核。")
			}
			if i == 0 {
				b.Coverage.PrimarySamples++
				masterInfo = m
				if m["role"] == "" {
					b.add("unknown", "高可用", "missing_role", id, "未上报主库角色", "核对 INFO 采集完整性。")
				} else if m["role"] != "master" && m["role"] != "primary" {
					b.add("critical", "高可用", "wrong_primary", id, "拓扑中登记的主库当前未报告主库角色", "核对写入方向、拓扑与主库切换任务。")
				}
				b.memory(id, m)
			} else {
				b.replication(id, primary, masterInfo, m)
			}
		}
	}
}

func (b *reportBuilder) memory(id string, m map[string]string) {
	used, u := infoNumber(m, "used_memory")
	cap, c := infoNumber(m, "maxmemory")
	if !u || !c || cap <= 0 || used < 0 {
		b.add("unknown", "容量", "unknown_capacity", id, "缺少有效使用量或未设置内存上限", "结合宿主机可用内存核定容量，避免将缺值视为零占用。")
		return
	}
	ratio := used / cap * 100
	if ratio >= 85 {
		level := "warning"
		if ratio >= 95 {
			level = "critical"
		}
		b.add(level, "容量", "memory_pressure", id, fmt.Sprintf("主库内存 %.1f%%，%.0f / %.0f B", ratio, used, cap), "对照增长趋势与淘汰量，使用 RDB 分析定位大对象，核算迁移或扩容空间。")
	}
}

func (b *reportBuilder) replication(id, primary string, master, replica map[string]string) {
	link, upstream := replica["master_link_status"], replica["master_addr"]
	switch {
	case replica["role"] == "master" || replica["role"] == "primary" || upstream != "" && upstream != primary:
		b.add("critical", "高可用", "replica_source", id, "副本角色或复制源与拓扑不一致", "核对主库、复制源与主库切换记录，确认后再承担读请求。")
	case link == "" || upstream == "" || replica["role"] == "":
		b.add("unknown", "高可用", "replica_unknown", id, "缺少复制链路、来源或角色", "核查复制信息采集和同步进度。")
	case link != "up" || replica["master_sync_in_progress"] == "1":
		b.add("warning", "高可用", "replica_link", id, "复制链路未就绪或正在全量同步", "检查复制网络、同步进度和积压，确认读流量是否需要回主。")
	default:
		a, e1 := strconv.ParseInt(master["master_repl_offset"], 10, 64)
		z, e2 := strconv.ParseInt(replica["slave_repl_offset"], 10, 64)
		if e1 == nil && e2 == nil && a >= 0 && z >= 0 && a-z >= 16<<20 && master["master_replid"] != "" && master["master_replid"] == replica["master_replid"] {
			b.add("warning", "高可用", "replica_lag", id, fmt.Sprintf("同一复制源的主库和副本偏移量相差 %d B", a-z), "结合持续时间和写流量判断追赶能力，不要将字节差等同于延迟秒数。")
		}
	}
}

func (s *apiServer) HealthReport(w http.ResponseWriter, req *http.Request) {
	if e := s.verifyXAuth(req); e != nil {
		s.writeError(w, e)
		return
	}
	v, e := s.topom.healthReport(time.Now())
	if e != nil {
		s.writeError(w, e)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	s.writeJSON(w, v)
}
