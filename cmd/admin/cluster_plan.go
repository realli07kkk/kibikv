package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/telemetry"
	"github.com/realli07kkk/kibikv/pkg/topom"
	"github.com/realli07kkk/kibikv/pkg/utils/httpx"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

// 清单只表达预期布局，不含认证材料、部署命令或可覆盖在线拓扑的操作。
type clusterPlan struct {
	Schema  int        `json:"schema"`
	Product string     `json:"product"`
	Purpose string     `json:"purpose"`
	Hosts   []planHost `json:"hosts"`
	Slots   []struct {
		Start *int `json:"start"`
		End   *int `json:"end"`
		Group int  `json:"group"`
	} `json:"slots"`
}

// 输出始终按清单版本选择一个名称字段，不向严格旧读端追加字段。
func (p clusterPlan) MarshalJSON() ([]byte, error) {
	type plan clusterPlan
	if p.Schema != 2 {
		return json.Marshal(plan(p))
	}
	return json.Marshal(struct {
		plan
		Product     string `json:"product,omitempty"`
		ClusterName string `json:"cluster_name"`
	}{plan: plan(p), ClusterName: p.Product})
}

type planHost struct {
	Dashboard int    `json:"dashboard,omitempty"`
	FE        int    `json:"fe,omitempty"`
	IP        string `json:"ip"`
	Domain    string `json:"failure_domain"`
	Core      int    `json:"core"`
	Console   int    `json:"console"`
	Etcd      int    `json:"etcd_client"`
	Peer      int    `json:"etcd_peer"`
	Sentinel  int    `json:"sentinel"`
	Proxies   []struct {
		Port  int `json:"port"`
		Admin int `json:"admin"`
	} `json:"proxies"`
	Servers []struct {
		Port  int    `json:"port"`
		Group int    `json:"group"`
		Role  string `json:"role"`
	} `json:"servers"`
}

type planLayout struct {
	core      string
	proxies   map[string]string
	groups    map[int]map[string]string
	sentinels []string
	owners    [models.MaxSlotNum]int
}
type planReport struct {
	Phase    string              `json:"phase"`
	Passed   bool                `json:"passed"`
	Hosts    int                 `json:"hosts"`
	Groups   int                 `json:"groups"`
	Proxies  int                 `json:"proxies"`
	Assigned int                 `json:"assigned"`
	Observed int64               `json:"sampled_unix,omitempty"`
	Findings []deploymentFinding `json:"findings"`
	Omitted  int                 `json:"omitted"`
	Manual   []string            `json:"manual"`
}

func (r *planReport) note(level, key, message string) {
	if level == "error" {
		r.Passed = false
	}
	f := deploymentFinding{level, key, message}
	if len(r.Findings) < 128 {
		r.Findings = append(r.Findings, f)
		return
	}
	r.Omitted++
	// 大清单前段的单副本等提示不能挤掉后续阻断项，优先保留最早的错误。
	if level == "error" {
		for i := len(r.Findings) - 1; i >= 0; i-- {
			if r.Findings[i].Level != "error" {
				r.Findings = append(slices.Delete(r.Findings, i, i+1), f)
				break
			}
		}
	}
}
func (r *planReport) check(ok bool, key, message string) {
	if !ok {
		r.note("error", key, message)
	}
}
func readClusterPlan(path string) (clusterPlan, bool) {
	var p clusterPlan
	f, err := os.Open(path)
	if err != nil {
		return p, false
	}
	defer f.Close()
	const limit = 1 << 20
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	var input struct {
		clusterPlan
		Product     *string `json:"product"`
		ClusterName *string `json:"cluster_name"`
	}
	if err != nil || len(b) > limit || httpx.DecodeStrictJSON(b, &input) != nil {
		return clusterPlan{}, false
	}
	p = input.clusterPlan
	switch {
	case (p.Schema == 0 || p.Schema == 1) && input.ClusterName == nil:
		// 保留旧版分层解析，缺省身份交给 validate 输出 plan.identity。
		if input.Product != nil {
			p.Product = *input.Product
		}
	case p.Schema == 2 && input.Product == nil && input.ClusterName != nil:
		p.Product = *input.ClusterName
	default:
		return clusterPlan{}, false
	}
	for i := range p.Hosts {
		h := &p.Hosts[i]
		if h.Dashboard != 0 {
			if h.Core != 0 && h.Core != h.Dashboard {
				return clusterPlan{}, false
			}
			h.Core, h.Dashboard = h.Dashboard, 0
		}
		if h.FE != 0 {
			if h.Console != 0 && h.Console != h.FE {
				return clusterPlan{}, false
			}
			h.Console, h.FE = h.FE, 0
		}
	}
	return p, true
}

