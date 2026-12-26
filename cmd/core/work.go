package main

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/models/etcd"
	"github.com/realli07kkk/kibikv/pkg/ops"
	"github.com/realli07kkk/kibikv/pkg/telemetry"
	"go.opentelemetry.io/otel/attribute"
)

type workMetrics struct {
	claimed, sent, finished, refused atomic.Int64
}
type workSample struct {
	revision                          int64
	queued, running, review, delivery int
	due                               int64
}

func (t *tenure) sampleWork(snap *etcd.Snapshot) error {
	w, err := snap.Work()
	if err != nil {
		return err
	}
	q, r, u, n := w.Counts()
	x := &workSample{revision: snap.Revision(), queued: q, running: r, review: u, delivery: n}
	if w.CanTake(time.Now().Unix(), t.view.Load().Term) {
		x.due = 1
	}
	for _, d := range w.Definitions {
		if d.State == ops.Queued && (x.due == 0 || d.Due < x.due) {
			x.due = d.Due
		}
	}
	t.work.Store(x)
	return nil
}
func (c *clusterElection) collectWork(s *telemetry.Snapshot, attrs []attribute.KeyValue) {
	m := &c.workStats
	for _, e := range []struct {
		kind  string
		value int64
	}{{"claimed", m.claimed.Load()}, {"submitted", m.sent.Load()}, {"finished", m.finished.Load()}, {"capacity", m.refused.Load()}} {
		s.Counter("kibikv_core_task_transitions_total", e.value, append(attrs, attribute.String("result", e.kind))...)
	}
	if t := c.current.Load(); t != nil {
		if x := t.work.Load(); x != nil {
			s.Gauge("kibikv_core_tasks_queued", float64(x.queued), attrs...)
			s.Gauge("kibikv_core_tasks_running", float64(x.running), attrs...)
			s.Gauge("kibikv_core_tasks_review", float64(x.review), attrs...)
			s.Gauge("kibikv_core_task_deliveries_pending", float64(x.delivery), attrs...)
		}
	}
}

// 所有控制面写入经过同一 gate。文件、HTTP 和探测在 gate 外运行。
// 失去 Master 身份时先取消上下文，等工作协程退出后再关闭视图。
func (t *tenure) runWork() {
	limit := t.controller.plan.Work.Parallel
	slots := make(chan struct{}, limit)
	tick := time.NewTicker(300 * time.Millisecond)
	defer tick.Stop()
	var workers sync.WaitGroup
	defer workers.Wait()
	q := &t.controller.n.claims
	defer func() { q.retire(t.turn, time.Now()) }()
	for {
		select {
		case <-t.ctx.Done():
			return
		case now := <-tick.C:
			if !t.ready() || t.draining.Load() || len(slots) == limit {
				continue
			}
			sample := t.work.Load()
			if sample != nil && (t.turn.rescan.Load() || sample.due != 0 && sample.due <= now.Unix()) {
				q.offer(t.turn, sample.revision, now)
			} else {
				// 退避到期也必须能推进，哪怕这次样本没有新工作。
				q.advance(now)
			}
		case <-t.turn.grant:
			if t.ctx.Err() != nil {
				return
			}
			if !t.ready() || t.draining.Load() || len(slots) == limit {
				q.finish(t.turn, false, time.Now())
				continue
			}
			ticket, term, err := t.claimTask(q.lower(t.turn))
			retry := err != nil && !errors.Is(err, models.ErrResultUnknown) && !errors.Is(err, etcd.ErrNotLeader) && !errors.Is(err, etcd.ErrUnsafe)
			q.finish(t.turn, retry, time.Now())
			if err != nil {
				if errors.Is(err, ops.ErrWorkFull) {
					t.controller.workStats.refused.Add(1)
				}
				if errors.Is(err, models.ErrResultUnknown) {
					t.cancel(errors.New("task_claim_unknown"))
				}
				continue
			}
			if ticket == nil {
				continue
			}
			slots <- struct{}{}
			workers.Go(func() { defer func() { <-slots }(); t.executeTask(term, *ticket) })
		}
	}
}
func (t *tenure) claimTask(minRevision int64) (*ops.Ticket, models.Term, error) {
	c := t.controller
	ctx, cancel := context.WithTimeout(t.ctx, min(2*time.Second, c.plan.Limit()/2))
	defer cancel()
	if !t.enter(ctx) {
		return nil, models.Term{}, ctx.Err()
	}
	defer t.leave()
	term := t.view.Load().Term
	if !t.ready() || t.draining.Load() || t.top == nil {
		return nil, term, etcd.ErrNotLeader
	}
	snap, err := c.currentSnapshot(ctx, term, minRevision)
	if err != nil {
		return nil, term, err
	}
	if err = t.sampleWork(snap); err != nil {
		return nil, term, err
	}
	if snap.Quiescing(term.NodeID) || snapBlocked(snap, term) || t.top.Refresh(snap, term) != nil {
		return nil, term, etcd.ErrUnsafe
	}
	x, err := c.data.ClaimTask(ctx, term, snap, t.ready)
	if err != nil || x == nil {
		return nil, term, err
	}
	if !x.Delivery {
		c.workStats.claimed.Add(1)
		snap, err = c.currentSnapshot(ctx, term, 0)
		if err == nil {
			x, err = c.data.SubmitTask(ctx, term, snap, *x, t.ready)
		}
		if err != nil {
			// 已领取的记录由接班人核对，禁止在同一轮猜测第二次提交是否送达。
			t.cancel(errors.New("task_submission_unconfirmed"))
			return nil, term, err
		}
	}
	c.workStats.sent.Add(1)
	return x, term, nil
}

