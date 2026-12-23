package topom

import (
	stdcontext "context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/realli07kkk/kibikv/pkg/audit"
	"github.com/realli07kkk/kibikv/pkg/ops"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/utils/httpx"
)

type taskTarget struct {
	Token   string `json:"token"`
	Address string `json:"address"`
}
type taskView struct {
	Rollout bool `json:"rollout,omitempty"`
	ops.Snapshot
	Proxies  []taskTarget                   `json:"proxies"`
	Policies map[string]proxy.PolicyVersion `json:"policies"`
}

func (s *Topom) taskNotification(kind, id, state string) {
	event := "task_result"
	switch state {
	case ops.Review, ops.Failed, RDBAnalysisStatusError:
		event = "task_failed"
	}
	s.recordEvent(event, "task/"+id, kind+" "+state)
}

func checkTaskSpec(snap *topoSnapshot, x ops.Spec) error {
	for _, token := range x.Targets {
		if snap.proxy[token] == nil {
			return fmt.Errorf("proxy no longer registered")
		}
	}
	if x.Kind == ops.Publish {
		h := snap.policies[x.Policy]
		if h == nil || h.Revision != x.Revision || h.Digest() != x.Digest {
			return fmt.Errorf("policy version changed")
		}
	}
	return nil
}

func (s *Topom) runTask(ctx stdcontext.Context, x ops.Spec, report ops.Report) (result ops.Result) {
	operation := "dashboard.task"
	switch x.Kind {
	case ops.Health, ops.Balance, ops.Probe, ops.Publish, ops.Rollout:
		operation += "." + x.Kind
	}
	finish := s.otel.Begin(ctx, operation)
	defer func() { finish(result.State == ops.Succeeded) }()
	failed := ops.Result{State: ops.Failed, Message: "未能读取集群状态"}
	if !s.IsOnline() || ctx.Err() != nil {
		return failed
	}
	switch x.Kind {
	case ops.Rollout:
		return s.runRollout(ctx, x, report)
	case ops.Health:
		v, e := s.healthReport(time.Now())
		if e != nil {
			return failed
		}
		return ops.Result{State: ops.Succeeded, Message: fmt.Sprintf("健康等级 %s，严重 %d，警告 %d，数据不足 %d", v.Level, v.Totals["critical"], v.Totals["warning"], v.Totals["unknown"])}
	case ops.Balance:
		plan, e := s.SlotsRebalance(false)
		if e != nil {
			return ops.Result{State: ops.Failed, Message: "无法生成预览，检查 Group 和 slot 状态"}
		}
		return ops.Result{State: ops.Succeeded, Message: fmt.Sprintf("建议迁移 %d 个 slot，未执行变更", len(plan))}
	case ops.Probe, ops.Publish:
		var count int
		for i, token := range x.Targets {
			if ctx.Err() != nil {
				if x.Kind == ops.Publish && count > 0 {
					return ops.Result{State: ops.Review, Message: "已部分下发，需逐节点核对"}
				}
				return ops.Result{State: ops.Canceled, Message: "停止后续节点处理"}
			}
			result := s.runTaskTarget(ctx, x, token)
			if result.State == ops.Succeeded {
				count++
			}
			report((i+1)*100/len(x.Targets), token+" "+result.Message)
			if x.Kind == ops.Publish && result.State != ops.Succeeded {
				if count > 0 {
					result.State = ops.Review
				}
				return result
			}
		}
		if count == len(x.Targets) {
			failed.State = ops.Succeeded
		}
		failed.Message = fmt.Sprintf("已确认 %d / %d 台 Proxy", count, len(x.Targets))
	}
	return failed
}

func (s *Topom) runTaskTarget(ctx stdcontext.Context, x ops.Spec, token string) ops.Result {
	// 同步操作和交互式发布共用锁。仅补发提交时指定的现有版本，不新建策略。
	if x.Kind == ops.Publish {
		s.policyWriteMu.Lock()
		defer s.policyWriteMu.Unlock()
	}
	snap, e := s.readTopoSnapshot()
	if e != nil || ctx.Err() != nil || !s.IsOnline() || checkTaskSpec(snap, x) != nil {
		return ops.Result{State: ops.Failed, Message: "目标、版本或管理状态已变更"}
	}
	c := s.newProxyClient(snap.proxy[token])
	c.SetTimeout(2 * time.Second)
	if x.Kind == ops.Probe {
		if c.XPing() != nil {
			return ops.Result{State: ops.Failed, Message: "探测失败"}
		}
		return ops.Result{State: ops.Succeeded, Message: "探测正常"}
	}
	if s.confirmOwnershipContext(ctx) != nil {
		return ops.Result{State: ops.Review, Message: "无法确认 Dashboard 任期，停止下发"}
	}
	if err := s.recordTaskStep(ctx, x.Kind, token, "publish", x.Digest, false); err != nil || ctx.Err() != nil {
		return ops.Result{State: ops.Review, Message: "下发前未能记录意图，停止后续操作"}
	}
	v, e := c.Policy(x.Policy, &snap.policies[x.Policy].Policy)
	if e != nil || v == nil || v.Revision != x.Revision || v.Digest != x.Digest ||
		s.recordTaskStep(ctx, x.Kind, token, "published", x.Digest, true) != nil {
		return ops.Result{State: ops.Review, Message: "配置回执不明确，需核对运行版本"}
	}
	return ops.Result{State: ops.Succeeded, Message: "已确认版本和摘要"}
}

func (a *apiServer) Tasks(w http.ResponseWriter, r *http.Request) {
	if e := a.verifyXAuth(r); e != nil {
		a.writeError(w, e)
		return
	}
	s := a.topom
	w.Header().Set("Cache-Control", "no-store")
	q := s.tasks.Load()
	if q == nil || !s.IsOnline() {
		if r.Method == http.MethodPut {
			a.writeError(w, fmt.Errorf("task center unavailable"))
			return
		}
		status := "disabled"
		if s.config.TasksEnabled {
			status = "storage_error"
		}
		a.writeJSON(w, taskView{Snapshot: ops.Snapshot{Status: status}})
		return
	}
	snap, e := s.readTopoSnapshot()
	if e != nil {
		a.writeError(w, e)
		return
	}
	if r.Method == http.MethodPut {
		data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 32<<10))
		var change ops.Change
		if err != nil || httpx.DecodeStrictJSON(data, &change) != nil {
			a.writeError(w, fmt.Errorf("invalid task action"))
			return
		}
		check := func(spec ops.Spec) error {
			if spec.Kind == ops.Rollout {
				plan, e := s.rolloutPreview(r.Context())
				if e != nil || !plan.accepts(spec) {
					return fmt.Errorf("rollout preview expired or capacity insufficient")
				}
			}
			return checkTaskSpec(snap, spec)
		}
		if err = q.ApplyChecked(change, audit.Actor(r), time.Now().Unix(), check); err != nil {
			a.writeError(w, err)
			return
		}
	}
	v := taskView{Rollout: s.config.ProxyRolloutFile != "" && s.verifier != nil, Snapshot: q.Snapshot(), Policies: map[string]proxy.PolicyVersion{}}
	for _, token := range slices.Sorted(maps.Keys(snap.proxy)) {
		v.Proxies = append(v.Proxies, taskTarget{token, snap.proxy[token].ProxyAddr})
	}
	for kind, h := range snap.policies {
		if h != nil && h.Revision > 0 {
			v.Policies[kind] = proxy.PolicyVersion{Revision: h.Revision, Digest: h.Digest()}
		}
	}
	a.writeJSON(w, v)
}
