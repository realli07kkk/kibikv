package main

import (
	"math/rand/v2"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/realli07kkk/kibikv/pkg/telemetry"
)

// 队列只发放短期的核对机会，不储存任务或可重放的命令。
// 每个集群的每个选主版本只创建一个 turn，重新选主后不会复用。
const (
	nodeClaims       = 4
	maxWaitingClaims = 128
	nodeRetrySpacing = 75 * time.Millisecond
)

type workTurn struct {
	grant                           chan struct{}
	queued, running, dirty, retired bool
	rescan                          atomic.Bool
	next                            *workTurn
	since, until                    time.Time
	attempts                        int
	latest                          int64
}

func newWorkTurn() *workTurn { return &workTurn{grant: make(chan struct{}, 1)} }

type reconcileQueue struct {
	mu                                 sync.Mutex
	waiting                            []*workTurn
	first, last                        *workTurn
	deferred                           int
	nextRetry                          time.Time
	running, limit, capacity           int
	merged, retries, overflow, rescans atomic.Int64
	delay                              telemetry.Durations
}

// 由新快照和低频巡检共同唤醒，所有并发修改只在这里合并。
func (q *reconcileQueue) offer(w *workTurn, revision int64, now time.Time) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if w.retired {
		return
	}
	w.latest = max(w.latest, revision)
	if w.queued || w.running {
		q.merged.Add(1)
		if w.running {
			w.dirty = true
		}
	} else {
		q.appendLocked(w, now)
	}
	q.dispatchLocked(now)
}

func (q *reconcileQueue) waitLimit() int {
	if q.capacity == 0 {
		return maxWaitingClaims
	}
	return q.capacity
}
func (q *reconcileQueue) appendLocked(w *workTurn, now time.Time) {
	capacity := q.waitLimit()
	w.queued = true
	w.since = now
	if len(q.waiting) < capacity && q.first == nil {
		q.waiting = append(q.waiting, w)
		return
	}
	// 每个选主版本只有一个溢出标记。不分配额外任务，按首次溢出顺序优先补位。
	// 若只等下一次巡检争抢空位，热集群的 dirty 会一直抢在溢出者前面。
	w.rescan.Store(true)
	q.overflow.Add(1)
	if q.last == nil {
		q.first = w
	} else {
		q.last.next = w
	}
	q.last = w
	q.deferred++
}

func (q *reconcileQueue) unlink(prev, w *workTurn) {
	if prev == nil {
		q.first = w.next
	} else {
		prev.next = w.next
	}
	if q.last == w {
		q.last = prev
	}
	w.next = nil
	q.deferred--
}

func (q *reconcileQueue) eligible(w *workTurn, now time.Time) bool {
	return !now.Before(w.until) && (w.attempts == 0 || !now.Before(q.nextRetry))
}

func (q *reconcileQueue) nextLocked(now time.Time) *workTurn {
	for i, w := range q.waiting {
		if !q.eligible(w, now) {
			continue
		}
		q.waiting = slices.Delete(q.waiting, i, i+1)
		if head := q.first; head != nil {
			q.unlink(nil, head)
			q.waiting = append(q.waiting, head)
		}
		return w
	}
	// 普通队列全在退避时，溢出者仍可直接取得空闲名额。
	var prev *workTurn
	for w := q.first; w != nil; w = w.next {
		if q.eligible(w, now) {
			q.unlink(prev, w)
			return w
		}
		prev = w
	}
	return nil
}

// 慢任务不持有节点核对名额。只限制失败重试的节奏，不延误新工作。
func (q *reconcileQueue) dispatchLocked(now time.Time) {
	limit := q.limit
	if limit == 0 {
		limit = nodeClaims
	}
	for q.running < limit {
		w := q.nextLocked(now)
		if w == nil {
			break
		}
		if w.attempts > 0 {
			q.nextRetry = now.Add(nodeRetrySpacing)
		}
		w.running, w.queued = true, false
		q.running++
		q.delay.Observe(now.Sub(w.since))
		if w.rescan.Swap(false) {
			q.rescans.Add(1)
		}
		w.grant <- struct{}{}
	}
}

func (q *reconcileQueue) lower(w *workTurn) int64 {
	q.mu.Lock()
	defer q.mu.Unlock()
	return w.latest
}
func (q *reconcileQueue) advance(now time.Time) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.dispatchLocked(now)
}

func (q *reconcileQueue) finish(w *workTurn, retry bool, now time.Time) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !w.running {
		return
	}
	w.running = false
	q.running--
	if retry {
		q.retries.Add(1)
		delay := 300 * time.Millisecond << min(w.attempts, 4)
		w.until = now.Add(delay + time.Duration(rand.Int64N(int64(delay/5))))
		w.attempts++
	} else {
		w.attempts = 0
		w.until = time.Time{}
	}
	// 等待者先行，避免热集群在队列满时占走首个名额。
	q.dispatchLocked(now)
	if !w.retired && (w.dirty || retry) {
		q.appendLocked(w, now)
	}
	w.dirty = false
	q.dispatchLocked(now)
}

func (q *reconcileQueue) retire(w *workTurn, now time.Time) {
	q.mu.Lock()
	defer q.mu.Unlock()
	w.retired = true
	if w.queued {
		q.waiting = slices.DeleteFunc(q.waiting, func(x *workTurn) bool { return x == w })
		if w.rescan.Swap(false) {
			var prev *workTurn
			for it := q.first; it != nil; it = it.next {
				if it == w {
					q.unlink(prev, w)
					break
				}
				prev = it
			}
		}
		if head := q.first; head != nil && len(q.waiting) < q.waitLimit() {
			q.unlink(nil, head)
			q.waiting = append(q.waiting, head)
		}
		w.queued = false
	}
	if w.running {
		w.running = false
		q.running--
	}
	w.dirty = false
	q.dispatchLocked(now)
}

func (q *reconcileQueue) collect(s *telemetry.Snapshot) {
	q.mu.Lock()
	depth, active := len(q.waiting)+q.deferred, q.running
	var age time.Duration
	if len(q.waiting) > 0 {
		age = max(0, time.Since(q.waiting[0].since))
	}
	if q.first != nil {
		age = max(age, time.Since(q.first.since))
	}
	q.mu.Unlock()
	s.Gauge("kibikv_core_catalog_reconcile_queued", float64(depth))
	s.Gauge("kibikv_core_catalog_reconcile_active", float64(active))
	s.Gauge("kibikv_core_catalog_reconcile_oldest_seconds", age.Seconds())
	s.Counter("kibikv_core_catalog_reconcile_merged_total", q.merged.Load())
	s.Counter("kibikv_core_catalog_reconcile_retries_total", q.retries.Load())
	s.Counter("kibikv_core_catalog_reconcile_overflow_total", q.overflow.Load())
	s.Counter("kibikv_core_catalog_reconcile_rescans_total", q.rescans.Load())
	s.Durations("kibikv_core_catalog_reconcile_wait_seconds", &q.delay)
}
