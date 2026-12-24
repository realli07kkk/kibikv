package etcd

import (
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/ops"
	v3 "go.etcd.io/etcd/client/v3"
)

func TestSharedWindowAndRollback(t *testing.T) {
	for _, submit := range []bool{false, true} {
		name := "before-submit"
		if submit {
			name = "after-submit"
		}
		t.Run(name, func(t *testing.T) {
			c := managedTestClients(t)()
			e, p := leaseWithWork(t, c, models.WorkPolicy{Enabled: true, Parallel: 1, Archive: true, Interval: 600})
			ctx := t.Context()
			valid := func() bool { return true }
			snap := func(term models.Term) *Snapshot { s, err := e.Snapshot(ctx, term, 0); checked(t, err); return s }
			status := func() int64 { s, err := c.ClusterStatus(p.ClusterIdentity); checked(t, err); return s.Revision }
			a := workLeader(t, e, "a", models.Ready)
			x, err := e.ClaimTask(ctx, a, snap(a), valid)
			checked(t, err)
			if x == nil || x.ID != ops.ScheduleID {
				t.Fatal("invalid setup")
			}
			if submit {
				_, err = e.SubmitTask(ctx, a, snap(a), *x, valid)
				checked(t, err)
			}
			checked(t, e.Release(ctx, a))
			b := workLeader(t, e, "b", models.RecoveryOnly)
			_, err = e.RecoverWork(ctx, b, snap(b), valid)
			checked(t, err)
			w, err := snap(b).Work()
			checked(t, err)
			r := w.Runs[x.Key()]
			if submit {
				ack := ops.SharedChange{Change: ops.Change{Action: "ack", ID: r.ID, Version: r.Version}, Window: r.At, Confirm: true}
				_, err = e.ChangeTask(ctx, b, snap(b), workOp(t, p.ClusterIdentity, "tasks/ack"), ack, valid)
				checked(t, err)
			} else {
				cancel := ops.SharedChange{Change: ops.Change{Action: "cancel", ID: r.ID, Version: w.Definitions[r.ID].Version}}
				_, err = e.ChangeTask(ctx, b, snap(b), workOp(t, p.ClusterIdentity, "tasks/cancel"), cancel, valid)
				checked(t, err)
			}
			w, err = snap(b).Work()
			checked(t, err)
			prior := w.Runs[x.Key()]
			if w.Busy() || submit && (prior.State != ops.Closed || prior.Outcome != ops.Unknown) || !submit && (prior.State != ops.Canceled || prior.Outcome != ops.NotSent) {
				t.Fatal("lost window evidence", prior)
			}
			checked(t, e.Release(ctx, b))
			id := uuid.NewString()
			err = c.ChangeLeaseMode("drain-lease", p, "owner", status(), id)
			if err != nil {
				t.Fatalf("unable to drain with no holder: %v", err)
			}
			checked(t, c.ChangeLeaseMode("disable-lease", p, "owner", status(), id))
			if err := c.ChangeLeaseMode("enable-lease", p, "owner", status(), ""); err != nil {
				t.Fatalf("unable to re-enable after review and rollback: %v", err)
			}
			e, err = c.Election(p, "owner")
			checked(t, err)
			next := workLeader(t, e, "a", models.Ready)
			w, err = snap(next).Work()
			checked(t, err)
			d := w.Definitions[x.ID]
			if d.Last != x.At || d.Due <= x.At || d.Revision <= x.Definition || w.Runs[x.Key()].Outcome != prior.Outcome || len(w.Runs) != 1 {
				t.Fatal("replayed old backup", d)
			}
			if ticket, err := e.ClaimTask(ctx, next, snap(next), valid); err != nil || ticket != nil {
				t.Fatal("immediate repeat", ticket, err)
			}
		})
	}
}
func TestSharedReceiptPagination(t *testing.T) {
	c := managedTestClients(t)()
	e, p := leaseWithWork(t, c, models.WorkPolicy{Enabled: true, Parallel: 1})
	ctx := t.Context()
	valid := func() bool { return true }
	term := workLeader(t, e, "a", models.Ready)
	snap := func() *Snapshot { s, err := e.Snapshot(ctx, term, 0); checked(t, err); return s }
	x := ops.SharedChange{Change: ops.Change{Action: "create", ID: "active-01", Spec: &ops.Spec{Kind: ops.Health, At: time.Now().Unix() + 7200}}}
	_, err := e.ChangeTask(ctx, term, snap(), workOp(t, p.ClusterIdentity, "tasks/create"), x, valid)
	checked(t, err)
	// 用满额计数和不可回收的首屏验证分页。
	old := time.Now().Add(-9 * 24 * time.Hour).UnixMilli()
	var batch []v3.Op
	for i := 0; i <= 512; i++ {
		rec := workOp(t, p.ClusterIdentity, "tasks/replace")
		u := uuid.MustParse(rec.ID)
		ms := old + int64(i)
		for j := 5; j >= 0; j-- {
			u[j] = byte(ms)
			ms >>= 8
		}
		rec.ID = u.String()
		rec.State = "committed"
		rec.Object = x.ID
		if i == 512 {
			rec.Action = "group/create"
			rec.Object = "77"
		}
		b, err := json.Marshal(rec)
		checked(t, err)
		batch = append(batch, v3.OpPut(e.receiptRoot()+rec.ID, string(b)))
		if len(batch) == 64 || i == 512 {
			_, err = c.client.Txn(ctx).Then(batch...).Commit()
			checked(t, err)
			batch = nil
		}
	}
	_, err = c.client.Put(ctx, e.receiptRoot()+"count", strconv.Itoa(maxReceipts))
	checked(t, err)
	w, err := snap().Work()
	checked(t, err)
	expired, err := e.expiredReceipts(ctx, w, time.Now())
	checked(t, err)
	if len(expired) != 1 {
		t.Fatal("missed second page", len(expired))
	}
	_, err = e.Submit(ctx, term, snap(), workOp(t, p.ClusterIdentity, "group/create"), 18, valid)
	if err != nil {
		t.Fatalf("unable to free the eligible receipt beyond first page: %v", err)
	}
	for key := range expired {
		got, err := c.client.Get(ctx, key)
		checked(t, err)
		if len(got.Kvs) != 0 {
			t.Fatal("receipt still present")
		}
	}
	_, err = c.client.Put(ctx, e.receiptRoot()+"count", strconv.Itoa(maxReceipts-receiptReserve))
	checked(t, err)
	if _, err = e.Submit(ctx, term, snap(), workOp(t, p.ClusterIdentity, "group/create"), 19, valid); err == nil {
		t.Fatal("used recovery reserve")
	}
	stop := ops.SharedChange{Change: ops.Change{Action: "cancel", ID: x.ID, Version: w.Definitions[x.ID].Version}}
	_, err = e.ChangeTask(ctx, term, snap(), workOp(t, p.ClusterIdentity, "tasks/cancel"), stop, valid)
	checked(t, err)
}
