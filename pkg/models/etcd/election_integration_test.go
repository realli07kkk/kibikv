package etcd

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/realli07kkk/kibikv/pkg/models"
	v3 "go.etcd.io/etcd/client/v3"
)

func leaseFixture(t *testing.T, c *Client) (*Election, models.ControlPlan) {
	t.Helper()
	return leaseWithWork(t, c, models.WorkPolicy{})
}
func leaseWithWork(t *testing.T, c *Client, work models.WorkPolicy) (*Election, models.ControlPlan) {
	t.Helper()
	id := newIdentity("ha")
	p := models.ControlPlan{Work: work, ClusterIdentity: id, EtcdID: c.clusterID, Protocol: models.LeaseProtocol, Nodes: map[string]string{"a": "a:1", "b": "b:2"}, Fingerprint: "test", TTL: 5, Deadline: 3, Retry: 1, DrainTimeout: 4, MetadataWrites: true}
	checked(t, c.PrepareCluster(id, "owner", nil, nil))
	status, err := c.ClusterStatus(id)
	checked(t, err)
	checked(t, c.ChangeLeaseMode("enable-lease", p, "owner", status.Revision, ""))
	e, err := c.Election(p, "owner")
	checked(t, err)
	return e, p
}

func TestLeaseFencesAndReceipts(t *testing.T) {
	clients := managedTestClients(t)
	c := clients()
	e, p := leaseFixture(t, c)
	ctx := t.Context()
	wrong := p
	wrong.OnlineSlotMoves = true
	if _, err := c.Election(wrong, "owner"); !errors.Is(err, ErrControlChanged) {
		t.Fatal("slot move plan drift accepted", err)
	}
	wrong.MetadataWrites = false
	if err := wrong.ValidatePlan(); err == nil {
		t.Fatal("slot moves accepted without metadata writes")
	}
	wrong = p
	wrong.Fingerprint = "different"
	if _, err := c.Election(wrong, "owner"); err == nil {
		t.Fatal("drift accepted")
	}
	if err := clients().PrepareCluster(p.ClusterIdentity, "owner", nil, nil); err == nil {
		t.Fatal("persistent allowed")
	}
	if err := clients().RestoreTopology(p.Name, map[string][]byte{models.GroupPath(p.Name, 7): (&models.Group{Id: 7}).Encode()}); err == nil {
		t.Fatal("restored into managed namespace while lock empty")
	}
	early, err := e.Campaign(ctx, "a", uuid.NewString())
	checked(t, err)
	if _, err := e.Campaign(ctx, "b", uuid.NewString()); !errors.Is(err, ErrOccupied) {
		t.Fatalf("contender bypassed: %v", err)
	}
	if ok, err := c.DeleteByCreateRevision(models.LockPath(p.Name), early.Term.Epoch); ok || err != nil {
		t.Fatal("generic unlock accepted", err)
	}
	current, err := e.Publish(ctx, early, models.Ready)
	checked(t, err)
	if err = e.Release(ctx, early.Term); err == nil {
		t.Fatal("earlier phase release accepted")
	}
	forged := current.Term
	forged.Owner = uuid.NewString()
	if e.Release(ctx, forged) == nil {
		t.Fatal("foreign release")
	}
	if _, err = e.Snapshot(ctx, forged, 0); err == nil {
		t.Fatal("foreign snapshot")
	}
	if _, err = e.Snapshot(ctx, current.Term, 1<<60); !errors.Is(err, ErrStaleRead) {
		t.Fatal("stale read accepted", err)
	}
	s, err := e.Snapshot(ctx, current.Term, 0)
	checked(t, err)
	id, err := uuid.NewV7()
	checked(t, err)
	op := models.OperationReceipt{ID: id.String(), ClusterIdentity: p.ClusterIdentity, Actor: "alice", Role: "admin", Action: "group/create", Digest: "one"}
	valid := func() bool { return true }
	if _, err = e.Submit(ctx, current.Term, s, op, 1, func() bool { return false }); !errors.Is(err, ErrNotLeader) {
		t.Fatal("local permission ignored", err)
	}
	got, err := e.Submit(ctx, current.Term, s, op, 1, valid)
	checked(t, err)
	if got.Revision <= s.Revision() {
		t.Fatal("missing commit revision")
	}
	if _, err = e.Receipt(ctx, op.ID, "bob", op.Role); !errors.Is(err, ErrNoReceipt) {
		t.Fatal("foreign receipt")
	}
	if old, err := e.Submit(ctx, current.Term, s, op, 1, valid); err != nil || old != got {
		t.Fatal("receipt replay", err)
	}
	op.Digest = "two"
	if _, err = e.Submit(ctx, current.Term, s, op, 2, valid); !errors.Is(err, ErrConflict) {
		t.Fatal("conflicting replay", err)
	}
	next, err := uuid.NewV7()
	checked(t, err)
	op.ID = next.String()
	if _, err = e.Submit(ctx, current.Term, s, op, 2, valid); !errors.Is(err, ErrConflict) {
		t.Fatal("stale business snapshot", err)
	}
	s, err = e.Snapshot(ctx, current.Term, got.Revision)
	checked(t, err)
	checked(t, e.Release(ctx, current.Term))
	after, err := e.Campaign(ctx, "b", uuid.NewString())
	checked(t, err)
	if _, err = e.Submit(ctx, current.Term, s, op, 2, valid); err == nil {
		t.Fatal("expired leader committed")
	}
	if c.CheckTerm(ctx, current.Term) == nil || e.Release(ctx, current.Term) == nil {
		t.Fatal("old term accepted")
	}
	checked(t, c.CheckTerm(ctx, after.Term))
	if err = e.checkHistory(after.Revision+1, after.Revision, p.EtcdID); !errors.Is(err, ErrNoProgress) {
		t.Fatal("regression ignored")
	}
	if e.checkHistory(0, after.Revision, p.EtcdID+1) == nil {
		t.Fatal("other etcd accepted")
	}
	_, err = c.client.Compact(ctx, after.Revision)
	checked(t, err)
	watch, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	e.WaitChange(watch, 1)
	if watch.Err() != nil {
		t.Fatal("compacted watch did not wake up")
	}
	if v, err := e.Observe(ctx); err != nil || v.Term != after.Term {
		t.Fatal("watch changed owner", err)
	}
	checked(t, e.Release(ctx, after.Term))
}

