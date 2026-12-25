package failover

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/realli07kkk/kibikv/pkg/models"
)

type fixture struct {
	term                            models.Term
	record                          *models.Failover
	failures                        bool
	loseRecovery                    bool
	fences, submissions, recoveries int
}

func (h *fixture) CheckTerm(ctx context.Context, t models.Term) error {
	if t != h.term {
		return ErrDenied
	}
	return ctx.Err()
}
func (h *fixture) ReadFailover(ctx context.Context, t models.Term, q models.RoutePermit) (*models.Failover, error) {
	if q != h.record.Permit("authority") {
		return nil, ErrDenied
	}
	return h.record.Clone(), h.CheckTerm(ctx, t)
}
func (h *fixture) Admit(models.ControlPlan, []models.Resource) error { return nil }
func (h *fixture) Check(ctx context.Context, t models.Term, f *models.Failover) error {
	return h.CheckTerm(ctx, t)
}
func (h *fixture) Fence(context.Context, Proof) error { h.fences++; return context.DeadlineExceeded }
func (h *fixture) Held(context.Context, Proof) error {
	if h.fences != 1 || h.failures {
		return ErrDenied
	}
	return nil
}
func (h *fixture) Promote(ctx context.Context, t models.Term, f *models.Failover, valid func() error) error {
	if err := valid(); err != nil {
		return err
	}
	h.submissions++
	return context.DeadlineExceeded
}
func (h *fixture) Recover(context.Context, Proof, string) error {
	h.recoveries++
	if h.loseRecovery {
		return context.DeadlineExceeded
	}
	return nil
}

func TestFailoverAuthorityRecovery(t *testing.T) {
	for _, lose := range []bool{false, true} {
		name := "normal"
		if lose {
			name = "unknown"
		}
		t.Run(name, func(t *testing.T) { runAuthorityRecovery(t, lose) })
	}
}

func runAuthorityRecovery(t *testing.T, lose bool) {
	id := models.ClusterIdentity{Name: "store", ID: uuid.NewString(), Generation: 3}
	term := models.Term{ClusterIdentity: id, Epoch: 4, Leadership: models.Leadership{Phase: models.RecoveryOnly}}
	f := &models.Failover{ClusterIdentity: id, Epoch: 4, Revision: 5, Phase: models.EntryFrozen, OperationID: uuid.NewString(), Source: models.Resource{ID: "node", BootID: "old"}, Candidate: models.Resource{ID: "candidate", BootID: "other"}, Slots: []int{1}, Entries: []models.FailoverEntry{{Token: "p"}}}
	h := &fixture{term: term, record: f}
	dir := t.TempDir()
	a := &Authority{Reader: h, Host: h, Dir: dir}
	ctx := t.Context()
	if _, err := a.ExecuteFence(ctx, term, f); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	a = &Authority{Reader: h, Host: h, Dir: dir}
	h.failures = true
	if _, err := a.ExecuteFence(ctx, term, f); err == nil || h.fences != 1 {
		t.Fatal("assumed isolation or repeated fence")
	}
	h.failures = false
	p, err := a.ExecuteFence(ctx, term, f)
	if err != nil || p.State != Fenced || h.fences != 1 {
		t.Fatal(p, err)
	}
	f.FenceGeneration, f.ProofRevision = p.FenceGeneration, p.Revision
	f.Phase = models.PromotionPossiblySubmitted
	f.Revision++
	h.failures = true
	if a.Promote(ctx, term, f) == nil || h.submissions != 0 {
		t.Fatal("isolation unknown")
	}
	h.failures = false
	if !errors.Is(a.Promote(ctx, term, f), context.DeadlineExceeded) || a.Promote(ctx, term, f) == nil || h.submissions != 1 {
		t.Fatal("repeated uncertain promotion")
	}
	f.Phase = models.Completed
	f.Revision++
	stale, err := a.Query(ctx, term, f)
	if err != nil || !stale.Submitted {
		t.Fatal(err)
	}
	h.term.Epoch++
	if _, err = a.Restore(ctx, term, f, stale, Quarantine); err == nil {
		t.Fatal("late first release by old owner")
	}
	if _, err = a.Restore(ctx, h.term, f, stale, Quarantine); err == nil {
		t.Fatal("inherited release")
	}
	p, err = a.Reclaim(ctx, h.term, f)
	if err != nil || p.FenceGeneration != 2 {
		t.Fatal(p, err)
	}
	if again, err := a.Reclaim(ctx, h.term, f); err != nil || again != p {
		t.Fatal("repeated reclaim", err)
	}
	f.Epoch = h.term.Epoch
	f.Revision++
	f.FenceGeneration, f.ProofRevision = p.FenceGeneration, p.Revision
	if _, err = a.Restore(ctx, h.term, f, stale, Quarantine); err == nil {
		t.Fatal("stale permission")
	}
	if _, err = a.Restore(ctx, h.term, f, p, Released); err == nil {
		t.Fatal("skipped quarantine")
	}
	if lose {
		h.loseRecovery = true
		if _, err = a.Restore(ctx, h.term, f, p, Quarantine); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
		a = &Authority{Reader: h, Host: h, Dir: dir}
		if _, err = a.Restore(ctx, h.term, f, p, Quarantine); err == nil || h.recoveries != 1 {
			t.Fatal("repeated external recovery")
		}
		q, err := a.Query(ctx, h.term, f)
		if err != nil || q.State != RecoveryPending || q.Held(f) {
			t.Fatal(q, err)
		}
		if _, err = a.Restore(ctx, h.term, f, q, Quarantine); err == nil || h.recoveries != 1 {
			t.Fatal("reused pending recovery")
		}
		return
	}
	for _, next := range []string{Quarantine, ReplicaVerified, Released} {
		old := p
		p, err = a.Restore(ctx, h.term, f, p, next)
		if err != nil || p.State != next || p.Revision != old.Revision+1 {
			t.Fatal(p, err)
		}
		if _, err = a.Restore(ctx, h.term, f, old, next); err == nil {
			t.Fatal("stale restore replayed")
		}
	}
	if h.recoveries != 3 {
		t.Fatal(h.recoveries)
	}
}
