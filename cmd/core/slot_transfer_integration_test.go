//go:build unix

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/models/etcd"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/sharding"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
	"github.com/realli07kkk/kibikv/pkg/utils/timesize"
	goredis "github.com/redis/go-redis/v9"
)

// 独立连接读取真实许可。仅测试用的屏障使两个入口能在复制结束、冻结前接收业务请求。
type entryReader struct {
	*etcd.Client
	before func(context.Context, models.SlotMovePermit) error
}

func (r *entryReader) ReadSlotMove(ctx context.Context, t models.Term, q models.SlotMovePermit) (*models.SlotMove, error) {
	if r.before != nil {
		if err := r.before(ctx, q); err != nil {
			return nil, err
		}
	}
	return r.Client.ReadSlotMove(ctx, t, q)
}

type transferLab struct {
	*haFixture
	entries   []*proxy.Proxy
	addresses []string
	src, dst  *labServer
	slot      int
	term      models.Term
}

const movingTag = "{online}"

func newTransferLab(t *testing.T, method string, before func(int, context.Context, models.SlotMovePermit) error) *transferLab {
	t.Helper()
	return setupTransferLab(t, method, before, "", false)
}
func setupTransferLab(t *testing.T, method string, before func(int, context.Context, models.SlotMovePermit) error, proxyBinary string, acl bool) *transferLab {
	t.Helper()
	lab := prepareTransferLab(t, method, before, [2]string{proxyBinary, proxyBinary}, acl)
	lab.startAt(t, "a", lab.manifest.StateDir)
	lab.term = lab.ready(t, 0, 0)
	return lab
}

// 不在准备期选主，便于同一份归属与入口在两代 Core 间复用。
func prepareTransferLab(t *testing.T, method string, before func(int, context.Context, models.SlotMovePermit) error, binaries [2]string, acl bool) *transferLab {
	t.Helper()
	lab := &transferLab{slot: sharding.Slot([]byte(movingTag))}
	lab.haFixture = newHA(t, 1, func(f *haFixture, s *clusterSpec) {
		s.HA.OnlineSlotMoves = true
		s.HA.TTL, s.HA.Deadline, s.HA.Drain = 30, 15, 8
		b, err := os.ReadFile(s.Config)
		mustNode(t, err)
		mustNode(t, os.WriteFile(s.Config, append(b, fmt.Sprintf("migration_method=%q\n", method)...), 0600))
		// 受保护的 Server 禁止通过管理端口临时修改 ACL，账号在进程启动时加载。
		principal := ""
		if acl {
			principal = "orders on >local-only +@all ~* -del"
		}
		lab.src, lab.dst = startGuardedWithUser(t, s.Name, "source", "", principal), startGuardedWithUser(t, s.Name, "target", "", principal)
		st := models.NewStore(f.client, s.Name)
		if acl {
			db := 7
			user := &models.ACLUser{Name: "orders", Enabled: true, PasswordHashes: []string{models.ACLPasswordHash([]byte("local-only"))}, Rules: []string{"+@all", "~*", "-del"}, DB: &db}
			mustNode(t, st.UpdateACL(&models.ACL{Enabled: true, Revision: 1, Users: []*models.ACLUser{user}}))
		}
		for i, db := range []*labServer{lab.src, lab.dst} {
			s.Resources = append(s.Resources, db.Resource)
			mustNode(t, st.UpdateGroup(&models.Group{Id: i + 1, Servers: []*models.GroupServer{{Addr: db.Address}}}))
		}
		for i := range 2 {
			cfg := proxy.NewDefaultConfig()
			cfg.ProductName, cfg.ProductAuth = s.Name, "backend-"+s.Name
			cfg.AdminAddr, cfg.ProxyAddr = "127.0.0.1:0", "127.0.0.1:0"
			cfg.ProxyHeapPlaceholder, cfg.ProxyMaxOffheapBytes = 0, 0
			cfg.BackendNumberDatabases = 16
			cfg.CodisACLEnabled = acl
			cfg.HotKeyCacheEnabled = true
			cfg.HotKeyCacheTTL = timesize.Duration(30 * time.Second)
			cfg.HotKeyCacheKeys = []string{movingTag + "cached"}
			cfg.TransactionsEnabled, cfg.SameTagWritesEnabled, cfg.RESP3Enabled = true, true, true
			cfg.BlockingCommandsEnabled = true
			cfg.CrossSlotSetsEnabled, cfg.CrossSlotZSetsEnabled = true, true
			cfg.ScriptLoadEnabled, cfg.ScriptExistsEnabled = true, true
			cfg.FunctionReadEnabled, cfg.FunctionCallEnabled = true, true
			cfg.ObjectEnabled, cfg.RestoreEnabled = true, true
			cfg.ClientTrackingEnabled, cfg.PubSubEnabled = true, true
			var m models.Proxy
			if proxyBinary := binaries[i]; proxyBinary != "" {
				m = launchTransferEntry(t, f, s, cfg, proxyBinary)
			} else {
				c, err := f.a.NewClient("")
				mustNode(t, err)
				t.Cleanup(func() { c.Close() })
				reader := &entryReader{Client: c}
				if before != nil {
					reader.before = func(ctx context.Context, q models.SlotMovePermit) error { return before(i, ctx, q) }
				}
				key := f.root.ForCluster(s.ID, s.Generation).Derive("proxy-control")
				p, err := proxy.New(cfg, proxy.WithControl(s.ClusterIdentity, f.manifest.Nodes["a"], key, reader))
				mustNode(t, err)
				t.Cleanup(func() { p.SetTopomAdminAddr(""); p.Close() })
				lab.entries = append(lab.entries, p)
				m = *p.Model()
			}
			lab.addresses = append(lab.addresses, m.ProxyAddr)
			s.Resources = append(s.Resources, models.Resource{Kind: "proxy", ID: fmt.Sprintf("edge-%d", i), Address: m.AdminAddr, Aliases: []string{m.ProxyAddr}, Token: m.Token, BootID: m.StartTime})
			m.ReinitRequired = true
			m.StopDigest = ""
			mustNode(t, st.UpdateProxy(&m))
		}
		slots := make([]*models.SlotMapping, models.MaxSlotNum)
		for i := range slots {
			slots[i] = &models.SlotMapping{Id: i, GroupId: 1}
		}
		slots[(lab.slot+1)%models.MaxSlotNum].GroupId = 2
		mustNode(t, st.UpdateSlotMappings(slots))
	})
	return lab
}

