package etcd

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/realli07kkk/kibikv/pkg/models"
)

func managedTestClients(t *testing.T) func() *Client {
	s := startEtcd(t, "http")
	s.waitReady(t, nil)
	cfg := &Config{Endpoints: []string{s.endpoint}, DialTimeout: time.Second, RequestTimeout: 2 * time.Second}
	return func() *Client { return newTestClient(t, cfg) }
}
func checked(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func newIdentity(name string) models.ClusterIdentity {
	return models.ClusterIdentity{ID: uuid.NewString(), Name: name, Generation: 1}
}
func acquireManaged(t *testing.T, c *Client, id models.ClusterIdentity, resources ...models.Resource) (*models.Store, *models.LockOwnership) {
	t.Helper()
	checked(t, c.PrepareCluster(id, "owner", resources, nil))
	s := models.NewStore(c, id.Name)
	o, err := s.AcquireLock(newIntegrationLockTopom(id.Name, "127.0.0.1:2001"))
	checked(t, err)
	c.BindCore(id.Name, o.CreateRevision)
	return s, o
}

func TestManagedPersistentE46AndHandoff(t *testing.T) {
	newClient := managedTestClients(t)
	legacy, managed := newClient(), newClient()
	id := newIdentity("orders")
	old := models.NewStore(legacy, id.Name)
	acquire := func() (*models.LockOwnership, error) {
		return old.AcquireLock(newIntegrationLockTopom(id.Name, "legacy"))
	}
	owner, err := acquire()
	checked(t, err)
	t.Run("single-lock", func(t *testing.T) {
		if err := managed.PrepareCluster(id, "owner", nil, nil); err == nil {
			t.Fatal("converted a running single Core")
		}
	})
	checked(t, old.ReleaseLock(owner))
	s, o := acquireManaged(t, managed, id)
	status, err := legacy.ClusterStatus(id)
	checked(t, err)
	if err := legacy.HandoffCluster(id, status.Revision); err == nil {
		t.Fatal("handoff with live lock")
	}
	info, err := s.ShowLock()
	checked(t, err)
	if info == nil || info.Lease != 0 || info.CreateRevision != o.CreateRevision {
		t.Fatal("missing persistent lock")
	}
	checked(t, managed.Close())
	t.Run("orphan", func(t *testing.T) {
		if _, err := acquire(); err == nil {
			t.Fatal("legacy stole orphan lock")
		}
		info, err := old.ShowLock()
		checked(t, err)
		if info == nil || info.CreateRevision != o.CreateRevision || info.Lease != 0 {
			t.Fatal("persistent owner changed after exit")
		}
	})
	if err := newClient().PrepareCluster(id, "wrong", nil, nil); err == nil {
		t.Fatal("accepted different control identity")
	}
	other := newClient()
	checked(t, other.PrepareCluster(id, "owner", nil, nil))
	current := models.NewStore(other, id.Name)
	if _, err := current.AcquireLock(newIntegrationLockTopom(id.Name, "new")); !errors.Is(err, models.ErrLockHeld) {
		t.Fatalf("reacquired orphan: %v", err)
	}
	checked(t, old.RemoveLock(o.CreateRevision))
	newOwner, err := current.AcquireLock(newIntegrationLockTopom(id.Name, "new"))
	checked(t, err)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range 10 {
		wg.Go(func() {
			<-start
			if _, err := acquire(); err == nil {
				t.Error("legacy bypassed directory")
			}
		})
	}
	close(start)
	checked(t, current.ReleaseLock(newOwner))
	wg.Wait()
	t.Run("released", func(t *testing.T) {
		if _, err := acquire(); err == nil {
			t.Fatal("empty lock allowed bypass")
		}
	})
	for _, bad := range []models.ClusterIdentity{newIdentity(id.Name), {ID: id.ID, Name: "renamed", Generation: 1}, {ID: id.ID, Name: id.Name, Generation: 2}} {
		if err := newClient().PrepareCluster(bad, "owner", nil, nil); err == nil {
			t.Fatal("accepted conflicting identity")
		}
	}
	if err := legacy.HandoffCluster(id, status.Revision-1); err == nil {
		t.Fatal("stale handoff succeeded")
	}
	checked(t, legacy.HandoffCluster(id, status.Revision))
	t.Run("handoff", func(t *testing.T) {
		if _, err := current.AcquireLock(newIntegrationLockTopom(id.Name, "new")); err == nil {
			t.Fatal("stale managed client after handoff")
		}
	})
	if err := newClient().PrepareCluster(id, "owner", nil, nil); err == nil {
		t.Fatal("managed auto-reclaim after handoff")
	}
	o, err = acquire()
	checked(t, err)
	checked(t, old.ReleaseLock(o))
	transferred, err := legacy.ClusterStatus(id)
	checked(t, err)
	checked(t, legacy.ReenrollCluster(id, transferred.Revision))
	t.Run("reenrolled", func(t *testing.T) {
		if _, err := acquire(); err == nil {
			t.Fatal("legacy acquired pending cluster")
		}
	})
	s, o = acquireManaged(t, newClient(), id)
	checked(t, s.ReleaseLock(o))
}

func TestManagedAtomicOwnershipAndRelease(t *testing.T) {
	newClient := managedTestClients(t)
	a, b := newClient(), newClient()
	x, y := newIdentity("orders"), newIdentity("payments")
	r := models.Resource{Kind: "server", ID: "server1", Address: "127.0.0.1:7000", BootID: "boot", Aliases: []string{"db.exAmple.:7000"}}
	alias := models.Resource{Kind: "server", ID: "server2", Address: "db.example:7000", BootID: "another"}
	sa, oa := acquireManaged(t, a, x, r)
	sb, ob := acquireManaged(t, b, y, alias)
	g := &models.Group{Id: 1}
	checked(t, sa.UpdateGroup(g))
	checked(t, sb.UpdateGroup(g))
	var ea, eb error
	var wg sync.WaitGroup
	wg.Go(func() { ea = a.ReserveServer(1, r.Address, r.BootID) })
	wg.Go(func() { eb = b.ReserveServer(1, alias.Address, alias.BootID) })
	wg.Wait()
	if (ea == nil) == (eb == nil) {
		t.Fatalf("expected one winner: %v, %v", ea, eb)
	}
	if ea != nil {
		a, b = b, a
		sa, sb = sb, sa
		oa, ob = ob, oa
		x, y = y, x
		r, alias = alias, r
	}
	g.Servers = []*models.GroupServer{{Addr: alias.Address}}
	if err := sb.UpdateGroup(g); err == nil {
		t.Fatal("group mutation without reservation")
	}
	if err := b.UpdateBatch(map[string][]byte{models.GroupPath(y.Name, 1): g.Encode()}); err == nil {
		t.Fatal("batch bypass")
	}
	g.Servers[0].Addr = r.Address
	checked(t, sa.UpdateGroup(g))
	status, err := a.ClusterStatus(x)
	checked(t, err)
	if len(status.Resources) != 1 || status.Resources[0].State != "Bound" {
		t.Fatalf("missing binding: %+v", status)
	}
	_, _, mod, _, err := a.ReadWithRevision(models.GroupPath(x.Name, 1))
	checked(t, err)
	if status.Resources[0].Revision != mod {
		t.Fatal("non-atomic membership")
	}
	g.Servers = nil
	checked(t, sa.UpdateGroup(g))
	if err := b.ReserveServer(1, alias.Address, alias.BootID); err == nil {
		t.Fatal("released before isolation")
	}
	status, err = a.ClusterStatus(x)
	checked(t, err)
	rev := status.Resources[0].Revision
	if err := a.ReleaseResource(x, r, rev); err == nil {
		t.Fatal("release while running")
	}
	checked(t, sa.ReleaseLock(oa))
	if err := a.ReleaseResource(x, r, mod); err == nil {
		t.Fatal("stale release")
	}
	checked(t, a.ReleaseResource(x, r, rev))
	checked(t, b.ReserveServer(1, alias.Address, alias.BootID))
	if err := a.ReleaseResource(x, r, rev); err == nil {
		t.Fatal("late release")
	}
	checked(t, sb.ReleaseLock(ob))
}

func TestManagedImportAndBootRefresh(t *testing.T) {
	newClient := managedTestClients(t)
	id := newIdentity("imported")
	admin := newClient()
	store := models.NewStore(admin, id.Name)
	server := models.Resource{Kind: "server", ID: "server", Address: "127.0.0.1:8901", BootID: "old"}
	p := models.Resource{Kind: "proxy", ID: "proxy", Token: "proxy-token", Address: "127.0.0.1:8902", Aliases: []string{"127.0.0.1:8903"}, BootID: "old"}
	checked(t, store.UpdateGroup(&models.Group{Id: 1, Servers: []*models.GroupServer{{Addr: server.Address}}}))
	checked(t, store.UpdateProxy(&models.Proxy{ProductName: id.Name, Token: p.Token, AdminAddr: p.Address, ProxyAddr: p.Aliases[0], StartTime: p.BootID}))
	verify := func(models.Resource) error { return nil }
	if err := newClient().PrepareCluster(id, "owner", nil, verify); err == nil {
		t.Fatal("undeclared import")
	}
	if _, err := store.AcquireLock(newIntegrationLockTopom(id.Name, "legacy")); err == nil {
		t.Fatal("legacy acquired pending cluster")
	}
	old := newClient()
	checked(t, old.PrepareCluster(id, "owner", []models.Resource{server, p}, verify))
	status, err := admin.ClusterStatus(id)
	checked(t, err)
	if len(status.Resources) != 2 {
		t.Fatalf("missing imported resources %+v", status)
	}
	for _, b := range status.Resources {
		next := b.Resource
		next.BootID = "new"
		if err := admin.RefreshBoot(id, next, b.Revision+1); err == nil {
			t.Fatal("stale identity update")
		}
		checked(t, admin.RefreshBoot(id, next, b.Revision))
	}
	if _, err := models.NewStore(old, id.Name).AcquireLock(newIntegrationLockTopom(id.Name, "old")); err == nil {
		t.Fatal("old inventory admitted")
	}
	if err := newClient().PrepareCluster(id, "owner", []models.Resource{server, p}, verify); err == nil {
		t.Fatal("old boot admitted")
	}
	server.BootID, p.BootID = "new", "new"
	checked(t, newClient().PrepareCluster(id, "owner", []models.Resource{server, p}, verify))
	updated, err := store.LoadProxy(p.Token, true)
	checked(t, err)
	if updated.StartTime != p.BootID || !updated.ReinitRequired {
		t.Fatal("stale proxy remained active")
	}
}

func TestManagedLeaseNeverDowngrades(t *testing.T) {
	newClient := managedTestClients(t)
	c := newClient()
	id := newIdentity("other")
	m, err := c.lookupCluster(id)
	checked(t, err)
	m.Authority = "owner"
	checked(t, c.setRecord(m, models.ManagedLease, "Active"))
	if err := c.PrepareCluster(id, "owner", nil, nil); err == nil {
		t.Fatal("lease downgraded")
	}
	if _, err := models.NewStore(c, id.Name).AcquireLock(newIntegrationLockTopom(id.Name, "legacy")); err == nil {
		t.Fatal("legacy acquired leased cluster")
	}
}

// 只丢弃已经提交的事务响应。另一连接必须能从归属记录、地址索引和拓扑核对结果。
func TestSharedResourceLostReply(t *testing.T) {
	client := managedTestClients(t)
	a, b, review := client(), client(), client()
	x, y := newIdentity("orders"), newIdentity("payments")
	r := models.Resource{Kind: "server", ID: "original", Address: "127.0.0.1:7022", BootID: "one", Aliases: []string{"peer.example:7022"}}
	next := models.Resource{Kind: "server", ID: "other", Address: "peer.example:7022", BootID: "two"}
	sa, oa := acquireManaged(t, a, x, r)
	sb, ob := acquireManaged(t, b, y, next)
	empty := &models.Group{Id: 1}
	checked(t, sa.UpdateGroup(empty))
	checked(t, sb.UpdateGroup(empty))
	lose := func(confirm bool, write func() error) {
		t.Helper()
		kv := a.client.KV
		defer func() { a.client.KV = kv }()
		drop := &dropResponses{kv, 1}
		a.client.KV = drop
		before := a.CoordinatorStats().ConfirmedWrites
		err := write()
		if drop.remaining != 0 {
			t.Fatal("did not lose transaction reply")
		}
		// 成员变更能用旧版本与目标内容进行读回确认。预留和释放不自动重试。
		if confirm {
			checked(t, err)
			if a.CoordinatorStats().ConfirmedWrites != before+1 {
				t.Fatal("missing read-back confirmation")
			}
		} else if !errors.Is(err, context.DeadlineExceeded) || a.CoordinatorStats().ConfirmedWrites != before {
			t.Fatalf("missing transaction uncertainty: %v", err)
		}
	}
	check := func(state string) BindingStatus {
		t.Helper()
		status, err := review.ClusterStatus(x)
		checked(t, err)
		if len(status.Resources) != 1 {
			t.Fatalf("%s: missing owner", state)
		}
		owner := status.Resources[0]
		if owner.ClusterIdentity != x || !sameResource(owner.Resource, r) || owner.State != state || owner.Target != models.GroupPath(x.Name, 1) || owner.Operation == "" {
			t.Fatalf("incorrect %s owner", state)
		}
		keys, err := resourceKeys(r)
		checked(t, err)
		for _, key := range keys {
			_, _, rev, _, err := review.ReadWithRevision(key)
			checked(t, err)
			if rev != owner.Revision {
				t.Fatalf("%s alias revision %d != %d", state, rev, owner.Revision)
			}
		}
		if b.ReserveServer(1, next.Address, next.BootID) == nil {
			t.Fatalf("alias reused while %s", state)
		}
		return owner
	}
	lose(false, func() error { return a.ReserveServer(1, r.Address, r.BootID) })
	reserved := check("Reserved")
	group := &models.Group{Id: 1, Servers: []*models.GroupServer{{Addr: r.Address}}}
	lose(true, func() error { return sa.UpdateGroup(group) })
	bound := check("Bound")
	_, _, rev, _, err := review.ReadWithRevision(models.GroupPath(x.Name, 1))
	checked(t, err)
	if rev != bound.Revision || bound.Revision <= reserved.Revision || bound.Operation != reserved.Operation {
		t.Fatal("ownership not atomically bound")
	}
	lose(true, func() error { return sa.UpdateGroup(empty) })
	release := check("Releasing")
	if release.Revision <= bound.Revision || release.Operation != bound.Operation {
		t.Fatal("lost binding history")
	}
	checked(t, sa.ReleaseLock(oa))
	lose(false, func() error { return a.ReleaseResource(x, r, release.Revision) })
	status, err := review.ClusterStatus(x)
	checked(t, err)
	if len(status.Resources) != 0 {
		t.Fatal("stale binding after release")
	}
	_, _, rev, _, err = review.ReadWithRevision(controlRoot + "released/" + release.Operation)
	checked(t, err)
	if rev <= release.Revision {
		t.Fatal("missing release receipt")
	}
	checked(t, b.ReserveServer(1, next.Address, next.BootID))
	if a.ReleaseResource(x, r, release.Revision) == nil {
		t.Fatal("old owner repeated release")
	}
	status, err = review.ClusterStatus(y)
	checked(t, err)
	if len(status.Resources) != 1 || !sameResource(status.Resources[0].Resource, next) || status.Resources[0].State != "Reserved" {
		t.Fatal("old release damaged replacement")
	}
	checked(t, sb.ReleaseLock(ob))
}