func snapBlocked(s *etcd.Snapshot, term models.Term) bool {
	f, err := s.Failover()
	if err != nil || f != nil {
		return true
	}
	l, err := s.Operations()
	if err != nil {
		return true
	}
	for _, x := range l.Entries {
		if x.NeedsReview(term.Epoch) {
			return true
		}
	}
	return false
}
func (t *tenure) executeTask(term models.Term, x ops.Ticket) {
	c := t.controller
	ctx, cancel := context.WithTimeout(t.ctx, 5*time.Minute)
	defer cancel()
	valid := func() bool { return t.ready() && t.view.Load().Term == term }
	permit := func() bool {
		if !valid() || ctx.Err() != nil {
			return false
		}
		q, stop := context.WithTimeout(ctx, time.Second)
		defer stop()
		return c.data.CheckTask(q, term, x) == nil && valid()
	}
	result := ops.Completion{State: ops.Review}
	if x.Delivery {
		for _, channel := range c.config.AlertChannels {
			if channel.Name == c.taskChannel && permit() && channel.SendTask(ctx, term.ID, term.Generation, x.ID, x.Kind, x.State, x.At) {
				result.State = ops.Succeeded
			}
		}
	} else {
		result = t.top.RunShared(ctx, x, permit)
	}
	if ctx.Err() != nil {
		result = ops.Completion{State: ops.Review}
	}
	if t.ctx.Err() != nil {
		return
	}
	deadline, stop := context.WithTimeout(t.ctx, 2*time.Second)
	defer stop()
	if !t.enter(deadline) {
		t.cancel(errors.New("task_finish_unconfirmed"))
		return
	}
	defer t.leave()
	if !valid() {
		t.cancel(errors.New("task_finish_unconfirmed"))
		return
	}
	snap, err := c.currentSnapshot(deadline, term, 0)
	if err == nil {
		err = c.data.FinishTask(deadline, term, snap, x, result, valid)
	}
	if err != nil {
		t.cancel(errors.New("task_finish_unconfirmed"))
		return
	}
	c.workStats.finished.Add(1)
}