func moveClient(t *testing.T, addr, password string, db int) *goredis.Client {
	t.Helper()
	c := goredis.NewClient(&goredis.Options{Addr: addr, Password: password, DB: db, Protocol: 2, DisableIdentity: true, MaxRetries: -1, ReadTimeout: 6 * time.Second})
	t.Cleanup(func() { c.Close() })
	return c
}
func (f *transferLab) user(t *testing.T, i, db int) *goredis.Client {
	return moveClient(t, f.addresses[i], "", db)
}
func (f *transferLab) submit(t *testing.T, op string, from, to int, want int) string {
	t.Helper()
	body := fmt.Sprintf(`{"slot":%d,"from":%d,"to":%d,"confirm":true,"expected_epoch":%d}`, f.slot, from, to, f.term.Epoch)
	return f.request(t, 0, "a", "PUT", "/api/topom/slot-move/"+rpc.NewXAuth(f.term.Name), op, body, want)
}
func (f *transferLab) waitState(t *testing.T, op, state string) models.OperationReceipt {
	t.Helper()
	var receipt models.OperationReceipt
	for until := time.Now().Add(12 * time.Second); time.Now().Before(until); time.Sleep(40 * time.Millisecond) {
		b := f.request(t, 0, "a", "GET", "/api/v1/operations/"+op, "", "", 200)
		mustNode(t, json.Unmarshal([]byte(b), &receipt))
		if receipt.ID != op || receipt.Action != "slot-move" {
			t.Fatal(receipt)
		}
		if receipt.State == state {
			return receipt
		}
		if strings.HasPrefix(receipt.State, "review") || receipt.State == models.MoveAbort {
			break
		}
	}
	t.Fatalf("wanted %s, last state %s", state, receipt.State)
	return receipt
}

