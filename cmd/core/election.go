package main

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/models/etcd"
	"github.com/realli07kkk/kibikv/pkg/telemetry"
	"github.com/realli07kkk/kibikv/pkg/topom"
	"github.com/realli07kkk/kibikv/pkg/utils/log"
	"github.com/realli07kkk/kibikv/pkg/utils/tlsconfig"
	"go.opentelemetry.io/otel/attribute"
)

type clusterElection struct {
	ownerSample       atomic.Pointer[condition]
	revisions         revisionBarrier
	dynamic           bool
	published         chan struct{}
	failed, abandoned telemetry.Durations
	workStats         workMetrics
	rejected          featureRejections
	moves             slotMoveMetrics
	taskChannel       string
	n                 *CoreNode
	plan              models.ControlPlan
	config            *topom.Config
	opts              topom.ManagedOptions
	root              consoleauth.Key
	verifier          *consoleauth.Verifier
	control, data     *etcd.Election
	clients           []*etcd.Client
	transport         *http.Transport
	charge            capacity
	ctx               context.Context
	cancel            context.CancelFunc
	done              chan struct{}
	current           atomic.Pointer[tenure]
	status            atomic.Value
	observed          atomic.Pointer[etcd.LeadershipView]
	placement         atomic.Pointer[placementResult]
	capacityReason    atomic.Value
	loss              atomic.Value
	heartbeat         atomic.Int64
	attempts, lost    atomic.Int64
	failovers         topom.FailoverMetrics
	rejectedHA        atomic.Int64
	takeovers         telemetry.Durations
	forwards, unknown atomic.Int64
}

type tenure struct {
	checks          atomic.Pointer[stepConditions]
	turn            *workTurn
	applied         atomic.Int64
	scopes          atomic.Pointer[topom.LeaseScopes]
	work            atomic.Pointer[workSample]
	checkingArchive atomic.Bool
	draining        atomic.Bool
	drainStarted    time.Time // 只由持有 gate 的检查循环读写。
	ha              *topom.FailoverController
	controller      *clusterElection
	ctx             context.Context
	cancel          context.CancelCauseFunc
	born            time.Time
	view            atomic.Pointer[etcd.LeadershipView]
	// gate 串行化所有管理变更和恢复。监督器、续租和对 Master 身份的线性一致读校验从不获取 gate。
	gate                            chan struct{}
	top                             *topom.LeaseView
	lastLease, lastKV, lastProgress atomic.Int64
	leaseOK, kvOK, progressOK       atomic.Bool
	checkPending                    atomic.Bool
	blocker                         atomic.Value
	observing                       bool
	recoveryDone                    sync.Once
	recoveryTime                    atomic.Int64
}

