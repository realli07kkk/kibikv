package topom

import (
	stdcontext "context"
	"fmt"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/utils/redis"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

func failoverFixture(t *testing.T, n int) (*Topom, []*migrationRedis) {
	t.Helper()
	bin := migrationServerBinary(t)
	nodes := []*migrationRedis{startMigrationRedis(t, bin, "--codis-enabled", "yes")}
	host, port, _ := net.SplitHostPort(nodes[0].addr)
	nodes[0].do("SET", "switch-key", "before")
	addrs := []string{nodes[0].addr}
	for range n {
		r := startMigrationRedis(t, bin, "--codis-enabled", "yes", "--replicaof", host, port)
		waitMigrationCheck(t, func() bool {
			m, e := r.c.Info()
			return e == nil && m["master_link_status"] == "up" && r.get("switch-key") == "before"
		})
		nodes = append(nodes, r)
		addrs = append(addrs, r.addr)
	}
	cfg := newStatsTestConfig()
	cfg.ProductAuth = ""
	cfg.SentinelQuorum = 2
	cfg.PlannedFailoverEnabled = true
	cfg.SentinelFailoverTimeout.Set(10 * time.Second)
	s := openTopomWithConfig(t, cfg)
	t.Cleanup(func() { s.Close() })
	contextCreateGroup(t, s, statsTestGroup(1, addrs...))
	contextUpdateSlotMapping(t, s, &models.SlotMapping{Id: int(proxy.Hash([]byte("switch-key")) % MaxSlotNum), GroupId: 1})
	if _, e := s.newContext(); e != nil {
		t.Fatal(e)
	}
	return s, nodes
}

func waitPlan(t *testing.T, s *Topom, q failoverRequest) *failoverResult {
	t.Helper()
	var e error
	for deadline := time.Now().Add(22 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		var v *failoverResult
		v, e = s.plannedFailover(stdcontext.Background(), q, "dba")
		if e == nil {
			return v
		}
	}
	t.Fatalf("failed to %s plan: %v", q.Action, e)
	return nil
}

func TestPlannedFailoverValkey(t *testing.T) {
	s, nodes := failoverFixture(t, 2)
	cfg := proxy.NewDefaultConfig()
	cfg.ProductAuth, cfg.ProductName = "", s.config.ProductName
	cfg.AdminAddr, cfg.ProxyAddr = "127.0.0.1:0", "127.0.0.1:0"
	cfg.ProxyHeapPlaceholder, cfg.ProxyMaxOffheapBytes = 0, 0
	p, e := proxy.New(cfg)
	if e != nil {
		t.Fatal(e)
	}
	defer p.Close()
	if e := s.CreateProxy(p.Model().AdminAddr); e != nil {
		t.Fatal(e)
	}
	id := int(proxy.Hash([]byte("switch-key")) % MaxSlotNum)
	c := dialCompatibility(t, p)
	if v := c.do("GET", "switch-key"); string(v.Value) != "before" {
		t.Fatal(v)
	}
	ctx := stdcontext.Background()
	preview := waitPlan(t, s, failoverRequest{Group: 1, Action: "check", Index: 1})
	if preview.Source != nodes[0].addr || preview.Target != nodes[1].addr || preview.Mode != "direct" || preview.Proxies != 1 || preview.Slots != 1 {
		t.Fatal(preview)
	}
	q := failoverRequest{Group: 1, Action: "start", Ticket: preview.Ticket, Confirm: "FAILOVER"}
	if _, e := s.plannedFailover(ctx, q, "not-dba"); e == nil {
		t.Fatal("ticket reused by different user")
	}
	started, e := s.plannedFailover(ctx, q, "dba")
	if e != nil || started.Status != "accepted" || started.ID == "" {
		t.Fatalf("start %+v %v", started, e)
	}
	if !p.Slots()[id].Locked || !s.topo.Load().newContext().isGroupLocked(1) {
		t.Fatal("slot unlocked before confirmation")
	}
	if _, e := s.plannedFailover(ctx, q, "dba"); e == nil {
		t.Fatal("ticket replay")
	}
	if e := s.GroupPromoteServer(1, nodes[1].addr); e == nil {
		t.Fatal("concurrent promotion")
	}
	if e := s.SlotCreateAction((id+1)%MaxSlotNum, 1); e == nil {
		t.Fatal("new slot action during failover")
	}
	if e := s.ResyncSentinels(); e == nil {
		t.Fatal("sentinel rewrite")
	}
	if _, e := s.plannedFailover(ctx, failoverRequest{Action: "keep", Group: 1, ID: started.ID, Confirm: "KEEP"}, "dba"); e == nil {
		t.Fatal("early release")
	}
	result := waitPlan(t, s, failoverRequest{Group: 1, Action: "verify", ID: started.ID})
	if result.Status != "switched" || result.Target != nodes[1].addr || p.Slots()[id].Locked || p.Slots()[id].BackendAddr != nodes[1].addr {
		t.Fatal(result, p.Slots()[id])
	}
	g := s.topo.Load().group[1]
	if g.Promoting.Planned != nil || g.Servers[0].Addr != nodes[1].addr || g.Servers[2].Action.State != models.ActionPending || g.Servers[2].Action.PreviousMaster != nodes[0].addr {
		t.Fatal(string(g.Encode()))
	}
	c.do("SET", "switch-key", "after")
	waitMigrationCheck(t, func() bool { return nodes[1].get("switch-key") == "after" && nodes[0].get("switch-key") == "after" })
}

func startElectionMembers(t *testing.T, s *Topom) []*migrationRedis {
	t.Helper()
	var members []*migrationRedis
	for range 3 {
		conf := t.TempDir() + "/sentinel.conf"
		if e := os.WriteFile(conf, nil, 0600); e != nil {
			t.Fatal(e)
		}
		logfile := conf + ".log"
		sn := startMigrationRedisWithConfig(t, migrationServerBinary(t), conf, "--sentinel", "--logfile", logfile)
		t.Cleanup(func() {
			if !t.Failed() {
				return
			}
			body, err := os.ReadFile(logfile)
			if err != nil {
				t.Log(err)
				return
			}
			for _, line := range strings.Split(string(body), "\n") {
				if strings.Contains(line, "failover") || strings.Contains(line, "+sentinel") || strings.Contains(line, "vote") || strings.Contains(line, "+elected") || strings.Contains(line, "+selected") || strings.Contains(line, "tilt") {
					t.Logf("Sentinel %s: %s", sn.addr, line)
				}
			}
		})
		if e := s.AddSentinel(sn.addr); e != nil {
			t.Fatal(e)
		}
		members = append(members, sn)
	}
	if e := s.ResyncSentinels(); e != nil {
		t.Fatal(e)
	}
	return members
}

func TestSentinelPlannedFailoverValkey(t *testing.T) {
	s, nodes := failoverFixture(t, 1)
	members := startElectionMembers(t, s)
	ctx := stdcontext.Background()
	if _, e := s.plannedFailover(ctx, failoverRequest{Group: 1, Action: "check", Index: 1}, "dba"); e == nil {
		t.Fatal("explicit Sentinel target")
	}
	preview := waitPlan(t, s, failoverRequest{Group: 1, Action: "check"})
	if preview.Mode != "sentinel" || preview.Target != "" {
		t.Fatal(preview)
	}
	ids := s.failoverTickets[1].sentinelIDs
	if len(ids) != len(members) {
		t.Fatalf("preview has %d Sentinel IDs, want %d", len(ids), len(members))
	}
	for _, m := range members {
		view := m.do("SENTINEL", "SENTINELS", s.sentinelName(1))
		peers, ok := sentinelVoters(view, fmt.Sprint(m.do("SENTINEL", "MYID")), len(members))
		for _, id := range ids {
			if !ok || !peers[id] {
				t.Fatalf("preview issued before all Sentinel peers were connected on %s", m.addr)
			}
		}
	}
	started, e := s.plannedFailover(ctx, failoverRequest{Group: 1, Action: "start", Ticket: preview.Ticket, Confirm: "FAILOVER"}, "dba")
	if e != nil || started.Status != "accepted" {
		t.Fatalf("start %+v %v", started, e)
	}
	result := waitPlan(t, s, failoverRequest{Group: 1, Action: "verify", ID: started.ID})
	if result.Status != "switched" || result.Target != nodes[1].addr || s.topo.Load().group[1].Servers[0].Addr != nodes[1].addr {
		t.Fatal(result)
	}
	for _, sn := range members {
		a := sn.do("SENTINEL", "GET-PRIMARY-ADDR-BY-NAME", s.sentinelName(1)).([]any)
		if net.JoinHostPort(fmt.Sprint(a[0]), fmt.Sprint(a[1])) != nodes[1].addr {
			t.Fatal(a)
		}
	}
}

func TestPlannedFailoverGuard(t *testing.T) {
	s, nodes := failoverFixture(t, 1)
	c := newApiClient(s)
	url := c.encodeURL("/api/topom/group/failover/%s", c.xauth)
	for _, bad := range []any{map[string]any{"action": "check", "group": 1, "index": 1, "addr": nodes[0].addr}, failoverRequest{Group: 1, Action: "start", Confirm: "FAILOVER"}, failoverRequest{Group: 1, Action: "check", Index: -1}} {
		if e := rpc.ApiPutJson(url, bad, nil); e == nil {
			t.Fatal(bad)
		}
	}
	var plan failoverResult
	if e := rpc.ApiPutJson(url, failoverRequest{Action: "check", Group: 1, Index: 1}, &plan); e != nil || plan.Ticket == "" {
		t.Fatal(e, plan)
	}
	if e := s.EnableReplicaGroups(1, nodes[1].addr, true); e != nil {
		t.Fatal(e)
	}
	if e := rpc.ApiPutJson(url, failoverRequest{Action: "start", Group: 1, Confirm: "FAILOVER", Ticket: plan.Ticket}, nil); e == nil {
		t.Fatal("stale topology")
	}
	if s.topo.Load().group[1].Promoting.State != "" {
		t.Fatal("stale check locked the group")
	}
	if e := s.ResyncGroup(1); e != nil {
		t.Fatal(e)
	}
	plan2 := waitPlan(t, s, failoverRequest{Group: 1, Action: "check", Index: 1})
	s.topoWriteMu.Lock()
	g, e := s.lockPlannedGroup(1, s.failoverTickets[1])
	s.topoWriteMu.Unlock()
	if e != nil {
		t.Fatal(e)
	}
	p := g.Promoting.Planned
	if p.ID == "" || p.Submitted || plan2.Ticket == "" {
		t.Fatal(p)
	}
	s.resumePromotions()
	snap := s.topo.Load()
	if snap.group[1].Promoting.Planned == nil || !snap.newContext().isGroupLocked(1) || snap.group[1].Servers[0].Addr != nodes[0].addr {
		t.Fatal("resumed by force")
	}
	q := failoverRequest{Action: "keep", Group: 1, ID: p.ID, Confirm: "KEEP"}
	released, e := s.plannedFailover(stdcontext.Background(), q, "dba")
	if e != nil || released.Status != "kept" || s.topo.Load().newContext().isGroupLocked(1) {
		t.Fatal(e, released)
	}
	if _, e = s.plannedFailover(stdcontext.Background(), q, "dba"); e == nil {
		t.Fatal("replayed release")
	}
}

func TestPlannedFailoverOutcome(t *testing.T) {
	p := &models.PlannedFailover{Submitted: true, Source: "old", Target: "new", Offset: 41, ReplID: "history", HoldUntil: 100, RunIDs: map[string]string{"old": "1", "new": "2"}}
	v := &failoverInspection{primary: "new", ids: p.RunIDs, offset: 41, info: map[string]map[string]string{"new": {"master_replid": "next", "master_replid2": "history", "second_repl_offset": "42"}, "old": {"master_replid": "history"}}}
	if e := checkFailoverOutcome(p, v, false, 80); e != nil {
		t.Fatal(e)
	}
	for _, change := range []func(*models.PlannedFailover){
		func(x *models.PlannedFailover) { x.Submitted = false },
		func(x *models.PlannedFailover) { x.ReplID = "changed" },
		func(x *models.PlannedFailover) { x.RunIDs = map[string]string{"new": "restarted"} },
		func(x *models.PlannedFailover) { x.Offset = 42 },
		func(x *models.PlannedFailover) { x.Target = "other" },
		func(x *models.PlannedFailover) { x.Sentinels = []string{"sentinel"}; x.Epoch = 1 },
	} {
		bad := *p
		change(&bad)
		if checkFailoverOutcome(&bad, v, false, 120) == nil {
			t.Fatal(bad)
		}
	}
	v.primary = "old"
	if checkFailoverOutcome(p, v, false, 150) == nil || checkFailoverOutcome(p, v, true, 80) == nil || checkFailoverOutcome(p, v, true, 120) != nil {
		t.Fatal("unsafe release")
	}
}

func TestSentinelVoterReadiness(t *testing.T) {
	peer := func(id, flags string) []any { return []any{"runid", id, "flags", flags} }
	ok := peer("b", "sentinel")
	for _, raw := range []any{
		nil, []any{ok}, []any{ok, ok}, []any{ok, peer("a", "sentinel")},
		[]any{ok, peer("", "sentinel")}, []any{ok, peer("c", "sentinel,disconnected")},
		[]any{ok, peer("c", "s_down,sentinel")}, []any{ok, peer("c", "master")},
		[]any{ok, []any{"flags", "sentinel", "runid", "c", "runid", "b"}},
	} {
		if _, ready := sentinelVoters(raw, "a", 3); ready {
			t.Fatalf("accepted inconsistent vote membership: %v", raw)
		}
	}
	ids, ready := sentinelVoters([]any{ok, peer("c", "sentinel")}, "a", 3)
	if !ready || !ids["a"] || !ids["b"] || !ids["c"] {
		t.Fatal(ids, ready)
	}
	v := &failoverInspection{primary: "p", info: map[string]map[string]string{"p": {"master_replid": "r"}}, sentinelIDs: []string{"a", "b", "c"}}
	p := &models.PlannedFailover{Source: "p", ReplID: "r"}
	if !v.matchesPlan(p, []string{"a", "b", "c"}) || v.matchesPlan(p, []string{"a", "c", "b"}) || v.matchesPlan(p, []string{"a", "b", "d"}) {
		t.Fatal("preview must bind each Sentinel identity to its registered address")
	}
}

// 只暂停 Core 的订阅。主库与副本之间的复制、Sentinel 选举和 Proxy 监听都走真实进程及 TCP。
func TestSentinelElectionRoutesValkey(t *testing.T) {
	s, nodes := failoverFixture(t, 1)
	cfg := proxy.NewDefaultConfig()
	cfg.ProductName, cfg.ProductAuth = s.config.ProductName, ""
	cfg.AdminAddr, cfg.ProxyAddr = "127.0.0.1:0", "127.0.0.1:0"
	cfg.ProxyHeapPlaceholder, cfg.ProxyMaxOffheapBytes = 0, 0
	p, err := proxy.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	if err := s.CreateProxy(p.Model().AdminAddr); err != nil {
		t.Fatal(err)
	}
	members := startElectionMembers(t, s)
	id := int(proxy.Hash([]byte("switch-key")) % MaxSlotNum)
	waitPlan(t, s, failoverRequest{Action: "check", Group: 1})
	waitMigrationCheck(t, func() bool {
		g := s.topo.Load().group[1]
		return g.Master.Source == models.MasterSentinel && !g.MasterPending && p.Slots()[id].BackendMaster == g.Master
	})
	initial := s.topo.Load().group[1].Master
	watch := func(enabled bool) {
		s.topoWriteMu.Lock()
		defer s.topoWriteMu.Unlock()
		s.mu.Lock()
		defer s.mu.Unlock()
		var servers []string
		if enabled {
			servers = s.topo.Load().sentinel.Servers
		}
		s.rewatchSentinels(servers)
	}
	watch(false)
	members[0].do("SENTINEL", "FAILOVER", s.sentinelName(1))
	waitMigrationCheck(t, func() bool { return p.HasSwitched() && p.Slots()[id].BackendAddr == nodes[1].addr })
	proof := p.Slots()[id].BackendMaster
	if !proof.Supersedes(initial) || s.topo.Load().group[1].Servers[0].Addr != nodes[0].addr {
		t.Fatalf("未形成先行选举窗口 %v → %v", initial, proof)
	}
	if err := s.ResyncGroup(1); err != nil {
		t.Fatal(err)
	}
	if !p.HasSwitched() || !s.masterConflict(1) || p.Slots()[id].BackendAddr != nodes[1].addr {
		t.Fatal("旧主覆盖真实选举")
	}
	c := dialCompatibility(t, p)
	if reply := c.do("SET", "switch-key", "after"); string(reply.Value) != "OK" {
		t.Fatalf("写入未到新主 %v", reply)
	}
	// Sentinel 切换复制角色时会断开原有普通连接。用新连接独立核对角色和写入。
	check, err := redis.NewClientNoAuth(nodes[1].addr, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer check.Close()
	if info, err := check.Info(); err != nil || info["role"] != "master" {
		t.Fatalf("候选角色 %s %v", info["role"], err)
	}
	voter := redis.NewSentinel(s.config.ProductName, "")
	defer voter.Cancel()
	info, err := check.Info()
	if err != nil {
		t.Fatal(err)
	}
	waitMigrationCheck(t, func() bool {
		current, err := voter.AgreedPrimary(t.Context(), s.topo.Load().sentinel.Servers, 1)
		return err == nil && current.Addr == nodes[1].addr && current.Boot == info["run_id"] && current.Epoch == proof.Epoch
	})
	if got, err := check.Do("GET", "switch-key"); err != nil || fmt.Sprint(got) != "after" {
		t.Fatalf("新主读回 %v %v", got, err)
	}
	watch(true)
	waitMigrationCheck(t, func() bool {
		g := s.topo.Load().group[1]
		return g.Servers[0].Addr == nodes[1].addr && g.Master == proof && !g.MasterPending && !g.OutOfSync && !p.HasSwitched() && !s.pendingRoutes(1)
	})
	if route := p.Slots()[id]; route.BackendAddr != nodes[1].addr || route.BackendMaster != proof {
		t.Fatal(route)
	}
	t.Logf("Sentinel config-epoch %d → %d, Core 旧路由未回退，重订阅后全组确认", initial.Epoch, proof.Epoch)
}
