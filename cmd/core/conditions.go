package main

import (
	"slices"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/models/etcd"
	"github.com/realli07kkk/kibikv/pkg/topom"
)

// 服务端统一给出含义及核对方向。Admin 原样返回，Console 保留未知原因码。
var conditionText = map[string]string{
	"ready":                "节点已就绪。",
	"not_ready":            "节点明确未就绪。请检查启动和维护状态。",
	"probe_timeout":        "探测超时。请核对节点连通性。",
	"probe_unavailable":    "未收到有效探测响应。请核对地址和证书。",
	"expired":              "样本已过期。请等待新的核对结果。",
	"unobserved":           "尚无有效样本。",
	"owner_confirmed":      "已核对当前 Master 身份。",
	"no_leader":            "暂无 Master。请查看候选节点和接管容量。",
	"leadership_uncertain": "无法确认当前 Master。请检查协调器和租约。",
	"remote_leader":        "当前节点为备节点。请向 Master 核对。",
	"taking_over":          "尚未完成接管。请核对受限范围和恢复记录。",
	"operational":          "已完成本轮接管核对。",
	"disabled":             "未启用空分组增删。",
	"restricted_resources": "部分资源受限。请单独核对目标分组。",
	"writes_blocked":       "暂停空分组变更。请核对接管和排空进度。",
	"writes_allowed":       "可申请空分组增删。提交时仍需核对目标分组。",
	"routes_confirmed":     "本轮所有应在线入口均已确认路由。",
	"routes_pending":       "入口证据不足。请检查进程身份和路由回执。",
	"routes_conflict":      "入口身份或状态不符。请核对新旧进程。",
	"no_routes":            "没有应在线入口，无法据此判断业务可用。",
	"all_proxies_stopped":  "所有入口均已停服。请先核对停服记录。",
	placementOK:            "已有完整放置方案，仍须取得预留和管理锁。",
	placementFull:          "本轮资源和候选范围内无解。请核对剩余容量和维护范围。",
	placementBusy:          "恢复名额占满。请等待已有接管结束。",
	placementLimit:         "搜索预算用尽，尚无结论。请核对布局。",
	placementUnavailable:   "候选信息不全。请先恢复探测。",
	placementStale:         "试排依据已变化。请等待重新核对。",
}

type condition struct {
	Type    string `json:"type"`
	Object  string `json:"object,omitempty"`
	Status  string `json:"status"`
	Reason  string `json:"reason"`
	Message string `json:"message"`
	Source  string `json:"source"`
	models.ClusterIdentity
	Epoch     int64 `json:"epoch"`
	Revision  int64 `json:"revision,omitempty"`
	Sampled   int64 `json:"sampled_ms,omitempty"`
	Changed   int64 `json:"changed_ms,omitempty"`
	Required  int   `json:"required"`
	Confirmed int   `json:"confirmed"`
}

type stepConditions struct {
	owner         models.Term
	observed      time.Time
	checks        []condition
	routesChecked bool
}

func (c condition) result(state, reason string) condition {
	c.Status, c.Reason, c.Message = state, reason, conditionText[reason]
	return c
}
func (c condition) transition(old *condition) condition {
	c.Changed = c.Sampled
	if old != nil && old.ClusterIdentity == c.ClusterIdentity && old.Epoch == c.Epoch && old.Type == c.Type && old.Object == c.Object && old.Status == c.Status && old.Changed != 0 {
		c.Changed = old.Changed
	}
	return c
}
func (c *clusterElection) ownerCondition(v etcd.LeadershipView, err error, now time.Time) condition {
	x := condition{Type: "master", Source: "etcd", ClusterIdentity: c.plan.ClusterIdentity, Epoch: v.Term.Epoch, Revision: v.Revision, Sampled: now.UnixMilli()}
	switch {
	case err != nil:
		x = x.result("unknown", "leadership_uncertain")
	case v.Term.Epoch == 0:
		x = x.result("false", "no_leader")
	default:
		x = x.result("true", "owner_confirmed")
	}
	// HTTP 读取只与后台结果对照。两轮后台核对之间出现的新状态尚无可信的变化时间。
	if prior := c.ownerSample.Load(); prior != nil && prior.ClusterIdentity == x.ClusterIdentity && prior.Epoch == x.Epoch && prior.Status == x.Status && x.Sampled-prior.Sampled <= 2*c.plan.Interval().Milliseconds() {
		x.Changed = prior.Changed
	}
	return x
}
func (c *clusterElection) recordOwner(v etcd.LeadershipView, err error, now time.Time) {
	x := c.ownerCondition(v, err, now)
	if x.Changed == 0 {
		x.Changed = x.Sampled
	}
	c.ownerSample.Store(&x)
}
func candidateCondition(id models.ClusterIdentity, node string, e candidateEvidence, now time.Time) condition {
	x := condition{Type: "candidate", Source: "node_probe", Object: node, ClusterIdentity: id}
	if e.At.IsZero() {
		return x.result("unknown", "unobserved")
	}
	x.Sampled, x.Changed = e.At.UnixMilli(), e.Changed.UnixMilli()
	if now.Sub(e.At) > candidateValidity {
		if e.state(e.At) != "unknown" {
			x.Changed = e.At.Add(candidateValidity).UnixMilli()
		}
		return x.result("unknown", "expired")
	}
	return x.result(e.state(now), e.Reason)
}

