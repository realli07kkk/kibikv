package etcd

import (
	"encoding/json"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/ops"
)

func workOp(t *testing.T, id models.ClusterIdentity, action string) models.OperationReceipt {
	t.Helper()
	u, err := uuid.NewV7()
	checked(t, err)
	return models.OperationReceipt{ClusterIdentity: id, Actor: "alice", Role: "admin", ID: u.String(), Action: action, Digest: "digest"}
}
func workLeader(t *testing.T, e *Election, node, phase string) models.Term {
	t.Helper()
	v, err := e.Campaign(t.Context(), node, uuid.NewString())
	checked(t, err)
	v, err = e.Publish(t.Context(), v, phase)
	checked(t, err)
	return v.Term
}
func TestSharedWorkFences(t *testing.T) {
	c := managedTestClients(t)()
	e, p := leaseWithWork(t, c, models.WorkPolicy{Enabled: true, Parallel: 2, Archive: true})
	ctx := t.Context()
	valid := func() bool { return true }
	snap := func(term models.Term) *Snapshot { s, err := e.Snapshot(ctx, term, 0); checked(t, err); return s }
	a := workLeader(t, e, "a", models.Ready)
	x := ops.SharedChange{Change: ops.Change{Action: "create", ID: "archive-01", Spec: &ops.Spec{Kind: ops.Archive}}}
	op := workOp(t, a.ClusterIdentity, "tasks/create")
	_, err := e.ChangeTask(ctx, a, snap(a), op, x, valid)
	checked(t, err)
	current := snap(a)
	type result struct {
		ticket *ops.Ticket
		err    error
	}
	race := make(chan result, 8)
	for range cap(race) {
		go func() { ticket, err := e.ClaimTask(ctx, a, current, valid); race <- result{ticket, err} }()
	}
	var first *ops.Ticket
	for range cap(race) {
		r := <-race
		if errors.Is(r.err, ErrConflict) {
			continue
		}
		checked(t, r.err)
		if first != nil || r.ticket == nil {
			t.Fatal("concurrent claims", first, r.ticket)
		}
		first = r.ticket
	}
	if first == nil || e.CheckTask(ctx, a, *first) == nil {
		t.Fatal("claim is not a dispatch permit")
	}
	checked(t, e.Release(ctx, a))
	b := workLeader(t, e, "b", models.Ready)
	again, err := e.ClaimTask(ctx, b, snap(b), valid)
	checked(t, err)
	if again == nil || again.Key() != first.Key() || again.ArchiveID != first.ArchiveID || again.Digest != first.Digest || again.Version <= first.Version {
		t.Fatal("lost claim", again)
	}
	submitted, err := e.SubmitTask(ctx, b, snap(b), *again, valid)
	checked(t, err)
	checked(t, e.CheckTask(ctx, b, *submitted))
	old := snap(b)
	checked(t, e.Release(ctx, b))
	if e.CheckTask(ctx, b, *submitted) == nil {
		t.Fatal("stale permission")
	}
	if err := e.FinishTask(ctx, b, old, *submitted, ops.Completion{State: ops.Failed}, valid); err == nil {
		t.Fatal("stale receipt accepted")
	}
	status, err := c.ClusterStatus(p.ClusterIdentity)
	checked(t, err)
	if err = c.ChangeLeaseMode("drain-lease", p, "owner", status.Revision, uuid.NewString()); !errors.Is(err, ErrUnsafe) {
		t.Fatal("rollback while submitted", err)
	}
	next := workLeader(t, e, "a", models.RecoveryOnly)
	changed, err := e.RecoverWork(ctx, next, snap(next), valid)
	checked(t, err)
	w, err := snap(next).Work()
	checked(t, err)
	r := w.Runs[first.Key()]
	if !changed || !w.ActiveArchive() || r.State != ops.Review || r.Outcome != ops.Unknown || r.Node != "b" {
		t.Fatal("lost review", r)
	}
	if _, err = e.ChangeTask(ctx, next, snap(next), workOp(t, p.ClusterIdentity, "tasks/create"), x, valid); err == nil {
		t.Fatal("unsafe create")
	}
	ack := ops.SharedChange{Change: ops.Change{Action: "ack", ID: r.ID, Version: r.Version}, Window: r.At, Confirm: true}
	_, err = e.ChangeTask(ctx, next, snap(next), workOp(t, p.ClusterIdentity, "tasks/ack"), ack, valid)
	checked(t, err)
	w, err = snap(next).Work()
	checked(t, err)
	if w.Busy() || w.Runs[first.Key()].Outcome != ops.Unknown || len(w.Runs) != 1 || w.Runs[first.Key()].State != ops.Closed {
		t.Fatal("archive changed evidence")
	}
}
func TestSharedReceiptExpiry(t *testing.T) {
	c := managedTestClients(t)()
	e, p := leaseWithWork(t, c, models.WorkPolicy{Enabled: true, Parallel: 1})
	ctx := t.Context()
	term := workLeader(t, e, "a", models.Ready)
	op := workOp(t, p.ClusterIdentity, "tasks/create")
	if _, err := e.Receipt(ctx, op.ID, op.Actor, op.Role); !errors.Is(err, ErrNoReceipt) {
		t.Fatal(err)
	}
	old := op
	u := uuid.MustParse(old.ID)
	ms := time.Now().Add(-8 * 24 * time.Hour).UnixMilli()
	for i := 5; i >= 0; i-- {
		u[i] = byte(ms)
		ms >>= 8
	}
	old.ID = u.String()
	old.State = "committed"
	old.Object = "prior-01"
	b, err := json.Marshal(old)
	checked(t, err)
	_, err = c.client.Put(ctx, e.receiptRoot()+old.ID, string(b))
	checked(t, err)
	_, err = c.client.Put(ctx, e.receiptRoot()+"count", strconv.Itoa(maxReceipts))
	checked(t, err)
	s, err := e.Snapshot(ctx, term, 0)
	checked(t, err)
	valid := func() bool { return true }
	x := ops.SharedChange{Change: ops.Change{ID: "health-01", Action: "create", Spec: &ops.Spec{Kind: ops.Health}}}
	receipt, err := e.ChangeTask(ctx, term, s, op, x, valid)
	checked(t, err)
	replay, err := e.ChangeTask(ctx, term, s, op, x, valid)
	checked(t, err)
	if replay.Revision != receipt.Revision {
		t.Fatal("different receipt")
	}
	if _, err = e.Receipt(ctx, old.ID, op.Actor, op.Role); !errors.Is(err, ErrExpired) {
		t.Fatal("retention", err)
	}
	if _, err = e.ChangeTask(ctx, term, s, old, x, valid); !errors.Is(err, ErrExpired) {
		t.Fatal("old id reused", err)
	}
	op.Digest = "different"
	if _, err = e.ChangeTask(ctx, term, s, op, x, valid); !errors.Is(err, ErrConflict) {
		t.Fatal("digest", err)
	}
	if _, err = e.Receipt(ctx, op.ID, "bob", op.Role); !errors.Is(err, ErrNoReceipt) {
		t.Fatal("wrong owner", err)
	}
	s, err = e.Snapshot(ctx, term, 0)
	checked(t, err)
	w, err := s.Work()
	checked(t, err)
	if len(w.Definitions) != 1 {
		t.Fatal("unexpected side effects")
	}
}
