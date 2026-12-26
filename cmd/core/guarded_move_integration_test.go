//go:build unix

package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"os/exec"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/realli07kkk/kibikv/internal/oteltest"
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

// 只转发这个测试副本的一条复制连接。先验证初始数据，再关闭连接和监听，
// 使后续写入不可能经重连到达副本。期间目标和副本都仍接受本机的独立查询。
func disconnectedReplica(t *testing.T, dst *labServer, target *goredis.Client) *goredis.Client {
	t.Helper()
	ctx := t.Context()
	const baseline = "replication-before-cut"
	mustNode(t, target.Set(ctx, baseline, "present", 0).Err())
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	mustNode(t, err)
	t.Cleanup(func() { ln.Close() })
	upstream, err := net.DialTimeout("tcp", dst.Address, time.Second)
	mustNode(t, err)
	t.Cleanup(func() { upstream.Close() })
	done := make(chan struct{})
	go func() {
		defer close(done)
		peer, err := ln.Accept()
		if err != nil {
			return
		}
		defer peer.Close()
		ln.Close()
		copied := make(chan struct{})
		go func() {
			defer close(copied)
			io.Copy(upstream, peer)
			upstream.Close()
		}()
		io.Copy(peer, upstream)
		peer.Close()
		<-copied
	}()
	replica := startGuarded(t, "cluster0", "replica", ln.Addr().String())
	c := goredis.NewClient(&goredis.Options{Addr: replica.Address, Password: "backend-cluster0", Protocol: 2, DisableIdentity: true, MaxRetries: -1})
	t.Cleanup(func() { c.Close() })
	if value, err := c.Get(ctx, baseline).Result(); err != nil || value != "present" {
		t.Fatalf("replica did not inherit baseline: %v", err)
	}
	mustNode(t, upstream.Close())
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("replication link did not close")
	}
	return c
}

func TestManagedMigrationLive(t *testing.T) {
	for _, method := range []int{models.ForwardSync, models.ForwardSemiAsync} {
		for _, outcome := range []string{"commit", "revoked", "late", "changed", "redirect", "planned", "sentinel", "restart", "unknown", "denied", "close", "sweep-close", "db-count", "not-empty", "ack-before-replication"} {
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
				var receiver *oteltest.Receiver
				f := newHA(t, 1, func(f *haFixture, s *clusterSpec) {
					s.HA.TTL = 30
					var err error
					if outcome == "commit" {
						receiver = oteltest.Start(t)
					}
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
				if outcome == "ack-before-replication" {
					replica := disconnectedReplica(t, dst, target)
					stopped := make(chan struct{})
					// RESTORE 返回 OK 后，删除源键前会再次核对目标。让目标在这次核对中退出。
					authority.observe = func(ctx context.Context) error {
						select {
						case <-stopped:
							return nil
						default:
						}
						got, err := target.Get(ctx, k).Result()
						if err == goredis.Nil {
							return nil
						}
						if err != nil || got != original {
							return failover.ErrDenied
						}
						if err := dst.cmd.Process.Kill(); err != nil {
							return err
						}
						_ = dst.cmd.Wait()
						close(stopped)
						return nil
					}
					if user.Set(ctx, k, "wrong", 0).Err() == nil {
						t.Fatal("client write acknowledged")
					}
					select {
					case <-stopped:
					default:
						t.Fatal("target did not exit after RESTORE")
					}
					// 第一次冻结发生在批次确认中，此时在线请求仍占用入口，尚不能代它确认排空。
					before, err := move.Record()
					mustNode(t, err)
					if !before.Restored || before.Pending == nil || before.Phase != failover.MoveFreezing || before.Reason != "participant_unconfirmed" || !reflect.DeepEqual(before.Confirmed, []string{src.BootID}) {
						t.Fatalf("lost RESTORE reply or incorrect first freeze: restored=%t phase=%s pending=%t confirmations=%d", before.Restored, before.Phase, before.Pending != nil, len(before.Confirmed))
					}
					if move.Freeze(ctx) == nil || move.Commit(ctx) == nil || !entry.Slots()[slot].Locked {
						t.Fatal("missing target incorrectly confirmed")
					}
					r, err := move.Record()
					mustNode(t, err)
					if r.Cursor != 0 || r.Phase != failover.MoveFreezing || r.Pending == nil || r.Pending.Sequence != 1 || !r.Restored || len(r.Confirmed) != 2 || !slices.Contains(r.Confirmed, src.BootID) || !slices.Contains(r.Confirmed, m.StartTime) {
						t.Fatalf("lost pending batch after target failure: cursor=%d phase=%s confirmations=%d", r.Cursor, r.Phase, len(r.Confirmed))
					}
					if _, err := replica.Get(ctx, k).Result(); err != goredis.Nil {
						t.Fatalf("replica unexpectedly has migrated key or is not readable: %v", err)
					}
					if got, err := source.Get(ctx, k).Result(); err != nil || got != original {
						t.Fatalf("source changed: %v", err)
					}
					if move.MoveKey(ctx, k, 0) == nil || authority.publications != 0 {
						t.Fatal("unconfirmed batch replayed or published")
					}
					return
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
				if err := user.Get(ctx, "absent{transfer}").Err(); err != goredis.Nil {
					t.Fatal("missing key", err)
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
				// 仅前台两次 GET。同步访问源值执行转储、恢复、确认与清源。
				// 半异步命中只读源。缺键时另查目标。主动扫尾和提交后的 GET 均不计入迁移。
				entry.SetTopomAdminAddr("")
				entry.Close()
				receiver.Close()
				want := int64(5)
				if method == models.ForwardSemiAsync {
					want = 2
				}
				if got := receiver.Sum("kibikv_proxy_work_auxiliary_total"); got != want {
					t.Fatalf("migration auxiliary=%d want %d", got, want)
				}
				for key, want := range map[string]int64{"planned": 2, "commands": 2, "connections": 2 + want} {
					var found bool
					for _, p := range receiver.Metrics["kibikv_proxy_work_"+key].GetHistogram().GetDataPoints() {
						if p.Attributes[0].Value.GetStringValue() == "migration" {
							found = true
							if p.Count != 2 || p.GetSum() != float64(want) {
								t.Fatalf("%s count=%d sum=%v want=%d", key, p.Count, p.GetSum(), want)
							}
						}
					}
					if !found {
						t.Fatal("no migration sample", key)
					}
				}
			})
		}
	}
}
