package topom

import (
	stdcontext "context"
	"crypto/rand"
	"fmt"
	"time"

	"github.com/realli07kkk/kibikv/pkg/ops"
	"github.com/realli07kkk/kibikv/pkg/proxy"
)

func sameProcess(a, b rolloutNode) bool {
	return a.Token == b.Token && a.boot != "" && a.boot == b.boot && a.start == b.start && a.Artifact == b.Artifact &&
		a.primaryOnly == b.primaryOnly && a.registered == b.registered
}

type rolloutStage int

const (
	beforeWithdraw rolloutStage = iota
	afterDrain
	beforeRestore
	afterRestore
)

func (n rolloutNode) empty() bool {
	return n.ReplyBytes == 0 && n.Blocked == 0 && n.Clients == 0 && n.InFlight == 0 && n.PendingBytes == 0 && n.Dedicated == 0 && n.Waiting == 0
}

func (n rolloutNode) holdsDrain(previous rolloutNode, now time.Time) bool {
	// 旧版本不返回摘要。此时最后一次检查须用原凭据向同一启动实例再次确认。
	return n.Status == "draining" && sameProcess(n, previous) && n.drainProof == previous.drainProof &&
		n.expires > now.Unix() && previous.expires > now.Unix() && n.empty()
}

func (s *Topom) rolloutQuorum(ctx stdcontext.Context, plan *rolloutPlan, node rolloutNode, stage rolloutStage, completed []rolloutNode) bool {
	x, e := s.rolloutPreview(ctx)
	if e != nil || x.shape != plan.shape || x.manifest != plan.manifest {
		return false
	}
	return x.hasQuorum(node, stage, completed)
}

func (x *rolloutPlan) hasQuorum(node rolloutNode, stage rolloutStage, completed []rolloutNode) bool {
	n := x.node(node.Token)
	if !sameProcess(node, n) {
		return false
	}
	// 仅移除流量入口前还会减少一个在线节点。恢复时新进程已计入 Available，
	// 恰好达到下限也应恢复入口，下一台移除流量入口前再检查余量。
	if x.Available < x.MinOnline || stage == beforeWithdraw && x.Available == x.MinOnline {
		return false
	}
	if stage == afterDrain {
		if !n.holdsDrain(node, time.Now()) {
			return false
		}
	} else if n.Status != "ready" {
		return false
	}
	if stage == beforeRestore {
		// 先恢复已核验的新进程。其他已升级节点的故障在观察后阻止批次继续。
		return true
	}
	for _, done := range completed {
		prev := x.node(done.Token)
		if prev.Status != "ready" || !sameProcess(prev, done) {
			return false
		}
	}
	return true
}

func (s *Topom) rolloutDrain(ctx stdcontext.Context, plan *rolloutPlan, old *rolloutNode, d *proxy.Drain) bool {
	ctx, cancel := stdcontext.WithTimeout(ctx, time.Duration(plan.Drain)*time.Second)
	defer cancel()
	zero := false
	var previous rolloutNode
	for ctx.Err() == nil {
		if previous.expires != 0 && previous.expires <= time.Now().Unix() {
			return false
		}
		snap, e := s.readTopoSnapshot()
		if e != nil || rolloutShape(snap) != plan.shape {
			return false
		}
		if s.confirmOwnershipContext(ctx) != nil {
			return false
		}
		n := s.rolloutProbe(ctx, snap, old.Token, d)
		if !sameProcess(n, *old) || n.Status != "draining" || n.expires <= time.Now().Unix() ||
			n.drainProof != "" && n.drainProof != d.Proof() || previous.expires != 0 && (previous.drainProof != n.drainProof || previous.expires <= time.Now().Unix()) {
			return false
		}
		empty := n.empty()
		if empty && zero {
			old.drainProof, old.expires = n.drainProof, n.expires
			return ctx.Err() == nil
		}
		zero = empty
		previous = n
		select {
		case <-ctx.Done():
			return false
		case <-time.After(500 * time.Millisecond):
		}
	}
	return false
}

// 先记意向，再复核容量和目标。大批量核对时目标可能先返回，在其他探测期间更换进程。
// 安装还需核对排空归属，并与部署命令共用原凭据的截止时间。
func (s *Topom) rolloutChange(ctx stdcontext.Context, plan *rolloutPlan, old rolloutNode, stage rolloutStage, d *proxy.Drain, done []rolloutNode) error {
	var phase string
	var renew *proxy.Drain
	switch stage {
	case beforeWithdraw:
		phase = "withdraw"
	case afterDrain:
		phase = "install"
		if d == nil || d.Release || d.Boot != old.boot || d.Proof() == "" || old.drainProof != "" && old.drainProof != d.Proof() {
			return fmt.Errorf("invalid drain confirmation")
		}
		if old.drainProof == "" {
			// 旧版只允许在原截止内用同一凭据复核，不接受其他操作的排空。
			renew = d
		}
		var cancel stdcontext.CancelFunc
		ctx, cancel = stdcontext.WithDeadline(ctx, time.Unix(old.expires, 0))
		defer cancel()
	case beforeRestore:
		phase = "restore"
	default:
		return fmt.Errorf("invalid rollout stage")
	}
	return s.rolloutHookChecked(ctx, plan.manifest, phase, old.Token, old.boot, func(run stdcontext.Context) bool {
		if !s.rolloutQuorum(run, plan, old, stage, done) {
			return false
		}
		snap, err := s.readTopoSnapshot()
		if err != nil || rolloutShape(snap) != plan.shape || s.confirmOwnershipContext(run) != nil {
			return false
		}
		current := s.rolloutProbe(run, snap, old.Token, renew)
		if stage == afterDrain {
			return current.holdsDrain(old, time.Now())
		}
		return current.Status == "ready" && sameProcess(current, old)
	})
}

