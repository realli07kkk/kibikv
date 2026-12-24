package ops

import (
	"errors"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/realli07kkk/kibikv/pkg/models"
)

func sharedFixture() (*Shared, models.Term) {
	id := models.ClusterIdentity{ID: uuid.NewString(), Generation: 1, Name: "orders"}
	return NewShared(id), models.Term{ClusterIdentity: id, Epoch: 1, Leadership: models.Leadership{Phase: models.Ready, NodeID: "a", BootID: uuid.NewString()}}
}
func sharedOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func TestSharedScheduleVersionAndNotification(t *testing.T) {
	for _, missed := range []string{Skip, CatchUp} {
		t.Run(missed, func(t *testing.T) {
			w, term := sharedFixture()
			change := SharedChange{Change: Change{Action: "create", ID: "health-01", Spec: &Spec{Kind: Health, At: 1000}}, Interval: 60, Missed: missed, Notify: true}
			sharedOK(t, w.Apply(term, "admin", "", change, 999))
			d := w.Definitions[change.ID]
			x, err := w.Claim(term, 1150)
			sharedOK(t, err)
			if d.Last != 1120 || d.Due != 1180 || len(w.Runs) != 1 {
				t.Fatal(d)
			}
			if missed == Skip {
				if x != nil || d.State != Queued || w.Runs["health-01/1120"].Outcome != NotSent {
					t.Fatal(w)
				}
			} else {
				if x == nil || x.At != 1120 || x.State != Claimed {
					t.Fatal(x)
				}
				x, err = w.Submit(term, *x, 1150)
				sharedOK(t, err)
				other := *x
				other.Kind = Archive
				if w.Permit(term, other) {
					t.Fatal("changed action")
				}
				sharedOK(t, w.Finish(term, *x, Completion{State: Succeeded}, 1150))
				n, err := w.Claim(term, 1151)
				sharedOK(t, err)
				if n == nil || !n.Delivery || !w.Permit(term, *n) {
					t.Fatal(n)
				}
				term.NodeID = "b"
				term.Epoch++
				if !w.Recover(term, 1152) || w.Permit(term, *n) {
					t.Fatal("stale delivery")
				}
				if next, err := w.Claim(term, 1153); err != nil || next != nil {
					t.Fatal("duplicate delivery", next, err)
				}
				r := w.Runs[n.Key()]
				if r.Notification.State != Unknown || r.Outcome != Confirmed {
					t.Fatal(r)
				}
				ack := SharedChange{Change: Change{Action: "ack", ID: n.ID, Version: r.Version}, Window: r.At}
				if w.Apply(term, "admin", "", ack, 1154) == nil {
					t.Fatal("missing confirmation")
				}
				ack.Confirm = true
				sharedOK(t, w.Apply(term, "admin", "", ack, 1154))
				if r.Notification.State != Closed || r.Notification.Outcome != Unknown || d.State != Queued || w.Apply(term, "admin", "", ack, 1155) == nil {
					t.Fatal(r, d)
				}
			}
			change.Action = "replace"
			change.Version = d.Version
			change.Spec.At = 1210
			sharedOK(t, w.Apply(term, "admin", "", change, 1157))
			if d.Revision != 2 || w.Apply(term, "admin", "", change, 1158) == nil {
				t.Fatal("stale replacement")
			}
			if x, err := w.Claim(term, 1180); x != nil || err != nil {
				t.Fatal("old schedule", err)
			}
			x, err = w.Claim(term, 1210)
			sharedOK(t, err)
			if x == nil || x.Definition != 2 || x.At != 1210 {
				t.Fatal(x)
			}
			sharedOK(t, w.Validate(term.ClusterIdentity))
			d.Interval = 90
			if w.Validate(term.ClusterIdentity) == nil {
				t.Fatal("tampered definition")
			}
		})
	}
}
func TestSharedCapacityAndConflict(t *testing.T) {
	w, term := sharedFixture()
	for i := 0; i < maxJobs; i++ {
		x := SharedChange{Change: Change{Action: "create", ID: fmt.Sprintf("probe-%04d", i), Spec: &Spec{Kind: Probe, Targets: []string{"same-target"}}}}
		sharedOK(t, w.Apply(term, "admin", "", x, 100))
	}
	before, err := w.Claim(term, 100)
	sharedOK(t, err)
	if before == nil {
		t.Fatal("no claim")
	}
	if next, err := w.Claim(term, 101); err != nil || next != nil {
		t.Fatal("overlapping targets", next, err)
	}
	submitted, err := w.Submit(term, *before, 101)
	sharedOK(t, err)
	term.Epoch++
	term.NodeID = "b"
	w.Recover(term, 102)
	x := SharedChange{Change: Change{Action: "create", ID: "health-01", Spec: &Spec{Kind: Health}}}
	if err := w.Apply(term, "admin", "", x, 10000); !errors.Is(err, ErrWorkFull) {
		t.Fatal("capacity", err)
	}
	if len(w.Runs) != 1 || w.Runs[submitted.Key()].State != Review || len(w.Audit) != 256 || w.Sequence <= 256 {
		t.Fatal("unresolved evidence lost")
	}
	ack := SharedChange{Change: Change{Action: "ack", ID: before.ID, Version: w.Runs[before.Key()].Version}, Window: before.At, Confirm: true}
	sharedOK(t, w.Apply(term, "admin", "", ack, 10001))
	w.prune(30000)
	if w.Runs[before.Key()].Outcome != Unknown || w.Runs[before.Key()].State != Closed {
		t.Fatal("ack rewrote outcome")
	}
	if next, err := w.Claim(term, 30001); next == nil || err != nil {
		t.Fatal("no progress", err)
	}
	sharedOK(t, w.Validate(term.ClusterIdentity))
}