func TestManagedMigrationAllEntries(t *testing.T) {
	for _, method := range []string{"sync", "semi-async"} {
		t.Run(method, func(t *testing.T) {
			arrived, release := make(chan int, 2), make(chan struct{})
			var once [2]sync.Once
			var finish sync.Once
			unpause := func() { finish.Do(func() { close(release) }) }
			defer unpause()
			f := newTransferLab(t, method, func(i int, ctx context.Context, q models.SlotMovePermit) error {
				if q.Phase == models.MoveFreeze {
					once[i].Do(func() { arrived <- i })
					select {
					case <-ctx.Done():
						return ctx.Err()
					case <-release:
					}
				}
				return nil
			})
			ctx := t.Context()
			first, second := f.user(t, 0, 0), f.user(t, 1, 0)
			src, dst := moveClient(t, f.src.Address, "backend-cluster0", 0), moveClient(t, f.dst.Address, "backend-cluster0", 0)
			const k = movingTag + "\x00\xff"
			catalog := func(c *goredis.Client) []string {
				t.Helper()
				names, err := c.Do(ctx, "COMMAND", "LIST").StringSlice()
				mustNode(t, err)
				slices.Sort(names)
				if len(names) < 100 {
					t.Fatal("unexpected command catalog", len(names))
				}
				return names
			}
			metadata := func(c *goredis.Client, names []string) string {
				t.Helper()
				args := []any{"COMMAND", "INFO"}
				for _, name := range names {
					args = append(args, name)
				}
				rows, err := c.Do(ctx, args...).Slice()
				mustNode(t, err)
				if len(rows) != len(names) {
					t.Fatalf("missing command metadata: %d/%d", len(rows), len(names))
				}
				for i, raw := range rows {
					row, ok := raw.([]any)
					if !ok || len(row) < 2 || !strings.EqualFold(fmt.Sprint(row[0]), names[i]) {
						t.Fatalf("invalid metadata %q %T", names[i], raw)
					}
				}
				data, err := json.Marshal(rows)
				mustNode(t, err)
				return fmt.Sprintf("%x", sha256.Sum256(data))
			}
			before := catalog(first)
			contract := metadata(first, before)
			for _, db := range []*goredis.Client{src, dst} {
				mustNode(t, db.Do(ctx, "FUNCTION", "LOAD", "#!lua name=transfer\nredis.register_function('moveadd',function(keys,args) return redis.call('incr',keys[1]) end)").Err())
			}
			resp3 := goredis.NewClient(&goredis.Options{Addr: f.addresses[1], Protocol: 3, DisableIdentity: true, MaxRetries: -1})
			defer resp3.Close()
			mustNode(t, first.Set(ctx, k, "original", time.Minute).Err())
			mustNode(t, second.Set(ctx, movingTag+"gone", "remove", 0).Err())
			op := operationID(t)
			f.submit(t, op, 1, 2, 200)
			for range 2 {
				select {
				case <-arrived:
				case <-time.After(5 * time.Second):
					t.Fatal("missing pre-freeze barrier", f.request(t, 0, "a", "GET", "/api/v1/operations/"+op, "", "", 200))
				}
			}
			if n, err := dst.Exists(ctx, k).Result(); err != nil || n != 0 {
				t.Fatal("queued data visible", n, err)
			}
			f.checkPendingDowngrade(t, op, true)
			mustNode(t, second.Set(ctx, k, "final\x00\xfe", time.Minute).Err())
			ttl, err := src.Do(ctx, "PEXPIRETIME", k).Result()
			mustNode(t, err)
			mustNode(t, first.Del(ctx, movingTag+"gone").Err())
			if !slices.Equal(before, catalog(second)) || metadata(second, before) != contract {
				t.Fatal("catalog changed during copy")
			}
			exerciseMovingCommands(t, first, second)
			mustNode(t, resp3.Do(ctx, "FCALL", "moveadd", 1, movingTag+"function").Err())
			mustNode(t, resp3.HSet(ctx, movingTag+"resp3", "field", "three").Err())
			mustNode(t, first.HSet(ctx, movingTag+"hash", "field", "value").Err())
			mustNode(t, second.RPush(ctx, movingTag+"list", "a", "b").Err())
			mustNode(t, f.user(t, 1, 7).Set(ctx, k, "db7", 0).Err())
			if got, err := first.Get(ctx, k).Result(); err != nil || got != "final\x00\xfe" {
				t.Fatal(got, err)
			}
			blocked := make(chan error, 1)
			waiting := f.user(t, 0, 0)
			go func() { blocked <- waiting.BLPop(ctx, 20*time.Second, movingTag+"blocked").Err() }()
			for until := time.Now().Add(2 * time.Second); ; time.Sleep(20 * time.Millisecond) {
				if strings.Contains(src.Info(ctx, "clients").Val(), "blocked_clients:1") {
					break
				}
				if time.Now().After(until) {
					select {
					case err := <-blocked:
						t.Fatal("blocking request rejected", err)
					default:
						t.Fatal("no blocked request")
					}
				}
			}
			// 脚本会清空整个 DB 的缓存。最后才预热，保证排空前确实还命中入口一的旧值。
			const cached = movingTag + "cached"
			mustNode(t, first.Set(ctx, cached, "old", 0).Err())
			if got, err := first.Get(ctx, cached).Result(); err != nil || got != "old" {
				t.Fatal("cache warmup", got, err)
			}
			mustNode(t, second.Set(ctx, cached, "current", 0).Err())
			if got, err := first.Get(ctx, cached).Result(); err != nil || got != "old" {
				t.Fatal("expected cached old value", got, err)
			}
			warm := f.entries[0].Stats(0).HotKeyCache
			if warm == nil || warm.Hits == 0 || warm.Entries != 1 {
				t.Fatal("no cached value at freeze", warm)
			}
			unpause()
			select {
			case err := <-blocked:
				if err == nil {
					t.Fatal("old blocking request survived")
				}
			case <-time.After(4 * time.Second):
				t.Fatal("blocking lease not drained")
			}
			f.waitState(t, op, models.MoveDone)
			if after := f.entries[0].Stats(0).HotKeyCache; after == nil || after.Entries != 0 || after.Invalidations <= warm.Invalidations {
				t.Fatal("cache not invalidated on switch", after)
			}
			if got, err := first.Get(ctx, cached).Result(); err != nil || got != "current" {
				t.Fatal("cache crossed slot generation", got, err)
			}
			if got, err := resp3.HGetAll(ctx, movingTag+"resp3").Result(); err != nil || got["field"] != "three" {
				t.Fatal("RESP3 lost", got, err)
			}
			if got, err := resp3.Do(ctx, "FCALL", "moveadd", 1, movingTag+"function").Int(); err != nil || got != 2 {
				t.Fatal("function result", got, err)
			}
			if metadata(first, before) != contract || metadata(second, before) != contract {
				t.Fatal("command metadata changed")
			}
			if !slices.Equal(before, catalog(first)) || !slices.Equal(before, catalog(second)) {
				t.Fatal("catalog not preserved")
			}
			verifyMovingCommands(t, first, second)
			t.Logf("command catalog unchanged: %d entries", len(before))
			for i, p := range f.entries {
				slot := p.Slots()[f.slot]
				if slot.Locked || slot.BackendAddr != f.dst.Address || slot.MigrateFrom != "" {
					t.Fatal("wrong route", i, slot)
				}
				if got, err := f.user(t, i, 7).Get(ctx, k).Result(); err != nil || got != "db7" {
					t.Fatal("wrong db", got, err)
				}
			}
			if got, err := dst.Do(ctx, "PEXPIRETIME", k).Result(); err != nil || got != ttl {
				t.Fatal("lost expiry", got, ttl, err)
			}
			if n, err := src.Exists(ctx, k, movingTag+"hash", movingTag+"list").Result(); err != nil || n != 0 {
				t.Fatal(n, err)
			}
			if n, err := dst.Exists(ctx, movingTag+"gone").Result(); err != nil || n != 0 {
				t.Fatal("deleted key resurrected")
			}
			if first.HGet(ctx, movingTag+"hash", "field").Val() != "value" || second.LLen(ctx, movingTag+"list").Val() != 2 {
				t.Fatal("missing restored values")
			}
			f.submit(t, op, 1, 2, 200)
			f.submit(t, op, 2, 1, 409)
			if _, err := os.Lstat(f.copyFile(op)); !os.IsNotExist(err) {
				t.Fatal("stale copy after commit", err)
			}
			back := operationID(t)
			f.submit(t, back, 2, 1, 200)
			f.waitState(t, back, models.MoveDone)
			if got, err := first.Get(ctx, k).Result(); err != nil || got != "final\x00\xfe" {
				t.Fatal("reverse move", got, err)
			}
		})
	}
}

