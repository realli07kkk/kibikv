package etcd

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/ops"
	v3 "go.etcd.io/etcd/client/v3"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestSharedRelocationReservation(t *testing.T) {
	for _, scenario := range []string{"success", "lost-response", "lease-lost", "busy", "lost-owner", "phase-changed", "pending-changed"} {
		t.Run(scenario, func(t *testing.T) {
			c := managedTestClients(t)()
			e, p := leaseWithWork(t, c, models.WorkPolicy{Enabled: true, Parallel: 1})
			ctx := t.Context()
			a := workLeader(t, e, "a", models.Ready)
			valid := func() bool { return true }
			snap := func() *Snapshot { s, err := e.Snapshot(ctx, a, 0); checked(t, err); return s }
			if scenario == "busy" {
				x := ops.SharedChange{Change: ops.Change{Action: "create", ID: "pending-01", Spec: &ops.Spec{Kind: ops.Health}}}
				_, err := e.ChangeTask(ctx, a, snap(), workOp(t, p.ClusterIdentity, "tasks/create"), x, valid)
				checked(t, err)
			}
			version := strings.Repeat("a", 64)
			reservation, err := e.reserveRelocation(ctx, a, "b", uuid.NewString(), version)
			checked(t, err)
			if e.SetMaintenance(ctx, "b", uuid.NewString(), false) == nil {
				t.Fatal("concurrent maintenance accepted")
			}
			state := snap()
			if e.ReleaseTo(ctx, a, state, reservation, strings.Repeat("b", 64), valid) == nil {
				t.Fatal("wrong plan accepted")
			}
			if e.ReleaseTo(ctx, a, state, reservation, version, func() bool { return false }) == nil {
				t.Fatal("expired owner released")
			}
			// 目录新增和事务条件超限均不能提前交回。核对预留和源锁原样保留。
			if scenario == "success" {
				_, _, guard, err := c.PlacementCatalog(ctx)
				checked(t, err)
				many := guard
				many.conditions = make([]v3.Cmp, 128)
				for i := range many.conditions {
					many.conditions[i] = guard.conditions[0]
				}
				if err = e.ReleaseTo(ctx, a, state, reservation, version, valid, many); !errors.Is(err, ErrUnsafe) {
					t.Fatal("oversize transaction", err)
				}
				key := directoryKey(uuid.NewString())
				_, err = c.client.Put(ctx, key, "late-registration")
				checked(t, err)
				err = e.ReleaseTo(ctx, a, state, reservation, version, valid, guard)
				if !errors.Is(err, ErrConflict) {
					t.Fatal("directory add ignored", err)
				}
				_, err = c.client.Delete(ctx, key)
				checked(t, err)
				again := snap()
				old, err := again.Relocation()
				if err != nil || old == nil || *old != reservation || again.term != a {
					t.Fatal("unexpected release", err)
				}
			}
			switch scenario {
			case "phase-changed":
				defer e.revoke(v3.LeaseID(reservation.Lease))
				v, err := e.Observe(ctx)
				checked(t, err)
				v, err = e.Publish(ctx, v, models.RecoveryOnly)
				checked(t, err)
				v, err = e.Publish(ctx, v, models.Ready)
				checked(t, err)
				a = v.Term
				if e.ReleaseTo(ctx, a, snap(), reservation, version, valid) == nil {
					t.Fatal("reused reservation across phase changes")
				}
				snap()
				return
			case "pending-changed":
				defer e.revoke(v3.LeaseID(reservation.Lease))
				other := p
				other.ID = uuid.NewString()
				other.Name = "other"
				peer := &Election{plan: other, c: c, m: &management{clusterRecord: clusterRecord{ClusterIdentity: other.ClusterIdentity}}}
				guard, err := peer.PlacementGuard(ctx, LeadershipView{Revision: state.Revision()})
				checked(t, err)
				key := models.LockPath(other.Name)
				_, err = c.client.Put(ctx, key, "occupied")
				checked(t, err)
				if !errors.Is(e.ReleaseTo(ctx, a, state, reservation, version, valid, guard), ErrConflict) {
					t.Fatal("other cluster changed before release")
				}
				snap()
				_, err = c.client.Delete(ctx, key)
				checked(t, err)
				checked(t, e.ReleaseTo(ctx, a, state, reservation, version, valid, guard))
				return
			case "busy":
				defer e.revoke(v3.LeaseID(reservation.Lease))
				if !errors.Is(e.ReleaseTo(ctx, a, state, reservation, version, valid), ErrUnsafe) {
					t.Fatal("busy cluster moved")
				}
				snap()
				return
			case "lease-lost":
				e.revoke(v3.LeaseID(reservation.Lease))
				if e.ReleaseTo(ctx, a, state, reservation, version, valid) == nil {
					t.Fatal("expired reservation moved")
				}
				snap()
				return
			case "lost-owner":
				checked(t, e.Release(ctx, a))
				if _, err = e.acceptRelocation(ctx, reservation, a, nil); err == nil {
					t.Fatal("unconfirmed handoff used")
				}
				workLeader(t, e, "b", models.Ready)
				return
			}
			if scenario == "lost-response" {
				// 仅丢弃持久事务的应答，真实锁、退出记录和原预留保留在 etcd 中。
				kv := c.client.KV
				drop := &dropResponses{kv, 1}
				c.client.KV = drop
				err = e.ReleaseTo(ctx, a, state, reservation, version, valid)
				c.client.KV = kv
				if drop.remaining != 0 || !errors.Is(err, models.ErrResultUnknown) {
					t.Fatal("wrong lost response classification", err)
				}
				if err = c.CheckTerm(ctx, a); err == nil {
					t.Fatal("old owner can still issue commands")
				}
				if _, err = e.Snapshot(ctx, a, 0); err == nil {
					t.Fatal("old snapshot accepted after release")
				}
			} else {
				checked(t, e.ReleaseTo(ctx, a, state, reservation, version, valid))
			}
			if _, err = e.Campaign(ctx, "a", uuid.NewString()); err == nil {
				t.Fatal("old node bypassed reservation")
			}
			b, err := e.acceptRelocation(ctx, reservation, a, nil)
			checked(t, err)
			if b.Term.NodeID != "b" || b.Term.Epoch <= a.Epoch || b.Term.BootID != reservation.Boot || b.Term.Phase != models.Recovering {
				t.Fatal(b.Term)
			}
			h, err := e.History(ctx, b.Term)
			checked(t, err)
			if len(h.Previous) != 1 || h.Previous[0].Reason != "capacity_relocation" {
				t.Fatal(h)
			}
			if e.ReleaseTo(ctx, a, state, reservation, version, valid) == nil {
				t.Fatal("old owner released new lock")
			}
		})
	}
}