func TestSharedProbeConfirmedPrefix(t *testing.T) {
	w, term := sharedFixture()
	x := SharedChange{Change: Change{Action: "create", ID: "probe-001", Spec: &Spec{Kind: Probe, Targets: []string{"first", "second"}}}, Interval: 120, Missed: Skip}
	sharedOK(t, w.Apply(term, "admin", "", x, 101))
	claim, err := w.Claim(term, 101)
	sharedOK(t, err)
	ticket, err := w.Submit(term, *claim, 101)
	sharedOK(t, err)
	sharedOK(t, w.Finish(term, *ticket, Completion{State: Failed, ConfirmedTargets: 1}, 102))
	x.Action = "replace"
	x.Version = w.Definitions[x.ID].Version
	x.Spec.Targets[0] = "new"
	x.Spec.At = 300
	sharedOK(t, w.Apply(term, "admin", "", x, 103))
	sharedOK(t, w.Validate(term.ClusterIdentity))
	old := w.Runs[claim.Key()]
	if old.ConfirmedTargets != 1 || old.Targets[0] != "first" || old.State != Failed {
		t.Fatal(old)
	}
	old.ConfirmedTargets = 3
	if w.Validate(term.ClusterIdentity) == nil {
		t.Fatal("invalid target prefix")
	}
}

func TestSharedCancelOnlyStaleUnsubmitted(t *testing.T) {
	w, term := sharedFixture()
	x := SharedChange{Change: Change{Action: "create", ID: "health-01", Spec: &Spec{Kind: Health}}}
	sharedOK(t, w.Apply(term, "admin", "", x, 100))
	claim, err := w.Claim(term, 100)
	sharedOK(t, err)
	cancel := SharedChange{Change: Change{Action: "cancel", ID: x.ID, Version: w.Definitions[x.ID].Version}}
	if w.Apply(term, "admin", "", cancel, 101) == nil {
		t.Fatal("canceled current claim")
	}
	_, err = w.Submit(term, *claim, 101)
	sharedOK(t, err)
	term.Epoch++
	if w.Apply(term, "admin", "", cancel, 102) == nil {
		t.Fatal("canceled submitted task")
	}
	w.Recover(term, 102)
	cancel.Version = w.Definitions[x.ID].Version
	if w.Apply(term, "admin", "", cancel, 102) == nil || !w.Busy() {
		t.Fatal("canceled unknown window")
	}
}
