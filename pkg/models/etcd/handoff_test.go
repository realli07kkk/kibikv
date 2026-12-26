package etcd

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/ops"
)

func TestSharedHandoff(t *testing.T) {
	for _, scenario := range []string{"complete", "recover", "timeout"} {
		t.Run(scenario, func(t *testing.T) {
			c := managedTestClients(t)()
			e, p := leaseWithWork(t, c, models.WorkPolicy{Enabled: true, Parallel: 2, Archive: true})
			ctx := t.Context()
			ok := func() bool { return true }
			a := workLeader(t, e, "a", models.Ready)
			read := func(term models.Term) *Snapshot { s, err := e.Snapshot(ctx, term, 0); checked(t, err); return s }
			x := ops.SharedChange{Change: ops.Change{Action: "create", ID: "archive-01", Spec: &ops.Spec{Kind: ops.Archive}}}
			_, err := e.ChangeTask(ctx, a, read(a), workOp(t, a.ClusterIdentity, "tasks/create"), x, ok)
			checked(t, err)
			ticket, err := e.ClaimTask(ctx, a, read(a), ok)
			checked(t, err)
			submitted, err := e.SubmitTask(ctx, a, read(a), *ticket, ok)
			checked(t, err)
			op := workOp(t, p.ClusterIdentity, "step-down")
			if scenario == "timeout" {
				e.plan.DrainTimeout = 0
			}
			expired, cancel := context.WithDeadline(ctx, time.Now().Add(-time.Second))
			defer cancel()
			denied := func() bool { return false }
			initial := read(a)
			if _, err := e.Submit(expired, a, initial, op, 0, ok); err == nil {
				t.Fatal("accepted expired registration")
			}
			if _, err := e.Submit(ctx, a, initial, op, 0, denied); err == nil {
				t.Fatal("registered after losing local authority")
			}
			if _, err := e.Receipt(ctx, op.ID, op.Actor, op.Role); !errors.Is(err, ErrNoReceipt) {
				t.Fatal("unexpected registration", err)
			}
			waiting, err := e.Submit(ctx, a, read(a), op, 0, ok)
			checked(t, err)
			if waiting.State != "waiting" {
				t.Fatal(waiting)
			}
			pending := read(a)
			// 重复停止只读旧号。在途时不得接受另一条交回或开始新的外部工作。
			if again, err := e.Submit(ctx, a, pending, op, 0, ok); err != nil || again.Revision != waiting.Revision || again.State != "waiting" {
				t.Fatal("duplicate handoff", err)
			}
			if _, err := e.Submit(ctx, a, pending, workOp(t, p.ClusterIdentity, "step-down"), 0, ok); !errors.Is(err, ErrUnsafe) {
				t.Fatal("conflicting handoff admitted", err)
			}
			fenceFinish := func(owner models.Term, view *Snapshot) {
				t.Helper()
				if result, err := e.FinishHandoff(expired, owner, view, ok); err == nil || result != "" {
					t.Fatal("expired finalization", result, err)
				}
				if result, err := e.FinishHandoff(ctx, owner, view, denied); !errors.Is(err, ErrNotLeader) || result != "" {
					t.Fatal("finalized after losing authority", result, err)
				}
				rec, err := e.Receipt(ctx, op.ID, op.Actor, op.Role)
				if err != nil || rec.State != "waiting" || rec.Revision != waiting.Revision {
					t.Fatal("rejected result changed receipt", err)
				}
			}
			if err := e.CheckTask(ctx, a, *submitted); err == nil {
				t.Fatal("dispatch allowed during drain")
			}
			if _, err = e.ClaimTask(ctx, a, pending, ok); !errors.Is(err, ErrUnsafe) {
				t.Fatal("claim during drain", err)
			}
			if scenario == "timeout" {
				fenceFinish(a, pending)
				result, err := e.FinishHandoff(ctx, a, pending, ok)
				checked(t, err)
				if result != "handoff_timeout" {
					t.Fatal(result)
				}
				if _, err := e.Snapshot(ctx, a, 0); err == nil {
					t.Fatal("timeout left the old owner active")
				}
				if _, err := e.FinishHandoff(ctx, a, pending, ok); err == nil {
					t.Fatal("duplicate completion")
				}
				b := workLeader(t, e, "b", models.RecoveryOnly)
				_, err = e.RecoverWork(ctx, b, read(b), ok)
				checked(t, err)
				work, err := read(b).Work()
				checked(t, err)
				rec, err := e.Receipt(ctx, op.ID, op.Actor, op.Role)
				checked(t, err)
				if rec.State != "aborted" || work.Runs[submitted.Key()].State != ops.Review {
					t.Fatal(rec)
				}
				return
			}
			if result, err := e.FinishHandoff(ctx, a, pending, ok); err != nil || result != "waiting" {
				t.Fatal(result, err)
			}
			if scenario == "recover" {
				checked(t, e.Release(ctx, a))
				b := workLeader(t, e, "b", models.RecoveryOnly)
				if outcome, err := e.FinishHandoff(ctx, a, pending, ok); err != nil || outcome != "waiting" {
					t.Fatal("old snapshot finalized", outcome, err)
				}
				if _, err = e.Snapshot(ctx, a, 0); err == nil {
					t.Fatal("old owner")
				}
				_, err = e.RecoverWork(ctx, b, read(b), ok)
				checked(t, err)
				fenceFinish(b, read(b))
				outcome, err := e.FinishHandoff(ctx, b, read(b), ok)
				checked(t, err)
				if outcome != "handoff_recovered" {
					t.Fatal(outcome)
				}
				w, err := read(b).Work()
				checked(t, err)
				if w.Runs[submitted.Key()].State != ops.Review {
					t.Fatal("lost evidence")
				}
			} else {
				checked(t, e.FinishTask(ctx, a, pending, *submitted, ops.Completion{State: ops.Failed}, ok))
				fenceFinish(a, read(a))
				outcome, err := e.FinishHandoff(ctx, a, read(a), ok)
				checked(t, err)
				if outcome != "step_down" {
					t.Fatal(outcome)
				}
				if _, err = e.Snapshot(ctx, a, 0); err == nil {
					t.Fatal("still holds lock")
				}
			}
			rec, err := e.Receipt(ctx, op.ID, op.Actor, op.Role)
			checked(t, err)
			if rec.State != "committed" || rec.Epoch != a.Epoch {
				t.Fatal(rec)
			}
			again, err := e.Submit(ctx, a, pending, op, 0, ok)
			if err != nil || again.State != "committed" || again.Revision != rec.Revision {
				t.Fatal("late request changed terminal state", err)
			}
		})
	}
}
func TestSharedMaintenance(t *testing.T) {
	c := managedTestClients(t)()
	e, p := leaseFixture(t, c)
	a := workLeader(t, e, "a", models.Ready)
	ctx := t.Context()
	id := uuid.NewString()
	checked(t, e.SetMaintenance(ctx, "a", id, false))
	checked(t, e.SetMaintenance(ctx, "a", id, false))
	if e.SetMaintenance(ctx, "b", uuid.NewString(), false) == nil || e.SetMaintenance(ctx, "a", uuid.NewString(), true) == nil {
		t.Fatal("conflicting maintenance")
	}
	status, err := c.ClusterStatus(p.ClusterIdentity)
	checked(t, err)
	if status.Maintenance["a"] != id {
		t.Fatal(status.Maintenance)
	}
	snap, err := e.Snapshot(ctx, a, 0)
	checked(t, err)
	reason, err := e.FinishHandoff(ctx, a, snap, func() bool { return true })
	checked(t, err)
	if reason != "maintenance" {
		t.Fatal(reason)
	}
	if _, err = e.Campaign(ctx, "a", uuid.NewString()); err == nil {
		t.Fatal("rejoined early")
	}
	b := workLeader(t, e, "b", models.Ready)
	live, err := e.Snapshot(ctx, b, 0)
	checked(t, err)
	if _, err := e.Submit(ctx, b, live, workOp(t, p.ClusterIdentity, "step-down"), 0, func() bool { return true }); !errors.Is(err, ErrConflict) {
		t.Fatal("maintenance overlap", err)
	}
	history, err := e.History(ctx, b)
	checked(t, err)
	if len(history.Previous) != 1 || history.Previous[0].Epoch != a.Epoch || history.Previous[0].Reason != "maintenance" {
		t.Fatal(history)
	}
	checked(t, e.SetMaintenance(ctx, "a", id, true))
	checked(t, e.SetMaintenance(ctx, "a", id, true))
	if e.SetMaintenance(ctx, "a", id, false) == nil || e.SetMaintenance(ctx, "b", id, false) == nil {
		t.Fatal("replayed closed maintenance")
	}
	next := uuid.NewString()
	checked(t, e.SetMaintenance(ctx, "a", next, false))
	checked(t, e.SetMaintenance(ctx, "a", id, true))
	status, err = c.ClusterStatus(p.ClusterIdentity)
	checked(t, err)
	if status.Maintenance["a"] != next {
		t.Fatal("stale resume removed newer pause")
	}
	checked(t, e.SetMaintenance(ctx, "a", next, true))
	old := uuid.NewString()
	_, err = c.client.Put(ctx, maintenanceKey(p.Name, "a"), old)
	checked(t, err)
	checked(t, e.SetMaintenance(ctx, "a", old, true))
	if e.SetMaintenance(ctx, "a", old, false) == nil {
		t.Fatal("legacy id reused")
	}
	checked(t, e.Release(ctx, b))
	workLeader(t, e, "a", models.Ready)
}

func TestSharedInvalidDirectoryState(t *testing.T) {
	c := managedTestClients(t)()
	e, p := leaseFixture(t, c)
	for _, field := range []string{"mode", "state"} {
		record := e.m.clusterRecord
		if field == "mode" {
			record.Mode = "invalid"
		} else {
			record.State = "invalid"
		}
		data, err := json.Marshal(record)
		checked(t, err)
		_, err = c.client.Put(t.Context(), directoryKey(p.ID), string(data))
		checked(t, err)
		if _, _, err = c.Catalog(t.Context()); err == nil {
			t.Fatal("invalid catalog accepted", field)
		}
		if _, _, err = e.StaticDirectory(t.Context(), 0); err == nil {
			t.Fatal("invalid static record accepted", field)
		}
	}
}