func exerciseMovingCommands(t *testing.T, a, b *goredis.Client) {
	t.Helper()
	ctx := t.Context()
	const tag = movingTag
	mustNode(t, a.MSet(ctx, tag+"m1", "red", "{stationary}m2", "green").Err())
	mustNode(t, b.Rename(ctx, tag+"m1", tag+"renamed").Err())
	mustNode(t, b.SAdd(ctx, tag+"set", "x", "y", "z").Err())
	mustNode(t, a.ZAdd(ctx, tag+"z", goredis.Z{Score: 2.5, Member: "one"}).Err())
	mustNode(t, a.XAdd(ctx, &goredis.XAddArgs{Stream: tag + "stream", Values: map[string]any{"item": "one"}}).Err())
	mustNode(t, a.SetBit(ctx, tag+"bit", 101, 1).Err())
	mustNode(t, b.PFAdd(ctx, tag+"hll", "a", "b").Err())
	mustNode(t, a.Eval(ctx, "return redis.call('INCRBY',KEYS[1],ARGV[1])", []string{tag + "counter"}, 2).Err())
	if err := b.LPush(ctx, tag+"counter", "wrongtype").Err(); err == nil || !strings.Contains(err.Error(), "WRONGTYPE") {
		t.Fatal("lost backend error", err)
	}
	tx := b.Conn()
	defer tx.Close()
	for _, args := range [][]any{{"WATCH", tag + "counter"}, {"MULTI"}, {"INCR", tag + "counter"}, {"SET", tag + "tx", "done"}, {"EXEC"}} {
		mustNode(t, tx.Do(ctx, args...).Err())
	}
	_, err := a.Pipelined(ctx, func(pipe goredis.Pipeliner) error {
		pipe.Incr(ctx, tag+"counter")
		pipe.Incr(ctx, tag+"counter")
		return nil
	})
	mustNode(t, err)
	if err := b.Do(ctx, "FLUSHDB").Err(); err == nil {
		t.Fatal("unsupported command enabled")
	}
	verifyMovingCommands(t, b, a)
}