func (p clusterPlan) validate(r *planReport) planLayout {
	l := planLayout{proxies: map[string]string{}, groups: map[int]map[string]string{}}
	strict := p.Purpose == "ha" || p.Purpose == "secure" || p.Purpose == "observed"
	recovery := p.Purpose == "restore"
	r.check((p.Schema == 1 || p.Schema == 2) && models.ValidateClusterName(p.Product) == nil && p.Product != "", "plan.identity", "核对 schema 和集群名")
	r.check(strict || recovery || p.Purpose == "development" || p.Purpose == "demo", "plan.purpose", "选择受支持的用途")
	r.check(len(p.Hosts) > 0 && len(p.Hosts) <= 512 && len(p.Slots) <= models.MaxSlotNum, "plan.size", "清单需要 1–512 台主机，slot 区间最多 1024 条")
	if !r.Passed {
		return l
	}
	r.Hosts = len(p.Hosts)
	hosts := map[netip.Addr]bool{}
	domains := map[string]string{}
	etcdDomains, proxyDomains, sentinelDomains := map[string]bool{}, map[string]bool{}, map[string]bool{}
	var etcd, console, localPrimaries int
	for i, h := range p.Hosts {
		key := "hosts[" + strconv.Itoa(i) + "]"
		ip, err := netip.ParseAddr(h.IP)
		if err != nil || ip.Is4In6() || ip.Zone() != "" || ip.IsUnspecified() || ip.IsMulticast() || hosts[ip] || ip.IsLoopback() && len(p.Hosts) > 1 {
			r.note("error", key+".ip", "使用唯一的具体主机 IP，多机方案不能使用回环地址")
			continue
		}
		hosts[ip] = true
		domain := strings.ToLower(strings.TrimSpace(h.Domain))
		r.check(domain != "" && len(domain) <= 128, key+".failure_domain", "声明物理机或可用区等实际故障域")
		used := map[int]bool{}
		addr := func(port int) string {
			r.check(port > 0 && port <= 65535 && !used[port], key+".port", "同机端口必须在 1–65535 内且不能重复")
			used[port] = true
			a := netip.AddrPortFrom(ip, uint16(port)).String()
			domains[a] = domain
			return a
		}
		if h.Core != 0 {
			r.check(l.core == "", key+".core", "此拓扑清单只允许声明一个 Core 核对地址")
			l.core = addr(h.Core)
		}
		if h.Console != 0 {
			console++
			addr(h.Console)
		}
		if h.Etcd != 0 || h.Peer != 0 {
			addr(h.Etcd)
			addr(h.Peer)
			etcd++
			etcdDomains[domain] = true
		}
		if h.Sentinel != 0 {
			l.sentinels = append(l.sentinels, addr(h.Sentinel))
			sentinelDomains[domain] = true
		}
		for _, proxy := range h.Proxies {
			a := addr(proxy.Port)
			l.proxies[a] = addr(proxy.Admin)
			proxyDomains[domain] = true
		}
		for _, node := range h.Servers {
			a := addr(node.Port)
			gid := node.Group
			if gid <= 0 || gid > models.MaxGroupId || node.Role != "primary" && node.Role != "replica" {
				r.note("error", key+".server", "检查 Group ID 和主库 / 副本角色")
				continue
			}
			if l.groups[gid] == nil {
				l.groups[gid] = map[string]string{}
			}
			l.groups[gid][a] = node.Role
			if h.Core != 0 && node.Role == "primary" {
				localPrimaries++
			}
		}
		r.check(len(used) > 0, key, "每台主机至少应有一个服务")
	}
	r.Groups = len(l.groups)
	r.Proxies = len(l.proxies)
	r.check(l.core != "" && console > 0, "management", "需要一个 Core 和至少一个 Console")
	r.check(etcd > 0, "etcd", "至少声明一个 etcd 成员的客户端与 peer 端口")
	if strict {
		r.check(etcd >= 3 && etcd%2 == 1 && len(etcdDomains) == etcd, "etcd.quorum", "此参考方案要求至少三个奇数成员，故障域各不相同")
		r.check(len(proxyDomains) >= 2, "proxy.domains", "至少将两个业务入口布置在不同故障域")
		r.check(len(l.sentinels) == 0 || len(sentinelDomains) >= 3, "sentinel.domains", "启用 Sentinel 时至少覆盖三个故障域")
	} else if etcd < 3 {
		r.note("warning", "etcd.quorum", "本布局无法承受一个 etcd 成员退出")
	}
	if recovery {
		r.check(r.Proxies == 0 && len(l.sentinels) == 0, "restore.isolation", "隔离恢复目标不接入 Proxy 和 Sentinel")
	} else {
		r.check(r.Proxies > 0, "proxy", "至少需要一个业务入口")
	}
	if r.Proxies == 1 {
		r.note("warning", "proxy.single", "唯一业务入口退出时应用无法接入")
	}
	covered := map[int]bool{}
	for i, span := range p.Slots {
		if span.Start == nil || span.End == nil || *span.Start < 0 || *span.End >= models.MaxSlotNum || *span.Start > *span.End || l.groups[span.Group] == nil {
			r.note("error", fmt.Sprintf("slots[%d]", i), "检查闭区间 0–1023 和所属 Group")
			continue
		}
		for n := *span.Start; n <= *span.End; n++ {
			if l.owners[n] != 0 {
				r.note("error", fmt.Sprintf("slots[%d]", i), "slot 区间存在交叠")
				break
			}
			l.owners[n] = span.Group
			r.Assigned++
		}
		covered[span.Group] = true
	}
	r.check(r.Assigned == models.MaxSlotNum, "slots.coverage", "必须完整覆盖 1024 个业务 slot")
	for _, gid := range sortedGroupIDs(l.groups) {
		members := l.groups[gid]
		key := "group." + strconv.Itoa(gid)
		primary := ""
		count := 0
		for a, role := range members {
			if role == "primary" {
				primary = a
				count++
			}
		}
		r.check(count == 1, key+".primary", "每组恰好一个预期主库")
		if !covered[gid] {
			r.note("warning", key+".slots", "组尚未分配业务 slot，请确认扩容计划")
		}
		cross := false
		for a, role := range members {
			if role == "replica" && domains[primary] != domains[a] {
				cross = true
			}
		}
		switch {
		case recovery:
			r.check(len(members) == 1, key+".isolation", "隔离目标每组只保留一个空主库")
		case strict:
			r.check(cross, key+".replica", "每组需要至少一个跨故障域副本")
		case !cross:
			r.note("warning", key+".replica", "该组没有跨故障域的副本")
		}
	}
	if localPrimaries != len(l.groups) || len(l.sentinels) > 0 {
		r.note("warning", "pitr.scope", "原地闪回要求 Core 与目标主库同机同 PID 空间，且没有 Sentinel")
	}
	return l
}

