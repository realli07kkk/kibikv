package etcd

import (
	"encoding/json"
	"errors"
	"testing"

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
			waiting, err := e.Submit(ctx, a, read(a), op, 0, ok)
			checked(t, err)
			if waiting.State != "waiting" {
				t.Fatal(waiting)
			}
			pending := read(a)
			if err := e.CheckTask(ctx, a, *submitted); err == nil {
				t.Fatal("dispatch allowed during drain")
			}
			if _, err = e.ClaimTask(ctx, a, pending, ok); !errors.Is(err, ErrUnsafe) {
				t.Fatal("claim during drain", err)
			}
			if scenario == "timeout" {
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
