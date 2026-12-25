//go:build unix

package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/realli07kkk/kibikv/pkg/failover"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/utils/redis"
)

// 独立监控者只在测试中参与。真实集群导入时仍必须先解除 Sentinel 管理。
func externalVoters(t *testing.T, product string, target models.Resource) (*redis.Sentinel, []string) {
	t.Helper()
	binary := os.Getenv("KIBIKV_TEST_KIBIKV_SERVER")
	monitor := redis.NewSentinel(product, "")
	t.Cleanup(monitor.Cancel)
	var nodes []string
	for range 3 {
		addr := loopback(t)
		_, port, _ := net.SplitHostPort(addr)
		name := monitor.NodeName(2)
		cfg := fmt.Sprintf("port %s\nbind 127.0.0.1\nsentinel monitor %s %s 2\nsentinel auth-pass %s backend-%s\nsentinel down-after-milliseconds %s 5000\nsentinel failover-timeout %s 15000\n", port, name, strings.Replace(target.Address, ":", " ", 1), name, product, name, name)
		file := filepath.Join(t.TempDir(), "sentinel.conf")
		mustNode(t, os.WriteFile(file, []byte(cfg), 0600))
		child(t, exec.Command(binary, file, "--sentinel"))
		nodes = append(nodes, addr)
	}
	return monitor, nodes
}