func sortedGroupIDs(groups map[int]map[string]string) []int {
	ids := make([]int, 0, len(groups))
	for id := range groups {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

func (l *planLayout) compare(p clusterPlan, v *topom.RecoveryView, r *planReport) {
	if v == nil || v.Placement == nil {
		r.note("error", "live.placement", "缺少同轮拓扑信息，请核对 Core 版本和权限")
		return
	}
	c := v.Placement
	r.Observed = v.Sampled
	r.check(v.Sampled > 0 && v.Owner && !v.Changed, "live.owner", "未确认 Core 持锁、采样期间发生变化或样本缺失，请稍后重新核对")
	r.check(p.Product == c.Product && c.Dashboard == l.core, "live.identity", "集群名或 Core 公告地址与清单不符")
	r.check(!v.Uncertain && !v.OperationsUncertain && len(v.Review) == 0 && v.Journal.PendingCount() == 0, "live.journal", "存在未确认的操作或路由下发，请查看恢复核对页")
	r.check(v.PendingSlots == 0 && len(v.Slots) == 0, "live.pending", "仍有 slot 操作或待确认的分配")
	if len(c.Owners) != len(l.owners) {
		r.note("error", "live.slots", "缺少完整的 1024 个 slot")
	} else {
		n, first := 0, -1
		for i, g := range c.Owners {
			if g != l.owners[i] {
				if n == 0 {
					first = i
				}
				n++
			}
		}
		if n > 0 {
			r.note("error", "live.slots", fmt.Sprintf("%d 个 slot 归属不同，首个差异在 slot %d", n, first))
		}
	}
	slices.Sort(c.Sentinels)
	slices.Sort(l.sentinels)
	r.check(!c.SentinelPending && slices.Equal(c.Sentinels, l.sentinels), "live.sentinel", "Sentinel 成员不符或尚未同步")
	switch p.Purpose {
	case "secure":
		r.check(c.Secure, "live.protection", "未同时开启 Core 管理 TLS、控制台签名和审计")
	case "observed":
		r.check(c.Metrics, "live.metrics", "Core 未启用指标导出")
	case "restore":
		r.check(c.Restore, "live.restore", "目标未启用备份与隔离恢复")
	}
	r.check(len(c.Proxies) == len(l.proxies) && len(v.Proxies) == len(l.proxies), "live.proxies", "入口数与清单不符")
	seen := map[string]bool{}
	for i, px := range v.Proxies {
		a, ok := c.Proxies[px.Token]
		key := fmt.Sprintf("live.proxy.%d", i)
		r.check(ok && px.Token != "" && !seen[a[0]] && a[1] != "" && l.proxies[a[0]] == a[1], key, "入口地址、管理地址或身份与清单不符")
		seen[a[0]] = true
		cmp := px.Comparison
		r.check(px.State == "matched" && px.Serving && px.Accepting && !px.Legacy && !px.Draining && !px.ReinitRequired && px.Boot != "" && px.Start != "" && px.Start == px.ExpectedStart && cmp.Expected != "" && cmp.Expected == cmp.Effective && len(cmp.Different) == 0 && len(cmp.Evidence) == 0, key+".routes", "核对入口进程、接流状态、实际路由及主库状态")
	}
	r.check(len(v.Groups) == len(l.groups), "live.groups", "Group 数量与清单不符")
	found := map[int]bool{}
	for _, g := range v.Groups {
		key := "live.group." + strconv.Itoa(g.ID)
		expected := l.groups[g.ID]
		r.check(!found[g.ID] && len(expected) > 0 && len(expected) == len(g.Servers), key, "Group 或成员数量与清单不符")
		found[g.ID] = true
		r.check(!g.OutOfSync && g.Election == nil && g.Promotion == "" && g.Maintenance == "" && g.Plan == "" && !g.Submitted, key+".action", "存在待同步、切换或维护操作")
		nodes := map[string]bool{}
		for i, x := range g.Servers {
			primary := i == 0
			role := "replica"
			if primary {
				role = "primary"
			}
			node := fmt.Sprintf("%s.server.%d", key, i)
			r.check(!nodes[x.Address] && expected[x.Address] == role, node, "节点地址或预期角色不符")
			nodes[x.Address] = true
			offset, err := strconv.ParseInt(x.Offset, 10, 64)
			r.check(x.State == "matched" && x.RunID != "" && x.ReplID != "" && (x.Action == "" || x.Action == "synced") && x.Loading == "0" && err == nil && offset >= 0, node+".info", "节点身份、角色、加载状态或复制历史未确认")
			if primary {
				r.check(x.Role == "master", node+".primary", "实际首节点不是主库")
			} else {
				applied, err := strconv.ParseInt(x.ReplicaOffset, 10, 64)
				master := g.Servers[0]
				r.check((x.Role == "slave" || x.Role == "replica") && x.Upstream == master.Address && x.ReplID == master.ReplID && x.Link == "up" && x.Syncing == "0" && err == nil && applied >= 0, node+".replica", "副本上游、连接、同步状态或复制位点未确认")
				if off, e := strconv.ParseInt(master.Offset, 10, 64); e == nil && err == nil && applied >= 0 && off > applied {
					r.note("warning", node+".lag", fmt.Sprintf("异步采样时副本落后 %d 字节，请按业务预算和连续样本判断", off-applied))
				}
			}
		}
	}
}

func runClusterPlan(cfg *adminConfig, w io.Writer) int {
	r := &planReport{Phase: "offline", Passed: true, Findings: []deploymentFinding{}, Manual: []string{
		"核对真实故障域、资源余量、监听权限、etcd 成员与备份、Console 登录和管理边界",
		"按目标环境验证持久化、备份读取校验、恢复隔离和业务验收",
	}}
	p, ok := readClusterPlan(cfg.ClusterPlan.Value)
	if !ok {
		r.note("error", "plan.file", "读取失败，或不是不超过 1 MiB、无未知字段、重复键和 null 的清单")
	} else {
		l := p.validate(r)
		if p.Purpose != "restore" {
			r.Manual = append(r.Manual, "从应用网络逐入口验证认证、代表键读写、复制延迟和重连")
		}
		if len(l.sentinels) > 0 {
			r.Manual = append(r.Manual, "核对各 Sentinel 进程、监控主库和仲裁状态")
		}
		if p.Purpose == "observed" {
			r.Manual = append(r.Manual, "检查采集结果是否过期、看板是否正常，并核实告警通知结果")
		}
		if p.Purpose == "restore" {
			r.Manual = append(r.Manual, "独立集群、独立 etcd、空库、目标写入隔离和精确确认仍需恢复预检")
		}
		if cfg.Core.Provided && r.Passed {
			r.Phase = "online"
			if cfg.Core.Value != l.core {
				r.note("error", "live.endpoint", "显式指定的 Core 必须与清单地址完全一致")
			} else {
				inspectCluster(p, &l, r)
			}
		}
	}
	if err := json.NewEncoder(w).Encode(r); err != nil || !r.Passed {
		return 1
	}
	return 0
}

func inspectCluster(p clusterPlan, l *planLayout, r *planReport) {
	if err := rpc.ConfigureCoreClient(consoleauth.CLI); err != nil {
		r.note("error", "live.client", "检查 Core 身份和管理 TLS 配置")
		return
	}
	otel, err := telemetry.Open("admin", "", nil)
	if err != nil {
		r.note("error", "live.telemetry", "请核对 admin 遥测配置")
		return
	}
	if otel != nil {
		done := otel.Begin(context.Background(), "admin.core")
		defer func() { done(r.Passed); otel.Close() }()
	}
	c := topom.NewApiClient(l.core)
	c.SetXAuth(p.Product)
	v, err := c.InspectPlacement()
	if err != nil {
		r.note("error", "live.recovery", "只读采样失败，请检查地址、身份、集群、版本或核对任务是否繁忙")
		return
	}
	l.compare(p, v, r)
}
