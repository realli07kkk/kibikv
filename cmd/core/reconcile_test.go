package main

import (
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

func takeTurn(t *testing.T, w *workTurn) {
	t.Helper()
	select {
	case <-w.grant:
	default:
		t.Fatal("turn was not granted")
	}
}
func TestSharedReconcileFairness(t *testing.T) {
	q := reconcileQueue{limit: 1}
	now := time.Unix(100, 0)
	a, b, c := newWorkTurn(), newWorkTurn(), newWorkTurn()
	q.offer(a, 1, now)
	takeTurn(t, a)
	var changes sync.WaitGroup
	for i := range 100 {
		changes.Go(func() { q.offer(a, int64(i+2), now) })
	}
	changes.Wait()
	q.offer(b, 1, now)
	q.offer(c, 1, now)
	if len(a.grant) != 0 || len(q.waiting) != 2 || q.running != 1 || q.merged.Load() != 100 {
		t.Fatal("concurrent duplicate or lost merge")
	}
	q.finish(a, false, now)
	takeTurn(t, b)
	q.finish(b, false, now)
	takeTurn(t, c)
	q.finish(c, false, now)
	takeTurn(t, a)
	if q.lower(a) != 101 {
		t.Fatal("lost newest version")
	}
	q.finish(a, false, now)
	if len(q.waiting) != 0 || q.running != 0 {
		t.Fatal("extra wakeup")
	}
	q.offer(a, 102, now)
	takeTurn(t, a)
	q.finish(a, true, now)
	q.offer(b, 2, now)
	takeTurn(t, b)
	if len(a.grant) != 0 || q.retries.Load() != 1 {
		t.Fatal("retry occupied a worker")
	}
	q.finish(b, false, now)
	q.offer(a, 103, a.until)
	takeTurn(t, a)
	q.finish(a, false, now.Add(time.Second))
	if q.lower(a) != 103 || a.attempts != 0 || !a.until.IsZero() {
		t.Fatal("retry lost work or backoff")
	}
	q.retire(a, now)
	q.offer(a, 104, now)
	if len(a.grant) != 0 || q.running != 0 {
		t.Fatal("retired turn resumed")
	}
}
func TestSharedReconcileBounded(t *testing.T) {
	q := reconcileQueue{limit: 2, capacity: 1}
	now := time.Unix(100, 0)
	a, b, c, d := newWorkTurn(), newWorkTurn(), newWorkTurn(), newWorkTurn()
	for _, w := range []*workTurn{a, b, c, d} {
		q.offer(w, 1, now)
	}
	if q.running != 2 || len(q.waiting) != 1 || q.deferred != 1 || !d.rescan.Load() || q.overflow.Load() != 1 {
		t.Fatal("unbounded queue")
	}
	q.offer(d, 2, now)
	q.retire(c, now)
	q.retire(a, now)
	takeTurn(t, d)
	if d.rescan.Load() || q.deferred != 0 || q.rescans.Load() != 1 || q.running != 2 || q.lower(d) != 2 {
		t.Fatal("rescan not granted")
	}
	q.finish(d, false, now)
	q.retire(b, now)
	if q.running != 0 || len(q.waiting) != 0 {
		t.Fatal("leaked grant")
	}
}
func TestSharedReconcileCompletionRace(t *testing.T) {
	for range 50 {
		q := reconcileQueue{limit: 1}
		w := newWorkTurn()
		now := time.Now()
		q.offer(w, 1, now)
		takeTurn(t, w)
		var wg sync.WaitGroup
		wg.Go(func() { q.offer(w, 2, now) })
		wg.Go(func() { q.finish(w, false, now) })
		wg.Wait()
		takeTurn(t, w)
		if q.lower(w) != 2 || q.running != 1 {
			t.Fatal("lost completion wake")
		}
		q.retire(w, now)
	}
}

// 持续给运行者补发更新，不依赖退役或队列自然清空。等待补位的集群必须在一轮内获得机会。
func TestSharedReconcileHotOverflow(t *testing.T) {
	q := reconcileQueue{limit: 1, capacity: 1}
	now := time.Unix(10, 0)
	a, b, c := newWorkTurn(), newWorkTurn(), newWorkTurn()
	for _, w := range []*workTurn{a, b, c} {
		q.offer(w, 1, now)
	}
	for i, w := range []*workTurn{a, b, c, a, b, c} {
		takeTurn(t, w)
		now = now.Add(10 * time.Millisecond)
		q.offer(w, int64(i+2), now)
		q.finish(w, false, now)
		if len(q.waiting) > 1 || q.running != 1 {
			t.Fatal("exceeded node budget")
		}
	}
	for _, w := range []*workTurn{b, c, a} {
		q.retire(w, now)
	}
	if q.running != 0 || len(q.waiting) != 0 || q.first != nil || q.last != nil || q.deferred != 0 {
		t.Fatal("stale turn")
	}
}

func TestSharedReconcileNodeRetries(t *testing.T) {
	q := reconcileQueue{limit: 2, capacity: 1}
	a, b, c := newWorkTurn(), newWorkTurn(), newWorkTurn()
	now := time.Unix(100, 0)
	for _, w := range []*workTurn{a, b} {
		q.offer(w, 1, now)
		takeTurn(t, w)
	}
	for _, w := range []*workTurn{a, b} {
		q.finish(w, true, now)
	}
	q.offer(c, 1, now)
	takeTurn(t, c)
	q.finish(c, false, now)
	now = now.Add(time.Second)
	q.advance(now)
	takeTurn(t, a)
	if len(b.grant) != 0 {
		t.Fatal("retry burst")
	}
	q.offer(c, 2, now)
	takeTurn(t, c)
	q.finish(c, false, now)
	q.advance(now.Add(nodeRetrySpacing))
	takeTurn(t, b)
	q.retire(a, now)
	q.retire(b, now)
}

// 重放原 runWork 对每个到期 tick 直接读快照的分支，以及同一失败窗口下的队列分支。
// 两边都访问本机真实 etcd。失败发生在读取后，时间轴由测试控制，不比较机器耗时。
func TestSharedReconcileReadComparison(t *testing.T) {
	f := newHA(t, 1, nil)
	election := f.elections[0]
	v, err := election.Campaign(t.Context(), "a", uuid.NewString())
	mustNode(t, err)
	defer election.Release(t.Context(), v.Term)
	c := clusterElection{data: election}
	base := time.Now()
	const tick = 300 * time.Millisecond
	recovered := base.Add(750 * time.Millisecond)
	var direct, queued int
	var last, applied int64
	for now := base; ; now = now.Add(tick) {
		snap, err := election.Snapshot(t.Context(), v.Term, 0)
		mustNode(t, err)
		direct++
		last = snap.Revision()
		if !now.Before(recovered) {
			break
		}
	}
	q := reconcileQueue{limit: 1, capacity: 1}
	turn := newWorkTurn()
	var oldest time.Duration
	var peak int
	for now := base; now.Before(base.Add(3 * time.Second)); now = now.Add(tick) {
		q.offer(turn, last, now)
		if len(turn.grant) == 0 {
			peak = max(peak, len(q.waiting)+q.deferred)
			continue
		}
		takeTurn(t, turn)
		oldest = max(oldest, now.Sub(turn.since))
		snap, err := c.currentSnapshot(t.Context(), v.Term, q.lower(turn))
		mustNode(t, err)
		queued++
		applied = snap.Revision()
		retry := now.Before(recovered)
		q.finish(turn, retry, now)
		if !retry {
			break
		}
	}
	if applied != last || direct != 4 || queued >= direct || queued != 3 || q.running != 0 || len(q.waiting) != 0 || q.deferred != 0 || peak != 1 || oldest < 2*tick || oldest > 3*tick {
		t.Fatal("retry convergence", direct, queued, last, applied, peak, oldest)
	}
	t.Logf("同一恢复窗口，直接读 %d，排队后读 %d，峰值等待 %d，合成时间轴最长等待 %s，最终版本 %d", direct, queued, peak, oldest, last)
}

func TestSharedReconcileOverflowExport(t *testing.T) {
	q := reconcileQueue{limit: 1, capacity: 1}
	a, b, c := newWorkTurn(), newWorkTurn(), newWorkTurn()
	base := time.Now().Add(-3 * time.Second)
	q.offer(a, 1, base)
	takeTurn(t, a)
	q.offer(b, 1, base)
	q.offer(c, 1, base.Add(time.Second))
	for i := range 100 {
		q.offer(c, int64(i+2), base.Add(time.Second))
	}
	check := func(n, active int, wantAge time.Duration) {
		t.Helper()
		r := nodeSnapshot(t, q.collect)
		checkCoreGauge(t, r, "catalog_reconcile_queued", float64(n))
		checkCoreGauge(t, r, "catalog_reconcile_active", float64(active))
		oldest := r.Metrics["kibikv_core_catalog_reconcile_oldest_seconds"].GetGauge().GetDataPoints()
		if len(oldest) != 1 || oldest[0].GetAsDouble() < wantAge.Seconds() || n == 0 && oldest[0].GetAsDouble() != 0 {
			t.Fatal("bad oldest wait", oldest)
		}
		if r.Sum("kibikv_core_catalog_reconcile_overflow_total") != 1 || r.Sum("kibikv_core_catalog_reconcile_merged_total") != 100 {
			t.Fatal("overflow not measured")
		}
		if n == 0 && r.Sum("kibikv_core_catalog_reconcile_rescans_total") != 1 {
			t.Fatal("missed rescan")
		}
	}
	check(2, 1, 3*time.Second)
	q.finish(a, false, base.Add(2*time.Second))
	takeTurn(t, b)
	check(1, 1, 2*time.Second)
	q.finish(b, false, base.Add(3*time.Second))
	takeTurn(t, c)
	if q.lower(c) != 101 {
		t.Fatal("overflow lost last version")
	}
	q.finish(c, false, base.Add(3*time.Second))
	check(0, 0, 0)
}