func TestLeaseDrainAndRollback(t *testing.T) {
	clients := managedTestClients(t)
	c := clients()
	e, p := leaseFixture(t, c)
	ctx := t.Context()
	status := func() *ClusterStatus { s, err := c.ClusterStatus(p.ClusterIdentity); checked(t, err); return s }
	v, err := e.Campaign(ctx, "a", uuid.NewString())
	checked(t, err)
	op := uuid.NewString()
	checked(t, c.ChangeLeaseMode("drain-lease", p, "owner", status().Revision, op))
	draining := status()
	if draining.DrainID != op || draining.State != "Draining" || c.CheckTerm(ctx, v.Term) == nil {
		t.Fatal("drain not fencing")
	}
	if c.ChangeLeaseMode("disable-lease", p, "owner", draining.Revision, op) == nil {
		t.Fatal("removed live lock")
	}
	e.revoke(v3.LeaseID(v.Term.Lease))
	if c.ChangeLeaseMode("abort-drain", p, "owner", draining.Revision, uuid.NewString()) == nil {
		t.Fatal("unrelated drain aborted")
	}
	checked(t, c.ChangeLeaseMode("abort-drain", p, "owner", draining.Revision, op))
	if c.ChangeLeaseMode("disable-lease", p, "owner", draining.Revision, op) == nil {
		t.Fatal("completed aborted drain")
	}
	if _, err = e.Observe(ctx); !errors.Is(err, ErrControlChanged) {
		t.Fatal("old client re-entered")
	}
	newID := uuid.NewString()
	checked(t, c.ChangeLeaseMode("drain-lease", p, "owner", status().Revision, newID))
	checked(t, c.ChangeLeaseMode("disable-lease", p, "owner", status().Revision, newID))
	if status().Mode != models.ManagedPersistent {
		t.Fatal("persistent not restored")
	}
	s, o := acquireManaged(t, clients(), p.ClusterIdentity)
	checked(t, s.ReleaseLock(o))
}