func TestSharedRelocationWriteError(t *testing.T) {
	if relocationWriteError(status.Error(codes.PermissionDenied, "read denied")) != ErrUnsafe ||
		relocationWriteError(context.DeadlineExceeded) != models.ErrResultUnknown {
		t.Fatal("lost commit uncertainty")
	}
}

// 用独立角色核对真实比较权限。其他集群只授予放置所需的读权限。
func TestSharedRelocationACL(t *testing.T) {
	t.Run("pending", func(t *testing.T) { checkRelocationACL(t, false) })
	t.Run("shared-work", func(t *testing.T) { checkRelocationACL(t, true) })
}

func checkRelocationACL(t *testing.T, withWork bool) {
	srv := startEtcd(t, "http", "--auth-token", "simple")
	srv.waitReady(t, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cfg := &Config{Endpoints: []string{srv.endpoint}, RequestTimeout: 3 * time.Second, DialTimeout: 2 * time.Second}
	boot := newTestClient(t, cfg)
	_, plan := leaseFixture(t, newTestClient(t, cfg))
	other := plan
	other.ClusterIdentity = newIdentity("peer")
	if withWork {
		other.Work = models.WorkPolicy{Enabled: true, Parallel: 1}
	}
	checked(t, boot.PrepareCluster(other.ClusterIdentity, "owner", nil, nil))
	state, err := boot.ClusterStatus(other.ClusterIdentity)
	checked(t, err)
	checked(t, boot.ChangeLeaseMode("enable-lease", other, "owner", state.Revision, ""))
	const password = "local-test-only"
	for _, name := range []string{"root", "local", "compare"} {
		_, err = boot.client.UserAdd(ctx, name, password)
		checked(t, err)
		_, err = boot.client.RoleAdd(ctx, name)
		checked(t, err)
		_, err = boot.client.UserGrantRole(ctx, name, name)
		checked(t, err)
		if name == "root" {
			continue
		}
		grant := func(key, end string, perm v3.PermissionType) {
			t.Helper()
			_, e := boot.client.RoleGrantPermission(ctx, name, key, end, perm)
			checked(t, e)
		}
		prefix := models.ProductDir(plan.Name) + "/"
		grant(prefix, v3.GetPrefixRangeEnd(prefix), v3.PermissionType(v3.PermReadWrite))
		grant(directoryKey(plan.ID), "", v3.PermissionType(v3.PermRead))
		if name == "compare" {
			for _, key := range []string{managementKey(other.Name), directoryKey(other.ID), restorePath(other.Name), controlKey(other.Name), models.LockPath(other.Name), movePath(other.Name), transferPath(other.Name), models.FailoverPath(other.Name), relocationKey(other.Name)} {
				grant(key, "", v3.PermissionType(v3.PermRead))
			}
			key := maintenanceKey(other.Name, "")
			grant(key, v3.GetPrefixRangeEnd(key), v3.PermissionType(v3.PermRead))
		}
	}
	_, err = boot.client.AuthEnable(ctx)
	checked(t, err)
	as := func(user string) *Client {
		cfg := *cfg
		cfg.Username, cfg.Password = user, Secret(password)
		return newTestClient(t, &cfg)
	}
	admin := as("root")
	leader, err := admin.Election(plan, "owner")
	checked(t, err)
	peer, err := as("root").Election(other, "owner")
	checked(t, err)
	limited, err := as("local").Election(plan, "owner")
	checked(t, err)
	reader := as("compare")
	approved, err := reader.Election(plan, "owner")
	checked(t, err)
	if withWork {
		workLeader(t, peer, "a", models.Ready)
	}
	term := workLeader(t, leader, "a", models.Ready)
	ver := strings.Repeat("a", 64)
	r, err := leader.reserveRelocation(ctx, term, "b", uuid.NewString(), ver)
	checked(t, err)
	defer leader.revoke(v3.LeaseID(r.Lease))
	snap, err := leader.Snapshot(ctx, term, 0)
	checked(t, err)
	view, err := peer.Observe(ctx)
	checked(t, err)
	guard, err := peer.PlacementGuard(ctx, view)
	checked(t, err)
	release := func(e *Election) error {
		return e.ReleaseTo(ctx, term, snap, r, ver, func() bool { return true }, guard)
	}
	if err = release(limited); !errors.Is(err, ErrUnsafe) {
		t.Fatalf("missing peer reads: %v", err)
	}
	current, err := leader.Observe(ctx)
	checked(t, err)
	if current.Term != term {
		t.Fatal("failed comparison dropped lock")
	}
	if _, err = reader.client.Put(ctx, models.LockPath(other.Name), "forbidden"); Classify(err) != KindRejected {
		t.Fatalf("peer lock write: %v", err)
	}
	if withWork {
		if guard.WorkRevision <= 0 || guard.Busy {
			t.Fatal("missing idle peer work state")
		}
		if err = release(approved); !errors.Is(err, ErrUnsafe) {
			t.Fatalf("missing peer work read: %v", err)
		}
		current, err = leader.Observe(ctx)
		checked(t, err)
		if current.Term != term {
			t.Fatal("missing peer work permissions dropped lock")
		}
		key := workKey(other.ClusterIdentity)
		_, err = admin.client.RoleGrantPermission(ctx, "compare", key, "", v3.PermissionType(v3.PermRead))
		checked(t, err)
		if _, err = reader.client.Put(ctx, key, "forbidden"); Classify(err) != KindRejected {
			t.Fatalf("peer work write: %v", err)
		}
	}
	checked(t, release(approved))
	current, err = leader.Observe(ctx)
	checked(t, err)
	if current.Term.Epoch != 0 {
		t.Fatal("comparison did not release lock")
	}
}