func verifyMovingCommands(t *testing.T, a, b *goredis.Client) {
	t.Helper()
	ctx := t.Context()
	const tag = movingTag
	got, err := b.MGet(ctx, tag+"renamed", "{stationary}m2", tag+"tx", tag+"counter").Result()
	if err != nil || !slices.Equal(got, []any{"red", "green", "done", "5"}) {
		t.Fatal("split, script or transaction result", got, err)
	}
	if a.SCard(ctx, tag+"set").Val() != 3 || a.ZScore(ctx, tag+"z", "one").Val() != 2.5 || b.XLen(ctx, tag+"stream").Val() != 1 ||
		b.GetBit(ctx, tag+"bit", 101).Val() != 1 || b.PFCount(ctx, tag+"hll").Val() != 2 {
		t.Fatal("wrong typed data")
	}
}

func (f *transferLab) copyFile(id string) string {
	return filepath.Join(f.manifest.StateDir, f.term.ID, strconv.FormatUint(f.term.Generation, 10), "migration", "slot-moves", id+".snapshot")
}

func TestManagedMigrationTransferFailures(t *testing.T) {
	const key = movingTag + "\x00\xff"
	for _, tc := range []struct {
		name, phase string
		failures    int
		late        bool
	}{
		{"refuse_copy", models.MoveCopy, 1, false},
		{"partial_freeze", models.MoveFreeze, 1, false},
		{"nobody_frozen", models.MoveFreeze, 2, false},
		{"lost_stage_reply", models.MoveStage, 1, true},
		{"lost_publish_permit", models.MovePublish, 2, true},
		{"partial_publish", models.MovePublish, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var attempts [2]atomic.Int32
			f := newTransferLab(t, "sync", func(i int, _ context.Context, q models.SlotMovePermit) error {
				if q.Phase == tc.phase && i < tc.failures && (!tc.late || attempts[i].Add(1) > 1) {
					return etcd.ErrConflict
				}
				return nil
			})
			ctx := t.Context()
			src, dst := moveClient(t, f.src.Address, "backend-cluster0", 0), moveClient(t, f.dst.Address, "backend-cluster0", 0)
			mustNode(t, f.user(t, 0, 0).Set(ctx, key, "final", time.Minute).Err())
			op := operationID(t)
			f.submit(t, op, 1, 2, 200)
			if tc.phase == models.MoveCopy {
				f.waitState(t, op, models.MoveAbort)
				if data, err := f.client.Read(models.ProductDir(f.term.Name)+"/core-ha/slot-move", false); err != nil || len(data) != 0 {
					t.Fatal("reservation retained", err)
				}
			} else {
				rec := f.waitState(t, op, "review_"+tc.phase)
				raw, err := f.client.Read(models.ProductDir(f.term.Name)+"/core-ha/slot-move", true)
				mustNode(t, err)
				var m models.SlotMove
				mustNode(t, json.Unmarshal(raw, &m))
				if m.ID != op || m.Phase != rec.State || m.ConfirmedPhase != tc.phase || len(m.Confirmed) != 2-tc.failures {
					t.Fatal("invalid receipts", m.Phase, m.ConfirmedPhase, m.Confirmed)
				}
				if tc.phase != models.MoveFreeze && (len(m.Digest) != 64 || m.Keys != 1) {
					t.Fatal("missing frozen image proof")
				}
				if tc.phase == models.MovePublish {
					f.verifyCopy(t, op, m.Digest, key)
				}
				if _, err = f.client.ReadSlotMove(ctx, f.term, models.SlotMovePermit{ID: op, Phase: tc.phase, Revision: rec.Revision}); err == nil {
					t.Fatal("accepted a stale permit")
				}
			}
			for i, p := range f.entries {
				slot := p.Slots()[f.slot]
				locked := tc.phase == models.MoveStage || tc.phase == models.MoveFreeze && i >= tc.failures || tc.phase == models.MovePublish && i < tc.failures
				if slot.Locked != locked || !locked && tc.phase != models.MovePublish && slot.BackendAddr != f.src.Address || tc.phase == models.MovePublish && slot.BackendAddr != f.dst.Address {
					t.Fatal(i, slot)
				}
			}
			if n, err := src.Exists(ctx, key).Result(); err != nil || (n == 0) != (tc.phase == models.MovePublish) {
				t.Fatal("source cleaned without confirmation", n, err)
			}
			if n, err := dst.Exists(ctx, key).Result(); err != nil || (n == 1) != (tc.phase == models.MovePublish || tc.phase == models.MoveStage) {
				t.Fatal("unexpected restore", n, err)
			}
			mustNode(t, f.user(t, 1, 0).Set(ctx, "{stationary}new", "unrelated", 0).Err())
		})
	}
	t.Run("occupied", func(t *testing.T) {
		f := newTransferLab(t, "sync", nil)
		dst := moveClient(t, f.dst.Address, "backend-cluster0", 7)
		mustNode(t, dst.Set(t.Context(), key, "keep", 0).Err())
		if out := f.submit(t, operationID(t), 1, 2, 409); !strings.Contains(out, "slot_target_not_empty") || dst.Get(t.Context(), key).Val() != "keep" {
			t.Fatal(out)
		}
	})
}
func (f *transferLab) verifyCopy(t *testing.T, op, digest, key string) {
	t.Helper()
	path := f.copyFile(op)
	info, err := os.Lstat(path)
	mustNode(t, err)
	raw, err := os.ReadFile(path)
	mustNode(t, err)
	header, body, ok := bytes.Cut(raw, []byte("\n"))
	if !ok || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || !bytes.Contains(header, []byte(op)) || !bytes.Contains(header, []byte(digest)) || !bytes.Contains(body, []byte(key)) || fmt.Sprintf("%x", sha256.Sum256(body)) != digest {
		t.Fatal("wrong private recovery copy")
	}
}