// 允许安装阶段出现短暂离线。新进程必须以原 token 与地址上线，恢复注册和下发状态后才交还流量。
func (s *Topom) rolloutNew(ctx stdcontext.Context, plan *rolloutPlan, old rolloutNode) (rolloutNode, bool) {
	ctx, cancel := stdcontext.WithTimeout(ctx, time.Duration(plan.Verify)*time.Second)
	defer cancel()
	for ctx.Err() == nil {
		snap, e := s.readTopoSnapshot()
		if e != nil || rolloutShapeDuringInit(snap, old.Token) != plan.shape {
			break
		}
		n := s.rolloutProbe(ctx, snap, old.Token, nil)
		if !snap.proxy[old.Token].ReinitRequired && n.Status == "ready" && n.boot != old.boot && n.start != old.start {
			return n, n.Artifact == plan.Digest && n.registered == old.registered && n.primaryOnly == old.primaryOnly && ctx.Err() == nil
		}
		select {
		case <-ctx.Done():
			return rolloutNode{}, false
		case <-time.After(time.Second):
		}
	}
	return rolloutNode{}, false
}

func (s *Topom) runRollout(ctx stdcontext.Context, x ops.Spec, report ops.Report) ops.Result {
	plan, e := s.rolloutPreview(ctx)
	if e != nil || !plan.accepts(x) {
		return ops.Result{State: ops.Failed, Message: "清单、构建、可用容量或拓扑已变化，请重新预检"}
	}
	for _, token := range x.Targets {
		if s.rolloutHookChecked(ctx, plan.manifest, "prepare", token, plan.node(token).boot, nil) != nil {
			return ops.Result{State: ops.Failed, Message: "部署程序只读预检失败，未从流量入口移除 Proxy " + token}
		}
	}
	var done []rolloutNode
	for i, token := range x.Targets {
		step := func(part int, msg string) { report((i*5+part)*100/(len(x.Targets)*5), token+" "+msg) }
		stop := func(reason string) ops.Result {
			return ops.Result{State: ops.Review, Message: fmt.Sprintf("已确认 %d 台，%s %s。核对入口、版本及流量后再归档", i, token, reason)}
		}
		old := plan.node(token)
		if !s.rolloutQuorum(ctx, plan, old, beforeWithdraw, done) {
			return stop("从流量入口移除 Proxy 前，进程、拓扑或容量检查失败")
		}
		step(0, "准备从流量入口移除 Proxy，原 SHA-256 "+old.Artifact)
		if s.rolloutChange(ctx, plan, old, beforeWithdraw, nil, done) != nil {
			return stop("无法确认 Proxy 是否已从流量入口移除")
		}
		d := &proxy.Drain{Boot: old.boot, Lease: rand.Text()}
		step(1, "已从流量入口移除 Proxy，等待已有会话退出和请求处理完成")
		if s.recordTaskStep(ctx, x.Kind, token, "drain", rolloutHash(old.boot), false) != nil || !s.rolloutDrain(ctx, plan, &old, d) || !s.rolloutQuorum(ctx, plan, old, afterDrain, done) {
			return stop("排空或容量未确认，未调用安装")
		}
		// 外部动作有副作用。超时、取消或退出码不明时不能推断是否已替换，也不能自动再执行。
		step(2, "已排空，准备安装指定构建")
		if s.rolloutChange(ctx, plan, old, afterDrain, d, done) != nil {
			return stop("安装结果未确认")
		}
		step(3, "核对新进程、制品、路由、注册和策略")
		next, ok := s.rolloutNew(ctx, plan, old)
		if !ok || !s.rolloutQuorum(ctx, plan, next, beforeRestore, done) {
			return stop("新进程或容量未确认，未恢复向该 Proxy 分配流量")
		}
		step(4, "准备恢复向该 Proxy 分配流量并观察运行状态")
		if s.rolloutChange(ctx, plan, next, beforeRestore, nil, done) != nil {
			return stop("无法确认 Proxy 是否已恢复接收流量")
		}
		until := time.Now().Add(time.Duration(plan.Soak) * time.Second)
		for time.Now().Before(until) {
			select {
			case <-ctx.Done():
				return stop("观察被中断")
			case <-time.After(min(time.Second, time.Until(until))):
			}
			snap, e := s.readTopoSnapshot()
			if e != nil || rolloutShape(snap) != plan.shape {
				return stop("观察期间拓扑已变化")
			}
			n := s.rolloutProbe(ctx, snap, token, nil)
			if !sameProcess(n, next) || n.Status != "ready" {
				return stop("观察期间健康检查失败")
			}
		}
		if !s.rolloutQuorum(ctx, plan, next, afterRestore, done) {
			return stop("观察后未满足可用性要求")
		}
		if err := s.recordTaskStep(ctx, x.Kind, token, "verified", rolloutHash(next.boot, next.Artifact), true); err != nil {
			return stop("结果记录不明确")
		}
		done = append(done, next)
		step(5, "新构建和入口已确认")
	}
	return ops.Result{State: ops.Succeeded, Message: fmt.Sprintf("已逐台确认 %d 台 Proxy，SHA-256 %s", len(done), plan.Digest)}
}