func (n *CoreNode) startElection(client *etcd.Client, connection *etcd.Config, spec clusterSpec, config *topom.Config, opts topom.ManagedOptions) (*clusterElection, error) {
	p, root, auth, err := n.manifest.plan(spec, config, n.etcdID)
	if err != nil {
		return nil, err
	}
	ctrl, err := client.Election(p, auth)
	if err != nil {
		return nil, err
	}
	tlsCfg, err := tlsconfig.CoreClient()
	if err != nil {
		return nil, err
	}
	if (n.tls != nil) != (tlsCfg != nil) {
		return nil, fmt.Errorf("Core peer transport must match listener TLS")
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	tr.TLSClientConfig = tlsCfg
	tr.ResponseHeaderTimeout = 8 * time.Second
	business, err := etcd.New(connection)
	if err != nil {
		return nil, err
	}
	data, err := business.Election(p, auth)
	if err == nil && spec.dynamic && (ctrl.DirectoryRevision() != spec.revision || data.DirectoryRevision() != spec.revision) {
		err = etcd.ErrControlChanged
	}
	if err != nil {
		business.Close()
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	c := &clusterElection{dynamic: spec.dynamic, n: n, taskChannel: spec.HA.TaskChannel, plan: p, config: config, opts: opts, root: root, control: ctrl, data: data,
		verifier:  &consoleauth.Verifier{Root: root.ForCluster(spec.ID, spec.Generation), Product: spec.ID},
		transport: tr, charge: demand(spec), clients: []*etcd.Client{client, business}, ctx: ctx, cancel: cancel, done: make(chan struct{})}
	if spec.dynamic {
		c.published = make(chan struct{})
	}
	c.status.Store("follower")
	c.loss.Store("")
	c.beat()
	go c.run()
	return c, nil
}
func (c *clusterElection) beat() { c.heartbeat.Store(time.Now().UnixNano()) }
func (c *clusterElection) cleanupDeadline() time.Time {
	start := time.Now()
	if c.n.stopping() {
		start = c.n.shutdownAt
	}
	return start.Add(time.Duration(c.plan.DrainTimeout+2) * time.Second)
}
func (c *clusterElection) close() {
	deadline := c.cleanupDeadline()
	c.cancel()
	select {
	case <-c.done:
	case <-time.After(time.Until(deadline)):
		log.Warnf("cluster %s cleanup timed out", c.plan.Name)
	}
	c.transport.CloseIdleConnections()
	for _, client := range c.clients {
		client.Close()
	}
}
func (c *clusterElection) ready() bool { t := c.current.Load(); return t != nil && t.ready() }

func (c *clusterElection) run() {
	defer close(c.done)
	if c.published != nil {
		select {
		case <-c.ctx.Done():
			return
		case <-c.published:
		}
	}
	period := c.plan.Interval()
	for c.ctx.Err() == nil && !c.n.stopping() {
		c.beat()
		ctx, cancel := context.WithTimeout(c.ctx, time.Second)
		v, err := c.control.Observe(ctx)
		cancel()
		c.recordOwner(v, err, time.Now())
		if errors.Is(err, etcd.ErrNoProgress) || errors.Is(err, etcd.ErrControlChanged) {
			c.status.Store("control_changed")
			return
		}
		if err != nil {
			c.status.Store("unavailable")
			pause(c.ctx, period)
			continue
		}
		observed := v
		c.observed.Store(&observed)
		c.status.Store("follower")
		if v.Maintenance == c.n.manifest.NodeID {
			c.status.Store("maintenance")
			pause(c.ctx, period)
			continue
		}
		if v.Term.Epoch != 0 {
			if c.tryRelocation(v) {
				continue
			}
			wait, stop := context.WithTimeout(c.ctx, period)
			c.control.WaitChange(wait, v.Revision)
			stop()
			continue
		}
		delay := time.Duration(rand.Int64N(int64(period / 8)))
		version := c.n.budget.generation()
		preferred := c.n.budget.prefers(c.plan.ID, c.n.manifest.NodeID)
		if c.n.routing.Load() {
			plan := c.runtimePlacement()
			c.placement.Store(&plan)
			if target := plan.Targets[c.plan.ID]; target != "" {
				preferred = target == c.n.manifest.NodeID
			}
		}
		if !preferred {
			delay += period / 3
		}
		if !pause(c.ctx, delay) {
			return
		}
		// 恢复前同时确认数据连接可用，避免只有续租连接可用的节点反复成为 Master。
		ctx, cancel = context.WithTimeout(c.ctx, time.Second)
		candidate, err := c.data.Observe(ctx)
		cancel()
		if err != nil {
			c.status.Store("unavailable")
			pause(c.ctx, period)
			continue
		}
		if candidate.Term.Epoch != 0 || candidate.Maintenance == c.n.manifest.NodeID {
			continue
		}
		// 退避期间其他集群可能已抢占或归还名额，重算后再在同一版本上原子预留。
		if now := c.n.budget.generation(); now != version {
			version = now
			plan := c.runtimePlacement()
			c.placement.Store(&plan)
			if target := plan.Targets[c.plan.ID]; preferred && target != "" && target != c.n.manifest.NodeID {
				continue
			}
		}
		if c.n.stopping() || c.ctx.Err() != nil {
			return
		}
		if reason := c.n.budget.reserveReason(c.charge, version); reason != placementOK {
			c.capacityReason.Store(reason)
			if reason == placementStale {
				continue
			}
			c.status.Store("capacity_exhausted")
			pause(c.ctx, period)
			continue
		}
		c.attempts.Add(1)
		c.status.Store("candidate")
		ctx, cancel = context.WithTimeout(c.ctx, period)
		start := time.Now()
		v, err = c.control.Campaign(ctx, c.n.manifest.NodeID, c.n.boot)
		cancel()
		if err != nil {
			c.failed.Observe(time.Since(start))
			c.n.budget.recovered()
			c.n.budget.release(c.charge)
			if !errors.Is(err, etcd.ErrOccupied) {
				c.status.Store("uncertain")
				pause(c.ctx, period)
			}
			continue
		}
		c.runTenure(v, start)
	}
}

func (c *clusterElection) runTenure(v etcd.LeadershipView, start time.Time) {
	t := &tenure{ha: topom.NewFailoverController(c.plan.Failover, c.n.manifest.platform, &c.failovers), controller: c, gate: make(chan struct{}, 1), born: start}
	if c.plan.Work.Enabled {
		t.turn = newWorkTurn()
	}
	t.ctx, t.cancel = context.WithCancelCause(c.ctx)
	t.view.Store(&v)
	t.blocker.Store("")
	t.progress()
	c.current.Store(t)
	c.recordOwner(v, nil, time.Now())
	c.status.Store("recovering")
	t.supervise()
	if t.recoveryTime.Load() == 0 {
		c.abandoned.Observe(time.Since(start))
	}
	c.current.Store(nil)
	c.n.budget.release(c.charge)
	c.lost.Add(1)
	c.status.Store("backoff")
	c.loss.Store(context.Cause(t.ctx).Error())
	pause(c.ctx, 2*c.plan.Interval())
}

func pause(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (t *tenure) enter(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		return false
	case <-t.ctx.Done():
		return false
	case t.gate <- struct{}{}:
		if t.ctx.Err() == nil && ctx.Err() == nil && !t.controller.n.stopping() {
			return true
		}
		t.leave()
		return false
	}
}
func (t *tenure) leave() { <-t.gate }
func (t *tenure) age(stamp *atomic.Int64) time.Duration {
	return time.Since(t.born) - time.Duration(stamp.Load())
}
func (t *tenure) progress() {
	if t.ctx.Err() != nil {
		return
	}
	if reason := t.expired(); reason != "" {
		t.cancel(errors.New(reason))
		return
	}
	t.lastProgress.Store(int64(time.Since(t.born)))
	t.progressOK.Store(true)
}
func (t *tenure) expired() string {
	limit := t.controller.plan.Limit()
	switch {
	case t.age(&t.lastLease) >= limit:
		return "lease_deadline"
	case t.age(&t.lastKV) >= limit:
		return "kv_deadline"
	case t.age(&t.lastProgress) >= limit:
		return "progress_deadline"
	}
	return ""
}
func (t *tenure) valid() bool {
	if t.controller.n.stopping() {
		return false
	}
	if reason := t.expired(); reason != "" {
		t.cancel(errors.New(reason))
		return false
	}
	return t.ctx.Err() == nil && t.leaseOK.Load() && t.kvOK.Load()
}
func (t *tenure) ready() bool {
	// 直接使用上次成功进展的单调时间。调度器唤醒延迟不能扩大写窗口。
	return t.valid() && t.reportReady()
}

// 读取状态不能撤销 Master 资格，实际提交仍调用 valid 和原子事务。
func (t *tenure) reportReady() bool {
	return !t.controller.n.stopping() && t.ctx.Err() == nil && t.expired() == "" && t.leaseOK.Load() && t.kvOK.Load() && t.age(&t.lastProgress) < 2*t.controller.plan.Interval() && t.progressOK.Load() && t.blocker.Load() == "" && t.view.Load().Term.Phase == models.Ready
}
func (t *tenure) recovered() {
	t.recoveryDone.Do(func() {
		t.controller.n.budget.recovered()
	})
}

func (t *tenure) metadataReady() bool {
	if t.draining.Load() || !t.controller.plan.MetadataWrites {
		return false
	}
	if t.ha == nil {
		return true
	}
	status := t.ha.Status()
	return status == nil || status.Operation == ""
}

func (t *tenure) supervise() {
	c := t.controller
	period := c.plan.Interval()
	var workers sync.WaitGroup
	defer t.recovered()
	// 独立周期、独立截止。旧请求晚到时先检查是否已经超过当前 Master 的续租或自检时限。
	for _, lease := range []bool{true, false} {
		workers.Go(func() {
			for t.ctx.Err() == nil {
				t.confirm(lease)
				if !pause(t.ctx, period) {
					return
				}
			}
		})
	}
	if c.plan.Work.Enabled {
		workers.Go(t.runWork)
	}
	inspectInterval := period
	if c.plan.Failover.EffectiveMode() != models.FailoverOff {
		timings, _ := c.plan.Failover.Timings()
		inspectInterval = min(inspectInterval, timings.Interval)
	}
	ticker := time.NewTicker(min(inspectInterval, period/4, 250*time.Millisecond))
	defer ticker.Stop()
	var checked time.Time
	for t.ctx.Err() == nil {
		c.beat()
		if reason := t.expired(); reason != "" {
			t.cancel(errors.New(reason))
			break
		}
		if t.valid() && time.Since(checked) >= inspectInterval && t.checkPending.CompareAndSwap(false, true) {
			checked = time.Now()
			workers.Go(func() { defer t.checkPending.Store(false); t.inspect() })
		}
		if t.age(&t.lastProgress) >= 2*period {
			t.progressOK.Store(false)
		}
		select {
		case <-t.ctx.Done():
		case <-ticker.C:
		}
	}
	// 先撤销续租和写入资格，清理慢不影响其他集群。该实例未清干净不得重新参与选主。
	c.status.Store("demoting")
	workers.Wait()
	t.gate <- struct{}{}
	defer t.leave()
	if t.top != nil {
		t.top.Close()
	}
	if c.ctx.Err() != nil {
		// HTTP 可能仍在收尾。等待旧工作、串行通道和资源清理不能延后集群的最终截止。
		deadline := c.cleanupDeadline()
		now := time.Now()
		if !now.Before(deadline) {
			log.Warnf("cluster %s shutdown release unconfirmed, epoch=%d, cleanup deadline exceeded", c.plan.Name, t.view.Load().Term.Epoch)
			return
		}
		if limit := now.Add(time.Second); limit.Before(deadline) {
			deadline = limit
		}
		ctx, stop := context.WithDeadline(context.Background(), deadline)
		defer stop()
		if err := c.control.Release(ctx, t.view.Load().Term); err != nil {
			// 结果不明时只能核对原任，不替新任发起再次释放。
			log.Warnf("cluster %s shutdown release unconfirmed, epoch=%d", c.plan.Name, t.view.Load().Term.Epoch)
		}
	}
}

func (t *tenure) confirm(lease bool) {
	c := t.controller
	if reason := t.expired(); reason != "" {
		t.cancel(errors.New(reason))
		return
	}
	observed := time.Since(t.born)
	ctx, stop := context.WithTimeout(t.ctx, time.Second)
	defer stop()
	v := t.view.Load()
	var err error
	if lease {
		err = c.control.Renew(ctx, v.Term)
	} else {
		var actual etcd.LeadershipView
		actual, err = c.data.Observe(ctx)
		if t.ctx.Err() == nil && c.current.Load() == t {
			c.recordOwner(actual, err, time.Now())
		}
		if err == nil && !actual.Term.SameOwner(v.Term) {
			err = etcd.ErrNotLeader
		}
		if err == nil && actual.Term.Mod != v.Term.Mod {
			// 发布与复核并发时允许看到同一身份的下一阶段。写入仍要求已确认的精确 mod_revision。
			if latest := t.view.Load(); latest.Term.Mod != actual.Term.Mod {
				t.kvOK.Store(false)
				return
			}
		}
	}
	if t.ctx.Err() != nil {
		return
	}
	if errors.Is(err, etcd.ErrNotLeader) || errors.Is(err, etcd.ErrControlChanged) || errors.Is(err, etcd.ErrNoProgress) {
		t.cancel(errors.New("ownership_changed"))
		return
	}
	if reason := t.expired(); reason != "" {
		t.cancel(errors.New(reason))
		return
	}
	if err != nil {
		t.progressOK.Store(false)
	}
	if lease {
		if err == nil {
			t.lastLease.Store(int64(observed))
		}
		t.leaseOK.Store(err == nil)
	} else {
		if err == nil {
			t.lastKV.Store(int64(observed))
		}
		t.kvOK.Store(err == nil)
	}
}

func (t *tenure) inspect() {
	c := t.controller
	ctx, cancel := context.WithTimeout(t.ctx, max(15*time.Second, 3*c.plan.Limit()))
	defer cancel()
	if !t.enter(ctx) {
		return
	}
	defer t.leave()
	if !t.valid() {
		return
	}
	v := t.view.Load()
	snap, err := c.currentSnapshot(ctx, v.Term, 0)
	if err != nil {
		t.progressOK.Store(false)
		if errors.Is(err, etcd.ErrNotLeader) || errors.Is(err, etcd.ErrNoProgress) || errors.Is(err, etcd.ErrControlChanged) {
			t.cancel(err)
		} else if errors.Is(err, etcd.ErrUnsafe) && t.valid() {
			// 已确认的持久故障可持续诊断。反复选主无法修复损坏的归属或超限快照。
			t.scopes.Store(nil)
			t.blocker.Store("snapshot_or_binding_invalid")
			if v.Term.Phase != models.RecoveryOnly && !t.publish(v, models.RecoveryOnly) {
				return
			}
			c.status.Store(models.RecoveryOnly)
			t.progress()
			t.recovered()
		}
		return
	}
	if c.plan.Work.Enabled && v.Term.Phase != models.Ready {
		changed, recoverErr := c.data.RecoverWork(ctx, v.Term, snap, t.valid)
		if changed {
			snap, recoverErr = c.currentSnapshot(ctx, v.Term, 0)
		}
		if recoverErr != nil {
			if errors.Is(recoverErr, etcd.ErrUnsafe) {
				t.scopes.Store(nil)
				t.blocker.Store("task_record_invalid")
				if v.Term.Phase != models.RecoveryOnly && !t.publish(v, models.RecoveryOnly) {
					return
				}
				c.status.Store(models.RecoveryOnly)
				t.progress()
				t.recovered()
			}
			t.progressOK.Store(false)
			return
		}
	}
	t.draining.Store(snap.Quiescing(v.Term.NodeID))
	if !t.draining.Load() {
		t.drainStarted = time.Time{}
	}
	if t.draining.Load() {
		if t.drainStarted.IsZero() {
			t.drainStarted = time.Now()
		}
		outcome, err := c.data.FinishHandoff(ctx, v.Term, snap, t.valid)
		if err != nil {
			if errors.Is(err, models.ErrResultUnknown) {
				t.cancel(errors.New("handoff_unconfirmed"))
			}
			t.progressOK.Store(false)
			return
		}
		switch outcome {
		case "step_down", "maintenance", "handoff_timeout":
			t.cancel(errors.New(outcome))
		case "waiting":
			// 等待只保留在途任务的回写权，独立的排空截止不会因重复读取而延长。
			if time.Since(t.drainStarted) >= time.Duration(c.plan.DrainTimeout)*time.Second {
				t.cancel(errors.New("maintenance_drain_timeout"))
				return
			}
			t.progress()
		default:
			t.draining.Store(false)
			t.progress()
		}
		return
	}
	var routes topom.RouteProgress
	var restricted *topom.LeaseScopes
	if t.top == nil {
		t.top, err = topom.NewLeaseView(c.config, c.opts, v.Model, snap)
	}
	blocker := ""
	if err != nil {
		blocker = "invalid_runtime"
	} else if err = t.top.Refresh(snap, v.Term); err != nil {
		errors.As(err, &restricted)
		blocker = err.Error()
	} else {
		t.appliedRevision(snap.Revision())
	}
	if c.plan.Work.Enabled {
		if err := t.sampleWork(snap); err != nil {
			blocker = "task_record_invalid"
		} else if w := t.work.Load(); t.turn != nil && t.ready() && !t.draining.Load() && w.due > 0 && w.due <= time.Now().Unix() {
			c.n.claims.offer(t.turn, snap.Revision(), time.Now())
		}
	}
	if blocker == "" && t.tryReleaseCapacity(ctx, v, snap) {
		return
	}
	if blocker == "" && v.Term.Phase == models.Degraded {
		if !t.valid() || !t.publish(v, models.Recovering) {
			return
		}
		// 阶段更新会改变锁版本。本轮不能带旧快照继续执行。
		t.scopes.Store(nil)
		t.progress()
		return
	}
	if blocker == "" {
		f, err := snap.Failover()
		if err != nil {
			blocker = "failover_record_invalid"
		} else {
			blocker = t.ha.Step(ctx, t.top, v.Term, f, t.valid, func(group *models.Group) (int64, error) {
				if group.Failover == nil {
					return c.data.RetireFailover(ctx, v.Term, snap, c.n.manifest.platform, t.valid)
				}
				return c.data.AdvanceFailover(ctx, v.Term, snap, group, t.valid)
			})
		}
	}
	if blocker == "" {
		// 未完成再次探测时维持受限阶段，避免失联入口反复触发阶段切换。
		prepare := func() (models.Term, bool) {
			if v.Term.Phase == models.RecoveryOnly || v.Term.Phase == models.Degraded {
				if !t.valid() || !t.publish(v, models.Recovering) {
					return models.Term{}, false
				}
				v = t.view.Load()
			}
			return v.Term, true
		}
		record := func(actual *models.Proxy, digest string) error {
			if v.Term.Phase == models.Ready {
				return nil
			}
			return c.data.ConfirmAdmission(ctx, v.Term, snap, actual, digest, t.valid)
		}
		// 本轮只在目标身份、入口围栏或准入回执通过时推进。迟到回执不能跨越本轮总截止。
		valid := func() bool { return ctx.Err() == nil && t.valid() }
		checkpoint := func() {
			if valid() {
				t.progress()
			}
		}
		if err = t.top.ReconcileRoutes(ctx, v.Term, valid, checkpoint, prepare, record, &routes); err != nil {
			blocker = err.Error()
		}
	}
	if !t.valid() || ctx.Err() != nil {
		return
	}
	t.blocker.Store(blocker)
	desired := models.Ready
	if blocker != "" {
		desired = models.RecoveryOnly
		t.progressOK.Store(false)
	}
	if restricted != nil && blocker == restricted.Error() {
		desired = models.Degraded
	} else {
		restricted = nil
	}
	t.scopes.Store(restricted)
	if v.Term.Phase != desired && !t.publish(v, desired) {
		return
	}
	if desired == models.Ready && !t.observing {
		elapsed := time.Since(t.born)
		t.recoveryTime.Store(int64(elapsed))
		c.takeovers.Observe(elapsed)
		t.top.Observe()
		t.observing = true
	}
	c.status.Store(desired)
	t.progress()
	t.recordChecks(routes, blocker, snap.Revision(), time.Now())
	t.recovered()
}
func (t *tenure) publish(v *etcd.LeadershipView, phase string) bool {
	t.progressOK.Store(false)
	ctx, cancel := context.WithTimeout(t.ctx, time.Second)
	defer cancel()
	next, err := t.controller.control.Publish(ctx, *v, phase)
	if err != nil {
		t.cancel(errors.New("phase_uncertain"))
		return false
	}
	t.view.Store(&next)
	return true
}

func (c *clusterElection) collect(s *telemetry.Snapshot) {
	attrs := []attribute.KeyValue{attribute.String("kibikv.product", c.plan.Name), attribute.String("cluster_id", c.plan.ID)}
	var ready, blocked, writable, exhausted, moving float64
	if c.status.Load() == "capacity_exhausted" {
		exhausted = 1
	}
	if t := c.current.Load(); t != nil {
		if t.ready() {
			ready = 1
			if t.metadataReady() {
				writable = 1
			}
		}
		if b := t.blocker.Load(); b == "slot_move_in_progress" {
			moving = 1
		} else if b != "" {
			blocked = 1
		}
		t.collectRoutes(s, attrs, time.Now())
		s.Gauge("kibikv_core_progress_age_seconds", t.age(&t.lastProgress).Seconds(), attrs...)
		if t.lastKV.Load() > 0 {
			s.Gauge("kibikv_core_ownership_age_seconds", t.age(&t.lastKV).Seconds(), attrs...)
		}
		if t.lastLease.Load() > 0 {
			s.Gauge("kibikv_core_lease_remaining_seconds", max(0, (c.plan.Limit()-t.age(&t.lastLease)).Seconds()), attrs...)
			s.Gauge("kibikv_core_lease_ack_age_seconds", t.age(&t.lastLease).Seconds(), attrs...)
		}
	}
	if c.plan.Failover.EffectiveMode() != models.FailoverOff {
		var ha *topom.FailoverController
		if t := c.current.Load(); t != nil {
			ha = t.ha
		}
		c.failovers.Collect(s, ha, attrs)
	}
	var draining float64
	if c.status.Load() == "reserving_capacity" {
		draining = 1
	}
	var groups, slots, proxies int
	if t := c.current.Load(); t != nil {
		if t.draining.Load() {
			draining = 1
		}
		if x := t.scopes.Load(); x != nil {
			groups, slots, proxies = len(x.Groups), len(x.Slots), len(x.Proxies)
		}
	}
	for _, v := range []struct {
		name  string
		count int
	}{{"group", groups}, {"slot", slots}, {"proxy", proxies}} {
		s.Gauge("kibikv_core_blocked_resources", float64(v.count), append(attrs, attribute.String("resource_type", v.name))...)
	}
	s.Gauge("kibikv_core_handoff_pending", draining, attrs...)
	s.Durations("kibikv_core_takeover_incomplete_duration_seconds", &c.failed, append(attrs, attribute.String("result", "failed"))...)
	s.Durations("kibikv_core_takeover_incomplete_duration_seconds", &c.abandoned, append(attrs, attribute.String("result", "abandoned"))...)
	s.Counter("kibikv_core_failover_legacy_rejected_total", c.rejectedHA.Load(), attrs...)
	if c.plan.Work.Enabled {
		c.collectWork(s, attrs)
	}
	c.rejected.collect(s, attrs)
	c.revisions.collect(s, attrs)
	s.Gauge("kibikv_core_capacity_exhausted", exhausted, attrs...)
	s.Gauge("kibikv_core_metadata_write_ready", writable, attrs...)
	s.Gauge("kibikv_core_leader_ready", ready, attrs...)
	s.Gauge("kibikv_core_recovery_blocked", blocked, attrs...)
	s.Counter("kibikv_core_election_attempts_total", c.attempts.Load(), attrs...)
	s.Counter("kibikv_core_leadership_losses_total", c.lost.Load(), attrs...)
	s.Counter("kibikv_core_forward_total", c.forwards.Load(), attrs...)
	s.Gauge("kibikv_core_slot_move_active", moving, attrs...)
	for _, v := range []struct {
		name  string
		count int64
	}{
		{"committed", c.moves.done.Load()}, {"aborted", c.moves.aborted.Load()}, {"review", c.moves.review.Load()},
	} {
		s.Counter("kibikv_core_slot_moves_total", v.count, append(attrs, attribute.String("result", v.name))...)
	}
	s.Counter("kibikv_core_slot_copy_cleanup_errors_total", c.moves.cleanup.Load(), attrs...)

	s.Counter("kibikv_core_write_outcome_unknown_total", c.unknown.Load(), attrs...)
	s.Durations("kibikv_core_takeover_duration_seconds", &c.takeovers, attrs...)
}
