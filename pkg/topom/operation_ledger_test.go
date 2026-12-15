package topom

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/migration"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/models/modelstest"
	"github.com/realli07kkk/kibikv/pkg/ops"
	"github.com/realli07kkk/kibikv/pkg/utils/assert"
)

func TestOperationHandoverRequiresReview(t *testing.T) {
	state := modelstest.NewState()
	first := journalTopom(t, state.NewClient())
	task := ops.Task{ID: "test-job-01", User: "not-for-coordinator", Spec: ops.Spec{Kind: ops.Rollout, Targets: []string{"A", "B"}, Digest: strings.Repeat("a", 64), Plan: strings.Repeat("b", 64)}, State: ops.Queued}
	assert.MustNoError(t, first.recordTask(task))
	if err := first.recordTask(task); err == nil {
		t.Fatal("duplicate intent")
	}
	task.State, task.Attempt = ops.Running, 1
	assert.MustNoError(t, first.recordTask(task))
	assert.MustNoError(t, first.updateOperation(task.ID, task.Kind, func(r *ops.Operation) error {
		r.Target, r.Confirmed, r.Stage, r.Outcome = "B", 1, "install", ops.Unknown
		return nil
	}))
	op := first.operations.Load().Entries[task.ID]
	ack := RecoveryAck{ID: task.ID, Epoch: op.Epoch, Version: op.Version}
	if err := newApiClient(first).AckRecovery(ack); err == nil {
		t.Fatal("archived active job")
	}
	assert.MustNoError(t, first.Close())
	next := journalTopom(t, state.NewClient())
	if err := next.recordTask(task); err == nil {
		t.Fatal("replayed external action")
	}
	cli := newApiClient(next)
	view, err := cli.Recovery()
	assert.MustNoError(t, err)
	b, _ := json.Marshal(view)
	if !slices.Equal(view.Review, []string{op.ID}) || view.Operations.Entries[op.ID].Confirmed != 1 || strings.Contains(string(b), task.User) {
		t.Fatal(string(b))
	}
	wrong := ack
	wrong.Version--
	if err := cli.AckRecovery(wrong); err == nil {
		t.Fatal("archived stale version")
	}
	assert.MustNoError(t, cli.AckRecovery(ack))
	now := next.operations.Load().Entries[op.ID]
	if now.State != ops.Closed || now.Outcome != ops.Unknown || now.Epoch != op.Epoch || now.ReviewedEpoch != view.Epoch || now.NeedsReview(view.Epoch) {
		t.Fatal(now)
	}
	if err := cli.AckRecovery(ack); err == nil {
		t.Fatal("archived twice")
	}
	if err := next.recordTask(task); err == nil {
		t.Fatal("archiving permitted replay")
	}
}

func TestOperationMigrationWorkerProof(t *testing.T) {
	tm, m := newTestDataMigrationManager(t)
	defer tm.Close()
	job, err := m.Create(&DataMigrationCreateRequest{Name: "private-job-marker", Mode: migration.ModeScan,
		Source: standaloneEndpoint("127.0.0.1:6379"), Target: standaloneEndpoint("127.0.0.1:6380")})
	assert.MustNoError(t, err)
	task, err := m.task(job.ID)
	assert.MustNoError(t, err)
	select {
	case <-task.done:
	case <-time.After(25 * time.Second):
		t.Fatal("worker still running")
	}
	rec := tm.operations.Load().Entries[job.ID]
	if rec.Kind != ops.Migration || rec.WorkerPID != job.PID || rec.State != ops.Succeeded || rec.Outcome != ops.Confirmed || rec.StopReason != "exited" {
		t.Fatal(rec)
	}
	raw, err := tm.store.Client().Read(models.OperationsPath(tm.config.ProductName), true)
	assert.MustNoError(t, err)
	for _, secret := range []string{"private-job-marker", "127.0.0.1:6379", job.Dir} {
		if strings.Contains(string(raw), secret) {
			t.Fatal("worker details leaked")
		}
	}
}