func routeCondition(x condition, counts topom.RouteProgress) condition {
	x.Type, x.Source = "proxy_routes", "proxy_receipt"
	x.Confirmed, x.Required = counts.Confirmed, counts.Required
	switch {
	case counts.Conflict:
		return x.result("false", "routes_conflict")
	case counts.Required == 0 && counts.Stopped > 0:
		return x.result("false", "all_proxies_stopped")
	case counts.Required == 0:
		return x.result("unknown", "no_routes")
	case counts.Confirmed != counts.Required:
		return x.result("unknown", "routes_pending")
	default:
		return x.result("true", "routes_confirmed")
	}
}
func (t *tenure) recordChecks(routes topom.RouteProgress, blocker string, rev int64, now time.Time) {
	term := t.view.Load().Term
	x := condition{Type: "takeover", ClusterIdentity: term.ClusterIdentity, Epoch: term.Epoch, Source: "controller", Revision: rev, Sampled: now.UnixMilli()}
	takeover := x.result("false", "taking_over")
	if blocker == "" && term.Phase == models.Ready {
		takeover = x.result("true", "operational")
	}
	x.Type = "empty_groups"
	writes := x.result("false", "writes_blocked")
	if !t.controller.plan.MetadataWrites {
		writes = x.result("disabled", "disabled")
	} else if t.scopes.Load() != nil {
		writes = x.result("unknown", "restricted_resources")
	} else if takeover.Status == "true" && t.metadataReady() {
		writes = x.result("true", "writes_allowed")
	}
	checks := []condition{takeover, writes, routeCondition(x, routes)}
	prior := t.checks.Load()
	for i := range checks {
		var old *condition
		if prior != nil && prior.owner.SameOwner(term) && now.Sub(prior.observed) <= 2*t.controller.plan.Interval() {
			old = &prior.checks[i]
		}
		checks[i] = checks[i].transition(old)
	}
	t.checks.Store(&stepConditions{owner: term, observed: now, checks: checks, routesChecked: routes.Checked})
}

// 只读已完成的不可变核对结果。页面刷新不能触发探针、更新进展或推迟过期。
func (c *clusterElection) conditions(v etcd.LeadershipView, err error, t *tenure, peers candidateSample, now time.Time, ready, writable bool) []condition {
	owner := c.ownerCondition(v, err, now)
	out := []condition{owner}
	names := make([]string, 0, len(c.plan.Nodes))
	for name := range c.plan.Nodes {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		out = append(out, candidateCondition(c.plan.ClusterIdentity, name, peers[name], now))
	}
	reason := "unobserved"
	if err != nil {
		reason = "leadership_uncertain"
	} else if v.Term.Epoch == 0 {
		reason = "no_leader"
	} else if v.Term.NodeID != c.n.manifest.NodeID {
		reason = "remote_leader"
	} else if t != nil && c.current.Load() == t {
		s := t.checks.Load()
		if s != nil && s.owner == v.Term {
			for _, x := range s.checks {
				switch {
				case x.Status == "disabled":
				case now.Sub(s.observed) > 2*c.plan.Interval():
					if x.Status != "unknown" {
						x.Changed = s.observed.Add(2 * c.plan.Interval()).UnixMilli()
					}
					x = x.result("unknown", "expired")
				case (x.Type == "takeover" && !ready || x.Type == "empty_groups" && !writable || x.Type == "proxy_routes" && !ready) && x.Status == "true":
					x = x.result("unknown", "leadership_uncertain")
					x.Changed = 0
				}
				out = append(out, x)
			}
			return out
		}
	}
	for _, kind := range []string{"takeover", "empty_groups", "proxy_routes"} {
		x := condition{Type: kind, ClusterIdentity: c.plan.ClusterIdentity, Source: "controller", Epoch: v.Term.Epoch}
		if kind == "empty_groups" && !c.plan.MetadataWrites {
			out = append(out, x.result("disabled", "disabled"))
			continue
		}
		out = append(out, x.result("unknown", reason))
	}
	return out
}
