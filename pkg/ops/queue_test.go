package ops

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/utils/localstate"
)

func stateOf(q *Queue, id string) Task {
	for _, x := range q.Snapshot().Tasks {
		if x.ID == id {
			return x
		}
	}
	return Task{}
}
func await(t *testing.T, q *Queue, id, state string) Task {
	t.Helper()
	end := time.Now().Add(4 * time.Second)
	for time.Now().Before(end) {
		if x := stateOf(q, id); x.State == state {
			return x
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("state", id, state, stateOf(q, id))
	return Task{}
}
func TestTaskSchedulingAndConflict(t *testing.T) {
	var count atomic.Int32
	started := make(chan string, 4)
	release := make(chan struct{})
	q, e := Open(t.TempDir(), "demo", 2, func(ctx context.Context, x Spec, r Report) Result {
		count.Add(1)
		r(30, "working")
		started <- x.Targets[0]
		select {
		case <-ctx.Done():
			r(40, "cleanup")
			return Result{Canceled, "stopped"}
		case <-release:
			return Result{Succeeded, "ok"}
		}
	}, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer q.Stop()
	now := time.Now().Unix()
	for i, id := range []string{"task-000", "task-001", "task-002", "task-003"} {
		x := Change{Action: "create", ID: id, Spec: &Spec{Kind: Probe, At: now + 5, Targets: []string{[]string{"a", "a", "b", "c"}[i]}}}
		if e := q.Apply(x, "user", now); e != nil {
			t.Fatal(e)
		}
		if e := q.Apply(x, "user", now); e != nil {
			t.Fatal("duplicate", e)
		}
		if e := q.Apply(x, "other", now); e == nil {
			t.Fatal("id conflict")
		}
	}
	q.Tick(now)
	if stateOf(q, "task-000").State != Queued {
		t.Fatal("ran early")
	}
	q.Tick(now + 5)
	for range 2 {
		select {
		case <-started:
		case <-time.After(time.Second):
			t.Fatal("not started")
		}
	}
	q.Tick(now + 6)
	if count.Load() != 2 || stateOf(q, "task-001").State != Queued || stateOf(q, "task-003").State != Queued {
		t.Fatal("conflict/limit")
	}
	for _, id := range []string{"task-000", "task-003"} {
		x := stateOf(q, id)
		if q.Apply(Change{Action: "cancel", ID: id, Version: x.Version - 1}, "admin", now) == nil {
			t.Fatal("stale update")
		}
		if e := q.Apply(Change{Action: "cancel", ID: id, Version: x.Version}, "admin", now); e != nil {
			t.Fatal(e)
		}
		done := await(t, q, id, Canceled)
		if id == "task-000" && (len(done.Log) < 2 || done.Log[len(done.Log)-2].Message != "cleanup") {
			t.Fatal("缺少取消时的清理日志", done.Log)
		}
	}
	close(release)
	q.Tick(now + 6)
	await(t, q, "task-001", Succeeded)
	await(t, q, "task-002", Succeeded)
}

func TestTaskRetryAndTruncation(t *testing.T) {
	var count, events atomic.Int32
	q, e := Open(t.TempDir(), "prod", 1, func(ctx context.Context, s Spec, report Report) Result {
		if count.Add(1) <= 2 {
			return Result{Failed, "unavailable"}
		}
		for i := range 90 {
			report(i, "progress")
		}
		return Result{Succeeded, "done"}
	}, func(_, _, _ string) { events.Add(1) })
	if e != nil {
		t.Fatal(e)
	}
	defer q.Stop()
	now := time.Now().Unix()
	cmd := Change{Action: "create", ID: "task-retry", Spec: &Spec{Kind: Health, Retries: 1}}
	if e = q.Apply(cmd, "user", now); e != nil {
		t.Fatal(e)
	}
	q.Tick(now)
	x := await(t, q, cmd.ID, Queued)
	if x.Due < now+5 || x.Attempt != 1 {
		t.Fatal(x)
	}
	q.Tick(x.Due)
	x = await(t, q, cmd.ID, Failed)
	if q.Apply(Change{Action: "retry", ID: x.ID, Version: x.Version}, "admin", now) != nil {
		t.Fatal("retry")
	}
	q.Tick(now)
	x = await(t, q, cmd.ID, Succeeded)
	if x.Attempt != 3 || len(x.Log) != maxLog || events.Load() != 2 {
		t.Fatal(x, events.Load())
	}
	x.Log[0].Message = "mutated"
	if stateOf(q, x.ID).Log[0].Message == "mutated" {
		t.Fatal("shared snapshot")
	}
}

func TestTaskCreateReplayAfterRestart(t *testing.T) {
	dir := t.TempDir()
	run := func(context.Context, Spec, Report) Result { return Result{Succeeded, "ok"} }
	q, e := Open(dir, "demo", 1, run, nil)
	if e != nil {
		t.Fatal(e)
	}
	c := Change{Action: "create", ID: "health-01", Spec: &Spec{Kind: Health, Targets: []string{}}}
	if e := q.Apply(c, "user", 1); e != nil {
		t.Fatal(e)
	}
	q.Stop()
	q, e = Open(dir, "demo", 1, run, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer q.Stop()
	if e := q.Apply(c, "user", 2); e != nil {
		t.Fatal("空目标列表在落盘后应保持幂等", e)
	}
	if q.Apply(c, "other", 2) == nil {
		t.Fatal("同名任务的创建者不能变更")
	}
	c.Spec.Retries++
	if q.Apply(c, "user", 2) == nil {
		t.Fatal("同名任务的规格不能变更")
	}
}

func TestTaskReplayDuringPreflight(t *testing.T) {
	run := func(context.Context, Spec, Report) Result { return Result{Succeeded, "ok"} }
	q, err := Open(t.TempDir(), "demo", 1, run, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer q.Stop()
	c := Change{Action: "create", ID: "probe-001", Spec: &Spec{Kind: Probe, Targets: []string{"first", "second"}}}
	check := func(Spec) error {
		// 模拟另一份请求已先通过预检、入队，随后目标离线。
		if e := q.Apply(c, "user", 1); e != nil {
			t.Fatal(e)
		}
		return errors.New("offline")
	}
	if e := q.ApplyChecked(c, "user", 1, check); e != nil {
		t.Fatal("预检结束后需重新识别已受理的相同请求", e)
	}
	c.Spec.Targets[0], c.Spec.Targets[1] = c.Spec.Targets[1], c.Spec.Targets[0]
	if e := q.ApplyChecked(c, "user", 2, check); e == nil {
		t.Fatal("目标次序不同不属于相同请求")
	}
}
func TestTaskRestartAndWriteFailure(t *testing.T) {
	dir := t.TempDir()
	var count atomic.Int32
	run := func(ctx context.Context, s Spec, report Report) Result { count.Add(1); return Result{Succeeded, "ok"} }
	q, e := Open(dir, "demo", 1, run, nil)
	if e != nil {
		t.Fatal(e)
	}
	now := time.Now().Unix()
	s := Spec{Kind: Publish, Policy: "parameters", Revision: 1, Digest: strings.Repeat("f", 64), Targets: []string{"abc"}}
	q.data.Tasks["first-job"] = Task{Spec: s, ID: "first-job", State: Running, Version: 1, Attempt: 1}
	q.data.Tasks["other-job"] = Task{Spec: s, ID: "other-job", State: Queued, Version: 1}
	q.Observe([]Observation{{ID: "id", Kind: "pitr", State: "truncating"}}, now)
	q.Stop()
	q, e = Open(dir, "demo", 1, run, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer q.Stop()
	q.Tick(now)
	first := stateOf(q, "first-job")
	if first.State != Review || stateOf(q, "other-job").State != Queued || q.Snapshot().Observed[0].State != Review {
		t.Fatal("restart", q.Snapshot())
	}
	if q.Apply(Change{Action: "retry", ID: first.ID, Version: first.Version}, "x", now) == nil {
		t.Fatal("replayed unknown task")
	}
	if e = q.Apply(Change{Action: "ack", ID: first.ID, Version: first.Version}, "x", now); e != nil {
		t.Fatal(e)
	}
	q.file, _ = localstate.Open(dir, "demo", "tiny.json", 5)
	q.Tick(now)
	if q.Snapshot().Status != "storage_error" || count.Load() != 0 {
		t.Fatal("dispatched without persistent state")
	}
}
func TestTaskFailClosed(t *testing.T) {
	q, e := Open(t.TempDir(), "demo", 1, func(ctx context.Context, x Spec, r Report) Result { panic("secret") }, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer q.Stop()
	for _, x := range []Spec{{Kind: "arbitrary"}, {Kind: Health, Policy: "a"}, {Kind: Health, Retries: 4}, {Kind: Probe, Targets: []string{"xx", "xx"}}, {Kind: Publish, Targets: []string{"a"}, Revision: 1, Policy: "parameters", Digest: strings.Repeat("b", 64), Retries: 1}} {
		if q.Apply(Change{Action: "create", ID: "bad-action", Spec: &x}, "a", 1) == nil {
			t.Fatal("accepted", x)
		}
	}
	if q.Apply(Change{Action: "create", ID: "ok-action", Spec: &Spec{Kind: Health}}, "a", 1) != nil {
		t.Fatal("create")
	}
	q.Tick(1)
	x := await(t, q, "ok-action", Review)
	if strings.Contains(x.Log[len(x.Log)-1].Message, "secret") {
		t.Fatal("leak")
	}
}
func TestTaskRecoveredQueueSkipsConflictingIntents(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().Unix()
	run := func(ctx context.Context, x Spec, report Report) Result {
		if x.Kind != Health && x.Targets[0] != "legacy" {
			t.Errorf("unexpected execution: %v", x.Targets)
		}
		return Result{Succeeded, "ok"}
	}
	open := func() *Queue {
		q, e := Open(dir, "demo", 2, run, nil)
		if e != nil {
			t.Fatal(e)
		}
		return q
	}
	create := func(q *Queue, id, node string) {
		s := Spec{Kind: Health}
		if node != "" {
			s = Spec{Kind: Publish, Policy: "parameters", Revision: 1, Digest: strings.Repeat("a", 64), Targets: []string{node}}
		}
		if e := q.Apply(Change{Action: "create", ID: id, Spec: &s}, "ops", now); e != nil {
			t.Fatal(e)
		}
	}
	old := open()
	create(old, "task-003", "legacy")
	old.SetRecorder(func(Task) error { return nil })
	create(old, "task-000", "closed")
	create(old, "task-001", "busy")
	create(old, "task-002", "")
	old.Stop()
	q := open()
	defer q.Stop()
	q.SetRecorder(func(x Task) error {
		if x.State != Running {
			return nil
		}
		switch x.ID {
		case "task-000", "task-001":
			if !x.Recorded {
				t.Errorf("lost persisted registration for %s", x.ID)
			}
			if x.ID == "task-000" {
				return ErrIntentMismatch
			}
			return ErrTargetBusy
		case "task-003":
			if x.Recorded {
				t.Error("legacy task already marked recorded")
			}
		}
		return nil
	})
	q.Tick(now)
	if gone := await(t, q, "task-000", Review); gone.Attempt != 0 {
		t.Fatal(gone)
	}
	if busy := stateOf(q, "task-001"); busy.State != Queued || busy.Attempt != 0 {
		t.Fatal(busy)
	}
	await(t, q, "task-002", Succeeded)
	if legacy := await(t, q, "task-003", Succeeded); legacy.Attempt != 1 || !legacy.Recorded {
		t.Fatal(legacy)
	}
}

func TestTaskLedgerConflictsAcrossHosts(t *testing.T) {
	l := &Ledger{Entries: map[string]Operation{"a": {Kind: Rollout, Targets: []string{"A"}, State: Review, Outcome: Unknown}}}
	run := func(kind, target string) bool {
		return l.Conflicts(Task{ID: "b", Spec: Spec{Kind: kind, Targets: []string{target}}})
	}
	if !run(Rollout, "B") || !run(Publish, "A") || run(Publish, "B") {
		t.Fatal("wrong protected target")
	}
	r := l.Entries["a"]
	r.State = Closed
	l.Entries["a"] = r
	if run(Rollout, "B") || run(Publish, "A") {
		t.Fatal("closed operation still holds target")
	}
}
