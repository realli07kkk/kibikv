//go:build unix

package main

import (
	"context"
	"fmt"
	"os/exec"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/failover"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/models/etcd"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	goredis "github.com/redis/go-redis/v9"
)

type livePermit struct {
	*etcd.MoveLease
	want         failover.MigrationPermit
	observe      func(context.Context) error
	result       string
	publications int
}

func (a *livePermit) CheckMove(ctx context.Context, t models.Term, p failover.MigrationPermit) error {
	if !reflect.DeepEqual(a.want, p) || t.Phase != models.Ready {
		return failover.ErrDenied
	}
	if a.observe != nil {
		if err := a.observe(ctx); err != nil {
			return err
		}
	}
	return a.MoveLease.CheckMove(ctx, t, p)
}

func (a *livePermit) PublishMove(ctx context.Context, t models.Term, r failover.MigrationRecord) error {
	a.publications++
	if a.result == "denied" {
		return failover.ErrDenied
	}
	if err := a.MoveLease.PublishMove(ctx, t, r); err != nil {
		return err
	}
	if a.result == "unknown" {
		return models.ErrResultUnknown
	}
	return nil
}

func TestManagedMigrationLive(t *testing.T) {
	for _, method := range []int{models.ForwardSync, models.ForwardSemiAsync} {
		for _, outcome := range []string{"commit", "revoked", "late", "changed", "redirect", "planned", "sentinel", "restart", "unknown", "denied", "close", "sweep-close", "db-count", "not-empty"} {
			t.Run(fmt.Sprintf("%d/%s", method, outcome), func(t *testing.T) {
				ctx := t.Context()
				src, dst := startGuarded(t, "cluster0", "source", ""), startGuarded(t, "cluster0", "target", "")
				const k = "real{transfer}"
				slot := int(proxy.Hash([]byte(k)) % models.MaxSlotNum)
				key := consoleauth.NewKey()
				cfg := proxy.NewDefaultConfig()
				cfg.ProductName, cfg.ProductAuth = "cluster0", "backend-cluster0"
				cfg.AdminAddr, cfg.ProxyAddr = "127.0.0.1:0", "127.0.0.1:0"
				cfg.ProxyHeapPlaceholder, cfg.ProxyMaxOffheapBytes = 0, 0
				cfg.BackendNumberDatabases = 16
				if outcome == "db-count" {
					cfg.BackendNumberDatabases = 1
				}
				evidence := models.MasterEvidence{}.Promotion()
				var entry *proxy.Proxy
				f := newHA(t, 1, func(f *haFixture, s *clusterSpec) {
					s.HA.TTL = 30
					var err error
					entry, err = proxy.New(cfg, proxy.WithControl(s.ClusterIdentity, f.manifest.Nodes["a"], key, f.client))
					mustNode(t, err)
					t.Cleanup(func() { entry.SetTopomAdminAddr(""); entry.Close() })
					m := *entry.Model()
					s.Resources = []models.Resource{src.Resource, dst.Resource, {Kind: "proxy", ID: "entry", Address: m.AdminAddr, Aliases: []string{m.ProxyAddr}, Token: m.Token, BootID: m.StartTime}}
					m.StopDigest = ""
					m.ReinitRequired = true
					st := models.NewStore(f.client, s.Name)
					mustNode(t, st.UpdateProxy(&m))
					for i, addr := range []string{src.Address, dst.Address} {
						group := &models.Group{Id: i + 1, Servers: []*models.GroupServer{{Addr: addr}}}
						if i == 1 {
							group.Master = evidence
						}
						mustNode(t, st.UpdateGroup(group))
					}
					mustNode(t, st.UpdateSlotMapping(&models.SlotMapping{Id: slot, GroupId: 1}))
				})
				e := f.elections[0]
				view, err := e.Campaign(ctx, "a", uuid.NewString())
				mustNode(t, err)
				term := view.Term
				m := entry.Model()
				api := proxy.NewApiClient(m.AdminAddr)
				api.SetXAuth(cfg.ProductName, cfg.ProductAuth, m.Token)
				admission := models.Admission{Term: term, Token: m.Token, StartTime: m.StartTime}
				mustNode(t, api.Admit(ctx, admission, nil, key))
				stable := &proxy.StableConfig{Slots: make([]*models.Slot, models.MaxSlotNum)}
				for i := range stable.Slots {
					stable.Slots[i] = &models.Slot{Id: i, DispatchEpoch: term.Epoch, DispatchSeq: 1, ForwardMethod: method}
				}
				stable.Slots[slot].BackendAddr = src.Address
				stable.Slots[slot].BackendAddrGroupId = 1
				digest, err := api.AdmitWithReceipt(ctx, admission, stable, key)
				mustNode(t, err)
				snap, err := e.Snapshot(ctx, term, 0)
				mustNode(t, err)
				mustNode(t, e.ConfirmAdmission(ctx, term, snap, m, digest, func() bool { return true }))
				view, err = e.Publish(ctx, view, models.Ready)
				mustNode(t, err)
				term = view.Term
				snap, err = e.Snapshot(ctx, term, 0)
				mustNode(t, err)
				permit := failover.MigrationPermit{ClusterIdentity: term.ClusterIdentity, MigrationID: uuid.NewString(), Epoch: term.Epoch, Version: 1, Slot: slot, Databases: int(cfg.BackendNumberDatabases), TargetMaster: evidence, Method: method, SourceBoot: src.BootID, TargetBoot: dst.BootID, SourceGroup: 1, TargetGroup: 2, RouteDigest: digest, Entries: []string{m.StartTime}}
				lease, err := e.ReserveMove(ctx, term, snap, permit, src.Resource, dst.Resource)
				mustNode(t, err)
				if e.SetMaintenance(ctx, "a", uuid.NewString(), false) == nil {
					t.Fatal("maintenance overlapped with live movement")
				}
				authority := &livePermit{MoveLease: lease, want: permit, result: outcome}
				dial := func(addr, password string, db int) *goredis.Client {
					c := goredis.NewClient(&goredis.Options{Addr: addr, Password: password, DB: db, Protocol: 2, DisableIdentity: true, MaxRetries: -1, ReadTimeout: 5 * time.Second})
					t.Cleanup(func() { c.Close() })
					return c
				}
				source, target, user := dial(src.Address, cfg.ProductAuth, 0), dial(dst.Address, cfg.ProductAuth, 0), dial(m.ProxyAddr, "", 0)
				original := "old\x00binary"
				mustNode(t, source.Set(ctx, k, original, time.Minute).Err())
				ttl, err := source.Do(ctx, "PEXPIRETIME", k).Int64()
				mustNode(t, err)
				if outcome == "late" || outcome == "changed" {
					authority.observe = func(ctx context.Context) error {
						if target.Exists(ctx, k).Val() == 1 {
							if outcome == "changed" {
								return source.Set(ctx, k, "newer", 0).Err()
							}
							return failover.ErrDenied
						}
						return nil
					}
				}
				dir := t.TempDir()
				move, err := entry.BeginGuardedMove(ctx, dir, term, permit, src.Resource, dst.Resource, authority)
				if outcome == "db-count" {
					stale := *stable.Slots[slot]
					stale.DispatchSeq++
					if entry.FillSlot(&stale) == nil {
						t.Fatal("failed prepare unlocked via later dispatch")
					}
					if err == nil || !entry.Slots()[slot].Locked || source.Get(ctx, k).Val() != original {
						t.Fatal("mismatched database count accepted")
					}
					return
				}
				mustNode(t, err)
				if _, err = entry.BeginGuardedMove(ctx, dir, term, permit, src.Resource, dst.Resource, authority); err == nil {
					t.Fatal("two coordinators")
				}
				if entry.FillSlot(stable.Slots[slot]) == nil {
					t.Fatal("old dispatch unlocked moving slot")
				}
				other := *stable.Slots[(slot+1)%models.MaxSlotNum]
				other.DispatchSeq++
				other.BackendAddr, other.BackendAddrGroupId, other.BackendMaster = dst.Address, 1, evidence
				if entry.FillSlot(&other) == nil || entry.Slots()[slot].MigrateFrom != src.Address {
					t.Fatal("indirect dispatch interrupted live move")
				}
				if outcome == "not-empty" {
					if move.Freeze(ctx) == nil || move.Commit(ctx) == nil || !entry.Slots()[slot].Locked || source.Get(ctx, k).Val() != original {
						t.Fatal("committed non-empty source")
					}
					return
				}
				if outcome == "sweep-close" {
					entry.SetTopomAdminAddr("")
					inside, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
					result := make(chan error, 1)
					authority.observe = func(ctx context.Context) error {
						if target.Exists(ctx, k).Val() == 1 {
							select {
							case <-inside:
								return failover.ErrDenied
							default:
								close(inside)
							}
							<-release
						}
						return nil
					}
					go func() { result <- move.MoveKey(ctx, k, 0) }()
					select {
					case <-inside:
					case <-time.After(4 * time.Second):
						close(release)
						t.Fatal("missing target confirmation")
					}
					go func() { entry.Close(); close(done) }()
					<-entry.Done()
					close(release)
					select {
					case <-done:
					case <-time.After(4 * time.Second):
						t.Fatal("close deadlocked with sweep")
					}
					if <-result == nil || source.Get(ctx, k).Val() != original {
						t.Fatal("source removed during shutdown")
					}
					return
				}
				if outcome == "close" {
					entry.SetTopomAdminAddr("")
					inside, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
					authority.observe = func(context.Context) error { close(inside); <-release; return failover.ErrDenied }
					go user.Get(ctx, k)
					select {
					case <-inside:
					case <-time.After(4 * time.Second):
						t.Fatal("request did not reach authorization")
					}
					go func() { entry.Close(); close(done) }()
					<-entry.Done()
					close(release)
					select {
					case <-done:
					case <-time.After(4 * time.Second):
						t.Fatal("close deadlocked with blocked migration")
					}
					return
				}
				if outcome == "revoked" {
					mustNode(t, e.Release(ctx, term))
					if user.Set(ctx, k, "wrong", 0).Err() == nil || target.Exists(ctx, k).Val() != 0 || source.Get(ctx, k).Val() != original {
						t.Fatal("expired owner moved data")
					}
					return
				}
				if outcome == "redirect" || outcome == "planned" || outcome == "sentinel" || outcome == "restart" {
					mustNode(t, move.MoveKey(ctx, k, 0))
					if outcome == "restart" {
						mustNode(t, dst.cmd.Process.Kill())
						_ = dst.cmd.Wait()
						replacement := exec.Command(dst.cmd.Path, dst.cmd.Args[1:]...)
						replacement.Dir = dst.cmd.Dir
						mustNode(t, replacement.Start())
						t.Cleanup(func() { replacement.Process.Kill(); replacement.Wait() })
						for until := time.Now().Add(3 * time.Second); time.Now().Before(until) && target.Ping(ctx).Err() != nil; {
							time.Sleep(25 * time.Millisecond)
						}
						mustNode(t, target.Ping(ctx).Err())
						if user.Set(ctx, k, "wrong", 0).Err() == nil || target.Exists(ctx, k).Val() != 0 {
							t.Fatal("new process accepted old move")
						}
					} else if outcome == "redirect" {
						mustNode(t, entry.SwitchMasters(map[int]string{1: "127.0.0.1:34103"}))
					} else {
						mustNode(t, move.Freeze(ctx))
						evidence := permit.TargetMaster.Election(13)
						if outcome == "planned" {
							evidence = permit.TargetMaster.Promotion()
						}
						mustNode(t, move.HoldPrimary(ctx, failover.PrimaryChange{Group: 2, Boot: "different", Master: evidence}))
					}
					if move.Commit(ctx) == nil || !entry.Slots()[slot].Locked {
						t.Fatal("change did not freeze original slot")
					}
					rec, err := move.Record()
					mustNode(t, err)
					if outcome != "restart" && rec.Phase != failover.MoveReview {
						t.Fatal(rec.Phase)
					}
					if (outcome == "sentinel" || outcome == "planned") && (rec.Change == nil || rec.Change.Boot != "different") {
						t.Fatal("lost new master evidence")
					}
					return
				}
				if outcome == "unknown" || outcome == "denied" {
					mustNode(t, move.MoveKey(ctx, k, 0))
					mustNode(t, move.Freeze(ctx))
					if move.Commit(ctx) == nil || move.Commit(ctx) == nil || authority.publications != 1 || !entry.Slots()[slot].Locked {
						t.Fatal("unsafe publication retry")
					}
					r, err := move.Record()
					mustNode(t, err)
					item, err := models.NewStore(f.client, term.Name).LoadSlotMapping(slot, true)
					mustNode(t, err)
					if r.Phase != failover.MoveCommitting || (item.GroupId == 2) != (outcome == "unknown") {
						t.Fatal("incorrect commit state", r.Phase, item.GroupId)
					}
					return
				}
				if outcome != "commit" {
					if user.Set(ctx, k, "wrong", 0).Err() == nil {
						t.Fatal("unconfirmed write accepted")
					}
					r, err := move.Record()
					mustNode(t, err)
					want := original
					if outcome == "changed" {
						want = "newer"
					}
					if r.Pending == nil || source.Get(ctx, k).Val() != want || target.Get(ctx, k).Val() != original || move.Commit(ctx) == nil {
						t.Fatalf("pending=%v phase=%s reason=%s", r.Pending != nil, r.Phase, r.Reason)
					}
					if move.Freeze(ctx) == nil || !entry.Slots()[slot].Locked {
						t.Fatal("unknown batch unlocked")
					}
					return
				}
				got, err := user.Get(ctx, k).Result()
				mustNode(t, err)
				if got != original || (source.Exists(ctx, k).Val() == 1) != (method == models.ForwardSemiAsync) {
					t.Fatal("online read used wrong stage")
				}
				mustNode(t, move.MoveKey(ctx, k, 0))
				if source.Exists(ctx, k).Val() != 0 || target.Get(ctx, k).Val() != original || target.Do(ctx, "PEXPIRETIME", k).Val() != ttl {
					t.Fatal("transfer lost payload or expiry")
				}
				mustNode(t, user.Set(ctx, k, "new", 0).Err())
				if target.Get(ctx, k).Val() != "new" {
					t.Fatal("write did not reach target")
				}
				second := dial(src.Address, cfg.ProductAuth, 1)
				mustNode(t, second.Set(ctx, k, "db1", 0).Err())
				mustNode(t, move.MoveKey(ctx, k, 1))
				if second.Exists(ctx, k).Val() != 0 || dial(dst.Address, cfg.ProductAuth, 1).Get(ctx, k).Val() != "db1" {
					t.Fatal("batch crossed databases")
				}
				mustNode(t, move.Freeze(ctx))
				if move.MoveKey(ctx, k, 0) == nil || !entry.Slots()[slot].Locked {
					t.Fatal("ignored revoke")
				}
				mustNode(t, move.Commit(ctx))
				final, err := models.NewStore(f.client, term.Name).LoadSlotMapping(slot, true)
				mustNode(t, err)
				if final.GroupId != 2 || final.Action.State != "" || lease.CheckMove(ctx, term, permit) == nil {
					t.Fatal("committed lease can move again")
				}
				if user.Get(ctx, k).Val() != "new" || entry.Slots()[slot].BackendMaster != evidence || entry.Slots()[slot].BackendAddr != dst.Address || entry.Slots()[slot].MigrateFrom != "" {
					t.Fatal("wrong committed route")
				}
			})
		}
	}
}