// 两端都已清源、切到锁定目标，第二次读取生效许可前丢失证据时不得开放。
func TestManagedMigrationPublicationProof(t *testing.T) {
	for _, failure := range []string{"target", "late_target", "mapping", "owner", "early_expiry"} {
		t.Run(failure, func(t *testing.T) {
			stage := models.MovePublish
			if failure == "early_expiry" {
				stage = models.MoveStage
			}
			arrived := make(chan struct{}, 2)
			release := make(chan struct{})
			var once sync.Once
			resume := func() { once.Do(func() { close(release) }) }
			defer resume()
			var attempts [2]atomic.Int32
			f := newTransferLab(t, "semi-async", func(i int, ctx context.Context, q models.SlotMovePermit) error {
				if q.Phase != stage {
					return nil
				}
				want := int32(2)
				if failure == "target" {
					want = 1
				}
				if attempts[i].Add(1) != want {
					return nil
				}
				arrived <- struct{}{}
				select {
				case <-release:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			})
			ctx := t.Context()
			src, dst := moveClient(t, f.src.Address, "backend-cluster0", 0), moveClient(t, f.dst.Address, "backend-cluster0", 0)
			op := operationID(t)
			const key = movingTag + "\xff"
			mustNode(t, f.user(t, 1, 0).Set(ctx, key, "proof", time.Minute).Err())
			f.submit(t, op, 1, 2, 200)
			for range 2 {
				select {
				case <-arrived:
				case <-time.After(6 * time.Second):
					t.Fatal("did not reach barrier")
				}
			}
			if n, err := src.Exists(ctx, key).Result(); err != nil || (n == 0) != (stage == models.MovePublish) {
				t.Fatal(n, err)
			}
			raw, err := f.client.Read(models.ProductDir(f.term.Name)+"/core-ha/slot-move", true)
			mustNode(t, err)
			var m models.SlotMove
			mustNode(t, json.Unmarshal(raw, &m))
			if stage == models.MovePublish {
				f.verifyCopy(t, op, m.Digest, key)
			}
			other := "{stationary}new"
			user := f.user(t, 0, 0)
			mustNode(t, user.Set(ctx, other, "still writable", 0).Err())
			if err := user.Eval(ctx, "return redis.call('SET',ARGV[1],'bad')", []string{other}, key).Err(); err == nil {
				t.Fatal("script reached moving slot via another key")
			}
			switch failure {
			case "target", "late_target":
				mustNode(t, f.dst.cmd.Process.Kill())
				_ = f.dst.cmd.Wait()
			case "mapping":
				mustNode(t, f.client.Delete(models.SlotPath(f.term.Name, f.slot)))
			case "owner":
				mustNode(t, f.elections[0].Release(ctx, f.term))
			case "early_expiry":
				if n, err := dst.Del(ctx, key).Result(); err != nil || n != 1 {
					t.Fatal(n, err)
				}
				mustNode(t, dst.Set(ctx, movingTag+"replacement", "unexpected", time.Minute).Err())
			}
			resume()
			state := "review_" + stage
			if stage == models.MoveStage {
				state = "review_" + models.MoveClean
			}
			f.waitState(t, op, state)
			if stage == models.MoveStage && src.Get(ctx, key).Val() != "proof" {
				t.Fatal("lost unexpired original")
			}
			for _, p := range f.entries {
				if !p.Slots()[f.slot].Locked {
					t.Fatal("entry opened without proof")
				}
			}
			f.verifyCopy(t, op, m.Digest, key)
		})
	}
}

func launchTransferEntry(t *testing.T, f *haFixture, s *clusterSpec, cfg *proxy.Config, bin string) models.Proxy {
	t.Helper()
	dir := t.TempDir()
	cfg.AdminAddr, cfg.ProxyAddr = loopback(t), loopback(t)
	var conf bytes.Buffer
	mustNode(t, toml.NewEncoder(&conf).Encode(cfg))
	config, etcdFile, control := filepath.Join(dir, "proxy.toml"), filepath.Join(dir, "etcd.toml"), filepath.Join(dir, "control.json")
	mustNode(t, os.WriteFile(config, conf.Bytes(), 0600))
	mustNode(t, os.WriteFile(etcdFile, []byte(fmt.Sprintf("endpoints = [%q]\n", f.a.EndpointsFlag)), 0600))
	service, admission := filepath.Join(dir, "service.key"), filepath.Join(dir, "admission.key")
	k := f.root.ForCluster(s.ID, s.Generation)
	mustNode(t, k.Derive(consoleauth.Proxy).Save(service))
	mustNode(t, k.Derive("proxy-control").Save(admission))
	raw, err := json.Marshal(map[string]any{"cluster_id": s.ID, "name": s.Name, "generation": s.Generation, "core_endpoints": []string{f.manifest.Nodes["a"], f.manifest.Nodes["b"]}, "control_key_file": admission})
	mustNode(t, err)
	mustNode(t, os.WriteFile(control, raw, 0600))
	cmd := exec.Command(bin, "--config="+config, "--core-ha="+control, "--etcd-config="+etcdFile, "--log-level=WARN")
	cmd.Env = append(os.Environ(), "KIBIKV_CORE_KEY_FILE="+service)
	cmd.Stderr = os.Stderr
	child(t, cmd)
	api := proxy.NewApiClient(cfg.AdminAddr)
	for until := time.Now().Add(6 * time.Second); time.Now().Before(until); time.Sleep(35 * time.Millisecond) {
		if m, err := api.Model(); err == nil && m.ProxyAddr == cfg.ProxyAddr && m.SlotMoveProtocol == models.SlotMoveProtocol {
			return *m
		}
	}
	t.Fatal("Proxy child did not advertise managed admission")
	return models.Proxy{}
}

func TestManagedMigrationProcesses(t *testing.T) {
	if os.Getenv("KIBIKV_ETCD_SERVER_BINARY") == "" || os.Getenv("KIBIKV_TEST_KIBIKV_SERVER") == "" {
		t.Skip("requires isolated managed binaries")
	}
	binary := filepath.Join(t.TempDir(), "kibikv-proxy")
	if out, err := exec.CommandContext(t.Context(), "go", "build", "-o", binary, "../proxy").CombinedOutput(); err != nil {
		t.Fatalf("build proxy: %v %s", err, out)
	}
	f := setupTransferLab(t, "sync", nil, binary, false)
	run := f.sharedAdmin(t)
	a, b := f.user(t, 0, 0), f.user(t, 1, 0)
	ctx := t.Context()
	key := movingTag + "watched"
	mustNode(t, a.Set(ctx, key, "first", 0).Err())
	conn := b.Conn()
	defer conn.Close()
	for _, args := range [][]any{{"WATCH", key}, {"MULTI"}, {"SET", key, "obsolete"}} {
		mustNode(t, conn.Do(ctx, args...).Err())
	}
	raw := run("--move-slot", fmt.Sprintf("--sid=%d", f.slot), "--gid-from=1", "--gid-to=2", fmt.Sprintf("--record-epoch=%d", f.term.Epoch), "--confirm")
	var rec models.OperationReceipt
	if err := json.Unmarshal([]byte(raw), &rec); err != nil || rec.Action != "slot-move" || rec.ID == "" {
		t.Fatal(err, raw)
	}
	op := rec.ID
	for until := time.Now().Add(12 * time.Second); time.Now().Before(until); time.Sleep(60 * time.Millisecond) {
		raw = run("--operation=" + op)
		mustNode(t, json.Unmarshal([]byte(raw), &rec))
		if rec.State == models.MoveDone {
			break
		}
	}
	if rec.ID != op || rec.State != models.MoveDone {
		t.Fatal(rec)
	}
	if err := conn.Do(ctx, "EXEC").Err(); err == nil {
		t.Fatal("old transaction executed after cutover")
	}
	if a.Get(ctx, key).Val() != "first" || b.Get(ctx, key).Val() != "first" {
		t.Fatal("old transaction changed value")
	}
	mustNode(t, b.Set(ctx, key, "second", 0).Err())
	if a.Get(ctx, key).Val() != "second" || moveClient(t, f.dst.Address, "backend-cluster0", 0).Get(ctx, key).Val() != "second" {
		t.Fatal("entry did not switch")
	}
}

func TestManagedMigrationIdentity(t *testing.T) {
	f := setupTransferLab(t, "semi-async", nil, "", true)
	ctx := t.Context()
	const key = movingTag + "owner"
	named := func(i int) *goredis.Client {
		c := goredis.NewClient(&goredis.Options{Addr: f.addresses[i], Username: "orders", Password: "local-only", Protocol: 2, DisableIdentity: true, MaxRetries: -1})
		t.Cleanup(func() { c.Close() })
		return c
	}
	a, b := named(0), named(1)
	assertAccess := func() {
		t.Helper()
		if err := f.user(t, 0, 0).Get(ctx, key).Err(); err == nil || err == goredis.Nil {
			t.Fatal("anonymous read", err)
		}
		if got, err := b.Get(ctx, key).Result(); err != nil || got != "private" {
			t.Fatal(got, err)
		}
		if err := a.Del(ctx, key).Err(); err == nil || !strings.Contains(err.Error(), "NOPERM") {
			t.Fatal("ACL was lost", err)
		}
	}
	mustNode(t, a.Set(ctx, key, "private", 0).Err())
	assertAccess()
	op := operationID(t)
	f.submit(t, op, 1, 2, 200)
	f.waitState(t, op, models.MoveDone)
	assertAccess()
	if moveClient(t, f.dst.Address, "backend-cluster0", 7).Get(ctx, key).Val() != "private" || moveClient(t, f.dst.Address, "backend-cluster0", 0).Exists(ctx, key).Val() != 0 {
		t.Fatal("lost bound database")
	}
}

// 以一次真实迁移的原号轮询对照终结计数。读取回执和重复采样均不得增加提交次数。
func TestManagedMigrationTerminalMetric(t *testing.T) {
	f := prepareTransferLab(t, "sync", nil, [2]string{}, false)
	n, err := newCoreNode(f.manifest, f.a)
	mustNode(t, err)
	defer n.close()
	mustNode(t, n.startAll())
	srv := &http.Server{Handler: n}
	go srv.Serve(n.listener)
	defer srv.Close()
	f.term = f.ready(t, 0, 0)
	ctrl := n.clusters[f.term.Name].election
	check := func(done int64) {
		r := nodeSnapshot(t, ctrl.collect)
		checkCoreCounter(t, r, "slot_moves_total", map[string]int64{"committed": done, "aborted": 0, "review": 0})
	}
	check(0)
	op := operationID(t)
	f.submit(t, op, 1, 2, 200)
	f.waitState(t, op, models.MoveDone)
	for until := time.Now().Add(2 * time.Second); ctrl.moves.done.Load() == 0 && time.Now().Before(until); {
		time.Sleep(10 * time.Millisecond)
	}
	for range 2 {
		f.waitState(t, op, models.MoveDone)
		check(1)
	}
	if got := ctrl.moves.done.Load(); got != 1 {
		t.Fatal("move counted more than once", got)
	}
}