func TestLeaseOperationWindow(t *testing.T) {
	id, err := uuid.NewV7()
	checked(t, err)
	now := time.Now()
	checked(t, validOperationID(id.String(), now))
	for _, bad := range []time.Time{now.Add(6 * time.Minute), now.Add(-time.Minute)} {
		if !errors.Is(validOperationID(id.String(), bad), ErrExpired) {
			t.Fatal("accepted outside original window")
		}
	}
}

// 在真实服务端提交之后丢弃回执，不替换事务或比较条件。
type dropResponses struct {
	v3.KV
	remaining int
}
type dropTxn struct {
	v3.Txn
	drops *dropResponses
}

func (d *dropResponses) Txn(ctx context.Context) v3.Txn { return &dropTxn{d.KV.Txn(ctx), d} }
func (d *dropTxn) If(c ...v3.Cmp) v3.Txn                { d.Txn = d.Txn.If(c...); return d }
func (d *dropTxn) Then(ops ...v3.Op) v3.Txn             { d.Txn = d.Txn.Then(ops...); return d }
func (d *dropTxn) Commit() (*v3.TxnResponse, error) {
	r, err := d.Txn.Commit()
	if err == nil && d.drops.remaining > 0 {
		d.drops.remaining--
		return nil, context.DeadlineExceeded
	}
	return r, err
}
func TestLeaseLostCampaignReply(t *testing.T) {
	c := managedTestClients(t)()
	e, _ := leaseFixture(t, c)
	ctx := t.Context()
	kv := c.client.KV
	defer func() { c.client.KV = kv }()
	c.client.KV = &dropResponses{kv, 1}
	v, err := e.Campaign(ctx, "a", uuid.NewString())
	checked(t, err)
	if v.Term.Phase != models.Recovering || v.Term.Epoch != v.Term.Mod {
		t.Fatal("unconfirmed owner")
	}
	checked(t, e.Release(ctx, v.Term))
	c.client.KV = &dropResponses{kv, 2}
	if _, err = e.Campaign(ctx, "b", uuid.NewString()); !errors.Is(err, models.ErrResultUnknown) {
		t.Fatalf("unknown election returned %v", err)
	}
	actual, err := e.Observe(ctx)
	checked(t, err)
	if actual.Term.Epoch != 0 {
		t.Fatal("abandoned grant retained")
	}
}

type releaseLeaseObserver struct {
	v3.Lease
	deadline time.Time
	calls    int
}

func (l *releaseLeaseObserver) Revoke(ctx context.Context, id v3.LeaseID) (*v3.LeaseRevokeResponse, error) {
	l.deadline, _ = ctx.Deadline()
	l.calls++
	return l.Lease.Revoke(ctx, id)
}

type releaseTxnObserver struct {
	v3.KV
	calls int
}

func (o *releaseTxnObserver) Txn(ctx context.Context) v3.Txn {
	o.calls++
	return o.KV.Txn(ctx)
}
func TestSharedReleaseRemainingBudget(t *testing.T) {
	c := managedTestClients(t)()
	e, _ := leaseFixture(t, c)
	a := workLeader(t, e, "a", models.Ready)
	lease := &releaseLeaseObserver{Lease: c.client.Lease}
	tx := &releaseTxnObserver{KV: c.client.KV}
	c.client.Lease, c.client.KV = lease, tx
	defer func() { c.client.Lease, c.client.KV = lease.Lease, tx.KV }()
	expired, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	if err := e.Release(expired, a); !errors.Is(err, context.DeadlineExceeded) || tx.calls != 0 || lease.calls != 0 {
		t.Errorf("ran expired release: %v, tx=%d, revoke=%d", err, tx.calls, lease.calls)
	}
	bound := time.Now().Add(800 * time.Millisecond)
	ctx, stop := context.WithDeadline(t.Context(), bound)
	defer stop()
	checked(t, e.Release(ctx, a))
	if lease.calls != 1 || lease.deadline.IsZero() || lease.deadline.After(bound) {
		t.Fatal("lease revoke received a fresh deadline", lease.calls, lease.deadline.Sub(bound))
	}
}