func TestOperationPITRRemainsLocked(t *testing.T) {
	state := modelstest.NewState()
	first := journalTopom(t, state.NewClient())
	job := &PitrJob{ID: "test-pitr-01", GroupID: 1, ServerAddr: "127.0.0.1:1234", TruncateTs: 512}
	group := statsTestGroup(1, job.ServerAddr)
	group.PitrJobID = job.ID
	contextCreateGroup(t, first, group)
	if _, err := first.newContext(); err != nil {
		t.Fatal(err)
	}
	assert.MustNoError(t, first.recordPitr(job, "shutdown", false))
	assert.MustNoError(t, first.recordPitr(job, "truncate", false))
	job.State = PitrStateFailed
	assert.MustNoError(t, first.recordPitr(job, "", true))
	prior := first.operations.Load().Entries[job.ID]
	if prior.State != ops.Review || prior.Outcome != ops.Unknown || prior.Stage != "truncate" {
		t.Fatal(prior)
	}
	assert.MustNoError(t, first.Close())
	next := journalTopom(t, state.NewClient())
	if err := next.recordPitr(job, "truncate", false); err == nil {
		t.Fatal("replayed truncate")
	}
	if err := newApiClient(next).AckRecovery(RecoveryAck{ID: job.ID, Epoch: prior.Epoch, Version: prior.Version}); err == nil {
		t.Fatal("archived an active maintenance job")
	}
	if getGroup(t, next, 1).PitrJobID != job.ID {
		t.Fatal("released maintenance")
	}
}

// Remove 可在终态已经对本机可见、后台还未写回操作结果时完成。
// 维护标记消失不能证明从未关机或截断。
func TestOperationPITRTerminalAfterMaintenanceRelease(t *testing.T) {
	top := journalTopom(t, modelstest.NewState().NewClient())
	job := &PitrJob{ID: "test-pitr-race", GroupID: 1, ServerAddr: "127.0.0.1:1234", TruncateTs: 512}
	contextCreateGroup(t, top, statsTestGroup(1, job.ServerAddr))
	if _, err := top.newContext(); err != nil {
		t.Fatal(err)
	}
	assert.MustNoError(t, top.recordPitr(job, "shutdown", false))
	assert.MustNoError(t, top.recordPitr(job, "truncate", false))
	job.State = PitrStateFailed
	assert.MustNoError(t, top.recordPitr(job, "", true))
	op := top.operations.Load().Entries[job.ID]
	if op.Outcome != ops.Unknown || op.State != ops.Review || op.Stage != "truncate" {
		t.Fatalf("lost pending truncation after maintenance release: %+v", op)
	}
}
func TestOperationHandoverProtectsTargets(t *testing.T) {
	state := modelstest.NewState()
	one := journalTopom(t, state.NewClient())
	publish := func(id, token string) ops.Task {
		return ops.Task{ID: id, User: "ops", State: ops.Queued, Spec: ops.Spec{Kind: ops.Publish, Policy: "parameters", Targets: []string{token}, Revision: 1, Digest: strings.Repeat("d", 64)}}
	}
	start := func(s *Topom, x ops.Task) error { x.State, x.Attempt = ops.Running, 1; return s.recordTask(x) }
	prev := publish("previous-01", "A")
	assert.MustNoError(t, one.recordTask(prev))
	assert.MustNoError(t, start(one, prev))
	assert.MustNoError(t, one.updateOperation(prev.ID, prev.Kind, func(r *ops.Operation) error { r.Stage, r.Outcome = "publish", ops.Unknown; return nil }))
	prior := one.operations.Load().Entries[prev.ID]
	assert.MustNoError(t, one.Close())
	two := journalTopom(t, state.NewClient())
	same, other := publish("next-job-01", "A"), publish("next-job-02", "B")
	assert.MustNoError(t, two.recordTask(same))
	assert.MustNoError(t, two.recordTask(other))
	if err := start(two, same); err == nil {
		t.Error("started a different task on a target with an unresolved action")
	}
	assert.MustNoError(t, start(two, other))
	assert.MustNoError(t, two.acknowledgeOperation(t.Context(), RecoveryAck{ID: prev.ID, Epoch: prior.Epoch, Version: prior.Version}))
	closed := two.operations.Load()
	prev.State = ops.Canceled
	_ = two.recordTask(prev)
	if two.operations.Load() != closed {
		t.Error("a stale local cancel reopened an archived operation")
	}
	prev.State = ops.Closed
	assert.MustNoError(t, two.recordTask(prev))
	if two.operations.Load() != closed {
		t.Error("local acknowledgement changed the archived outcome")
	}
	assert.MustNoError(t, start(two, same))
}
func TestOperationMissingIntentAfterRestore(t *testing.T) {
	tm := journalTopom(t, modelstest.NewState().NewClient())
	job := ops.Task{ID: "task-legacy", State: ops.Running, Attempt: 1, Recorded: true, Spec: ops.Spec{Kind: ops.Publish, Policy: "parameters", Revision: 1, Digest: strings.Repeat("a", 64), Targets: []string{"A"}}}
	if err := tm.recordTask(job); err != ops.ErrIntentMismatch {
		t.Fatalf("replayed a registered job with missing evidence: %v", err)
	}
	job.Recorded = false
	assert.MustNoError(t, tm.recordTask(job))
	if e := tm.operations.Load().Entries[job.ID]; e.Attempt != 1 || e.State != ops.Running {
		t.Fatal(e)
	}
}
