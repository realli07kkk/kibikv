package ops

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestTaskRolloutConflictsAndCrash(t *testing.T) {
	dir := t.TempDir()
	started := make(chan bool, 1)
	run := func(ctx context.Context, x Spec, report Report) Result {
		report(10, "withdrawing")
		started <- true
		<-ctx.Done()
		return Result{Review, "uncertain"}
	}
	q, e := Open(dir, "x", 2, run, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer q.Stop()
	now := time.Now().Unix()
	s := Spec{Kind: Rollout, Digest: strings.Repeat("f", 64), Plan: strings.Repeat("a", 64), Targets: []string{"one"}}
	bad := s
	bad.Retries = 1
	if q.Apply(Change{Action: "create", ID: "task-invalid", Spec: &bad}, "a", now) == nil {
		t.Fatal("retry accepted")
	}
	for i, id := range []string{"task-one", "task-two"} {
		s.Targets = []string{[]string{"one", "two"}[i]}
		if e := q.Apply(Change{Action: "create", ID: id, Spec: &s}, "a", now); e != nil {
			t.Fatal(e)
		}
	}
	q.Tick(now)
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("not started")
	}
	if stateOf(q, "task-two").State != Queued {
		t.Fatal("disjoint batch started")
	}
	// 模拟在外部动作之后崩溃。最后一步必须已经持久化。
	restarted, e := Open(dir, "x", 2, run, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer restarted.Stop()
	v := stateOf(restarted, "task-one")
	if v.State != Review || v.Progress != 10 || v.Log[len(v.Log)-2].Message != "withdrawing" {
		t.Fatal(v)
	}
	restarted.Tick(now + 10)
	if stateOf(restarted, "task-two").State != Queued {
		t.Fatal("review ignored")
	}
	id := stateOf(q, "task-one")
	if e := q.Apply(Change{Action: "cancel", ID: id.ID, Version: id.Version}, "a", now); e != nil {
		t.Fatal(e)
	}
	await(t, q, id.ID, Review)
}