func TestManagedMigrationElectionOverlap(t *testing.T) {
	const product = "cluster0"
	const tag = "{moving}"
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	source := startGuarded(t, product, "source", "").Resource
	target, replica := nodeServer(t, product), nodeServer(t, product)
	target.ID = "target"
	client := func(addr, auth string) *redis.Client {
		c, err := redis.NewClientWithContext(ctx, addr, redis.PasswordAuthIdentity(auth), 4*time.Second)
		mustNode(t, err)
		t.Cleanup(func() { c.Close() })
		return c
	}
	old := client(source.Address, "backend-"+product)
	candidate := client(replica.Address, "backend-"+product)
	_, err := candidate.Do("CONFIG", "SET", "primaryauth", "backend-"+product)
	mustNode(t, err)
	host, port, _ := net.SplitHostPort(target.Address)
	_, err = candidate.Do("REPLICAOF", host, port)
	mustNode(t, err)
	monitor, voters := externalVoters(t, product, target)
	wait := func(name string, fn func() bool) {
		t.Helper()
		deadline := time.Now().Add(18 * time.Second)
		for ctx.Err() == nil && time.Now().Before(deadline) {
			if fn() {
				return
			}
			time.Sleep(80 * time.Millisecond)
		}
		t.Fatalf("%s not confirmed", name)
	}
	var first redis.PrimaryObservation
	wait("initial Sentinel quorum", func() bool {
		v, err := monitor.AgreedPrimary(ctx, voters, 2)
		if err != nil || v.Boot != target.BootID {
			return false
		}
		first = v
		c, err := redis.NewClientNoAuth(voters[0], time.Second)
		if err != nil {
			return false
		}
		defer c.Close()
		peers, err := c.Do("SENTINEL", "SENTINELS", monitor.NodeName(2))
		if err != nil || len(peers.([]any)) != 2 {
			return false
		}
		replicas, err := c.Do("SENTINEL", "REPLICAS", monitor.NodeName(2))
		info, _ := candidate.Info()
		return err == nil && len(replicas.([]any)) == 1 && info["master_link_status"] == "up"
	})
	prior := models.MasterEvidence{}.Election(first.Epoch)
	sid := int(proxy.Hash([]byte(tag)) % models.MaxSlotNum)
	var entry *proxy.Proxy
	f := newHA(t, 1, func(f *haFixture, s *clusterSpec) {
		// Sentinel 默认每 10 秒更新一次 INFO。预留完整刷新窗口，仍使用真实计时。
		s.HA.TTL, s.HA.Deadline = 30, 20
		cfg := proxy.NewDefaultConfig()
		cfg.ProductName, cfg.ProductAuth = product, "backend-"+product
		cfg.ProxyAddr, cfg.AdminAddr = "127.0.0.1:0", "127.0.0.1:0"
		cfg.ProxyHeapPlaceholder, cfg.ProxyMaxOffheapBytes = 0, 0
		cfg.BackendNumberDatabases = 16
		key := f.root.ForCluster(s.ID, s.Generation).Derive("proxy-control")
		entry, err = proxy.New(cfg, proxy.WithControl(s.ClusterIdentity, f.manifest.Nodes["a"], key, f.client))
		mustNode(t, err)
		t.Cleanup(func() { entry.SetTopomAdminAddr(""); entry.Close() })
		model := *entry.Model()
		s.Resources = []models.Resource{source, target, {Kind: "proxy", ID: "edge", Address: model.AdminAddr, Aliases: []string{model.ProxyAddr}, Token: model.Token, BootID: model.StartTime}}
		model.StopDigest = ""
		model.ReinitRequired = true
		st := models.NewStore(f.client, s.Name)
		mustNode(t, st.UpdateProxy(&model))
		mustNode(t, st.UpdateGroup(&models.Group{Id: 1, Servers: []*models.GroupServer{{Addr: source.Address}}}))
		mustNode(t, st.UpdateGroup(&models.Group{Id: 2, Master: prior, Servers: []*models.GroupServer{{Addr: target.Address}}}))
		slots := make([]*models.SlotMapping, models.MaxSlotNum)
		for i := range slots {
			slots[i] = &models.SlotMapping{Id: i, GroupId: 1}
		}
		slots[(sid+1)%models.MaxSlotNum].GroupId = 2
		mustNode(t, st.UpdateSlotMappings(slots))
	})
	n, err := newCoreNode(f.manifest, f.a)
	mustNode(t, err)
	defer n.close()
	mustNode(t, n.startAll())
	server := &http.Server{Handler: n}
	go server.Serve(n.listener)
	defer server.Close()
	term := f.ready(t, 0, 0)
	ctrl := n.clusters[product].election
	owner := ctrl.current.Load()
	wait("Master ready", func() bool { return owner != nil && owner.ready() })
	user := client(entry.Model().ProxyAddr, "")
	for i := 0; i < 18; i++ {
		_, err = old.Do("SET", fmt.Sprintf("%s%d", tag, i), "kept")
		mustNode(t, err)
	}
	meta, err := models.NewStore(f.client, product).LoadProxy(entry.Model().Token, true)
	mustNode(t, err)
	permit := failover.MigrationPermit{ClusterIdentity: term.ClusterIdentity, MigrationID: uuid.NewString(), Epoch: term.Epoch, Version: 1, Slot: sid, Databases: 16, Method: entry.Slots()[sid].ForwardMethod, TargetMaster: prior, SourceBoot: source.BootID, TargetBoot: target.BootID, SourceGroup: 1, TargetGroup: 2, RouteDigest: meta.AdmissionDigest, Entries: []string{meta.StartTime}}
	voter := client(voters[0], "")
	var pending *proxy.GuardedMove
	err = owner.runMove(ctx, entry, t.TempDir(), permit, source, target, func(run context.Context, move *proxy.GuardedMove, progress func() error) error {
		pending = move
		if err := move.ObserveSentinel(run, monitor, voters, 2); err != nil {
			return fmt.Errorf("initial monitor: %w", err)
		}
		started := time.Now()
		const batches = 13
		var last redis.PrimaryObservation
		var lastErr error
		// 逐批确认的总时长必须越过一次监督截止。重复读取同一游标不算进展。
		for i := 0; i < batches; i++ {
			if err := move.MoveKey(run, fmt.Sprintf("%s%d", tag, i), 0); err != nil {
				return err
			}
			if err := progress(); err != nil {
				return err
			}
			if !pause(run, ctrl.plan.Limit()/batches+25*time.Millisecond) {
				return run.Err()
			}
		}
		if time.Since(started) < ctrl.plan.Limit() || ctrl.current.Load() != owner {
			return fmt.Errorf("slow progress changed owner")
		}
		if _, err := voter.Do("SENTINEL", "FAILOVER", monitor.NodeName(2)); err != nil {
			return err
		}
		// 停止派发，等待实际新主的身份传播。观察本身不续展监督截止。
		until := time.Now().Add(16 * time.Second)
		for time.Now().Before(until) {
			obs, err := monitor.AgreedPrimary(run, voters, 2)
			last, lastErr = obs, err
			if err == nil && obs.Epoch > first.Epoch && obs.Boot == replica.BootID {
				if entry.Slots()[sid].Locked {
					return fmt.Errorf("entry frozen before confirmed election")
				}
				observed := move.ObserveSentinel(run, monitor, voters, 2)
				if errors.Is(observed, failover.ErrMigrationPending) {
					if !entry.Slots()[sid].Locked || move.MoveKey(run, tag+"17", 0) == nil {
						return fmt.Errorf("election did not revoke active permit")
					}
					if err := f.elections[0].Release(run, term); err != nil {
						return err
					}
				}
				return observed
			}
			if !pause(run, 150*time.Millisecond) {
				return run.Err()
			}
		}
		return fmt.Errorf("missing majority after promotion epoch=%d candidate=%t err=%v", last.Epoch, last.Boot == replica.BootID, lastErr)
	})
	if !errors.Is(err, failover.ErrMigrationPending) || pending == nil {
		t.Fatalf("overlap: %v", err)
	}
	record, err := pending.Record()
	mustNode(t, err)
	if record.Phase != failover.MoveReview || record.Cursor != 13 || record.Change == nil || record.Change.Boot != replica.BootID {
		t.Fatal("election evidence lost", record.Phase, record.Cursor)
	}
	// 失权后按原入口请求，替换主库不继承旧许可。接管者必须读到未决 slot。
	if f.client.CheckTerm(ctx, term) == nil {
		t.Fatal("former owner still valid")
	}
	if pending.MoveKey(ctx, tag+"17", 0) == nil || pending.Commit(ctx) == nil {
		t.Fatal("late effect accepted")
	}
	if _, err = user.Do("SET", tag+"17", "wrong"); err == nil {
		t.Fatal("frozen request executed")
	}
	if got, err := old.Do("GET", tag+"17"); err != nil || got != "kept" {
		t.Fatal("source key lost")
	}
	check := client(replica.Address, "backend-"+product)
	if got, err := check.Do("GET", tag+"17"); err != nil || got != nil {
		t.Fatal("new primary inherited stale write")
	}
	wait("restricted successor", func() bool {
		v, err := f.elections[0].Observe(ctx)
		return err == nil && v.Term.Epoch > term.Epoch && v.Term.Phase == models.Degraded
	})
	if !entry.Slots()[sid].Locked {
		t.Fatal("successor released moving slot")
	}
}
