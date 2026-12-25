package topom

import (
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/realli07kkk/kibikv/internal/oteltest"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/route"
)

// 分区期间原主库和同机 Proxy 都失联。入口重新可达时，原主库与副本已恢复复制。
func TestHAResumeAfterPartitionKeepsHealthyPrimary(t *testing.T) {
	recv := oteltest.Start(t)
	s, nodes := failoverFixture(t, 1)
	c := proxy.NewDefaultConfig()
	c.ProductAuth, c.ProductName = "", s.config.ProductName
	c.ProxyHeapPlaceholder, c.ProxyMaxOffheapBytes = 0, 0
	c.AdminAddr, c.ProxyAddr = "127.0.0.1:0", "127.0.0.1:0"
	p, err := proxy.New(c)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if err := s.OnlineProxy(p.Model().AdminAddr); err != nil {
		t.Fatal(err)
	}
	info, err := nodes[1].c.Info()
	if err != nil {
		t.Fatal(err)
	}
	g := cloneGroup(s.topo.Load().group[1])
	g.Promoting.State, g.Promoting.Index = models.ActionPreparing, 1
	g.Promoting.RunID, g.Promoting.ReplID, g.Promoting.MaxDown = info["run_id"], info["master_replid"], 50
	contextUpdateGroup(t, s, g)
	s.resumePromotions()
	got := s.topo.Load().group[1]
	sid := int(proxy.Hash([]byte("switch-key")) % MaxSlotNum)
	if got.Promoting.State != "" || got.Servers[0].Addr != nodes[0].addr || p.Slots()[sid].Locked {
		t.Fatalf("原主已恢复，仍有残留提升或 slot 锁: state=%s locked=%v", got.Promoting.State, p.Slots()[sid].Locked)
	}
	if got := dialCompatibility(t, p).do("GET", "switch-key"); string(got.Value) != "before" {
		t.Fatal(got)
	}
	s.Close()
	recv.Close()
	for _, pt := range recv.Metrics["kibikv_ha_route_convergence_duration_seconds"].GetHistogram().GetDataPoints() {
		for _, attr := range pt.Attributes {
			if attr.Key == "source" && attr.Value.GetStringValue() == "ha_retained" && pt.Count == 1 {
				return
			}
		}
	}
	t.Fatal("未记录保留原主的路由确认")
}

func TestHARetainPrimaryRetriesFromPreparingOnPublishFailure(t *testing.T) {
	s, nodes := failoverFixture(t, 1)
	c := proxy.NewDefaultConfig()
	c.ProductAuth, c.ProductName = "", s.config.ProductName
	c.ProxyHeapPlaceholder, c.ProxyMaxOffheapBytes = 0, 0
	c.AdminAddr, c.ProxyAddr = "127.0.0.1:0", "127.0.0.1:0"
	p, err := proxy.New(c)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if err := s.OnlineProxy(p.Model().AdminAddr); err != nil {
		t.Fatal(err)
	}
	info, err := nodes[1].c.Info()
	if err != nil {
		t.Fatal(err)
	}
	g := cloneGroup(s.topo.Load().group[1])
	g.Promoting.State, g.Promoting.Index = models.ActionPrepared, 1
	g.Promoting.RunID, g.Promoting.ReplID = info["run_id"], info["master_replid"]
	g.Promoting.HAUnsubmitted = true
	waitMigrationCheck(t, func() bool { return s.originalReplicationRestored(g) })
	contextUpdateGroup(t, s, g)
	// 只隔离管理入口，不能用正常关闭代替断连，否则会先送达停服回执。
	unreachable := *s.topo.Load().proxy[p.Model().Token]
	unreachable.AdminAddr = "127.0.0.1:0"
	if err := s.storeUpdateProxy(&unreachable); err != nil {
		t.Fatal(err)
	}
	if err := s.promoteServer(1, nodes[1].addr, models.ActionPrepared, nil); err == nil {
		t.Fatal("管理入口失联时不应确认发布成功")
	}
	got := s.topo.Load().group[1]
	if got.Promoting.State != models.ActionPreparing || got.Promoting.Index != 1 ||
		got.Promoting.HAUnsubmitted || got.Servers[0].Addr != nodes[0].addr {
		t.Fatalf("原路由可能只在部分入口解锁，重试必须先重新锁定 slot: %+v", got.Promoting)
	}
}

func TestHARetainPrimaryRequiresUnambiguousEvidence(t *testing.T) {
	s, nodes := failoverFixture(t, 2)
	info, err := nodes[1].c.Info()
	if err != nil {
		t.Fatal(err)
	}
	g := cloneGroup(s.topo.Load().group[1])
	g.Promoting.State, g.Promoting.Index = models.ActionPrepared, 1
	g.Promoting.RunID, g.Promoting.ReplID = info["run_id"], info["master_replid"]
	g.Promoting.HAUnsubmitted = true
	waitMigrationCheck(t, func() bool { return s.originalReplicationRestored(g) })
	for name, change := range map[string]func(*models.Group){
		"旧记录或命令结果未知": func(v *models.Group) { v.Promoting.HAUnsubmitted = false },
		"候选进程更换":     func(v *models.Group) { v.Promoting.RunID = "restarted" },
		"复制历史变化":     func(v *models.Group) { v.Promoting.ReplID = "other" },
		"提升已完成":      func(v *models.Group) { v.Promoting.State = models.ActionFinished },
		"计划切换":       func(v *models.Group) { v.Promoting.Planned = &models.PlannedFailover{} },
		"另一副本失联":     func(v *models.Group) { v.Servers[2].Addr = "127.0.0.1:0" },
	} {
		t.Run(name, func(t *testing.T) {
			v := cloneGroup(g)
			change(v)
			if s.originalReplicationRestored(v) {
				t.Fatal("证据不足时不得自动解除维护锁")
			}
		})
	}
}

// 复现主库和同机入口一起正常关停，存活入口必须独立完成锁定 slot 和新主发布。
func TestHAPromotesWithStoppedProxy(t *testing.T) {
	recv := oteltest.Start(t)
	bin := migrationServerBinary(t)
	primary := startMigrationRedis(t, bin, "--codis-enabled", "yes")
	primary.do("SET", "switch-key", "before")
	host, port, _ := net.SplitHostPort(primary.addr)
	conf := filepath.Join(t.TempDir(), "replica.conf")
	if err := os.WriteFile(conf, nil, 0600); err != nil {
		t.Fatal(err)
	}
	replica := startMigrationRedisWithConfig(t, bin, conf, "--codis-enabled", "yes", "--replicaof", host, port)
	waitMigrationCheck(t, func() bool { return replica.get("switch-key") == "before" })
	cfg := newStatsTestConfig()
	cfg.ProductAuth = ""
	s := openTopomWithConfig(t, cfg)
	defer s.Close()
	contextCreateGroup(t, s, statsTestGroup(1, primary.addr, replica.addr))
	sid := int(proxy.Hash([]byte("switch-key")) % MaxSlotNum)
	contextUpdateSlotMapping(t, s, &models.SlotMapping{Id: sid, GroupId: 1})

	start := func(admin, addr, token string) *proxy.Proxy {
		c := proxy.NewDefaultConfig()
		c.ProductAuth, c.ProductName = "", cfg.ProductName
		c.ProxyHeapPlaceholder, c.ProxyMaxOffheapBytes = 0, 0
		c.AdminAddr, c.ProxyAddr, c.ProxyToken = admin, addr, token
		p, err := proxy.New(c)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { p.Close() })
		if err := s.OnlineProxy(p.Model().AdminAddr); err != nil {
			t.Fatal(err)
		}
		return p
	}
	dead := start("127.0.0.1:0", "127.0.0.1:0", "")
	live := start("127.0.0.1:0", "127.0.0.1:0", "")
	old := dead.Model()
	if s.recordProxyStop(proxy.StopReceipt{Token: old.Token, Start: old.StartTime, Proof: old.StopDigest}) {
		t.Fatal("不能用公开摘要伪造停服回执")
	}
	dead.Close()
	if err := s.ResyncGroup(1); err == nil {
		t.Fatal("普通同步必须要求所有入口回执")
	}
	if _, err := primary.c.Do("SHUTDOWN", "NOSAVE", "NOW"); err != nil && !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
	var guard promotionGuard
	waitMigrationCheck(t, func() bool {
		h, err := s.Health([]int{1}, true)
		if err != nil || PromotionCandidate([]string{primary.addr, replica.addr}, h.Servers, 50) != replica.addr {
			return false
		}
		v := h.Servers[replica.addr]
		guard = promotionGuard{master: primary.addr, runID: v.RunID, replID: v.ReplID, maxDown: 50}
		return true
	})
	// 两份停服回执也不能代替存活入口的路由确认。同地址重新纳管后必须重新下发。
	saved := live.Model()
	live.Close()
	if err := s.promoteServer(1, replica.addr, "", &guard); err == nil || err.Error() != "HA promotion requires a surviving proxy" {
		t.Fatalf("无存活入口时未拒绝提升: %v", err)
	}
	live = start(saved.AdminAddr, saved.ProxyAddr, saved.Token)
	if err := s.promoteServer(1, replica.addr, "", &guard); err != nil {
		t.Fatal(err)
	}
	g := s.topo.Load().group[1]
	if g.Promoting.State != "" || g.Servers[0].Addr != replica.addr || g.Servers[1].Addr != primary.addr || g.Servers[1].ReplicaGroup {
		t.Fatal("提升未完成或错误地接回旧主", g)
	}
	if got := dialCompatibility(t, live).do("GET", "switch-key"); string(got.Value) != "before" {
		t.Fatal(got)
	}
	j := s.routeJournal.Load()
	if len(j.Pending) != 1 || len(j.Pending[0].Targets) != 2 {
		t.Fatal("离线入口的路由必须保留待核对记录", j)
	}
	for _, target := range j.Pending[0].Targets {
		if target.Token == old.Token && target.State != route.NotSent || target.Token == live.Model().Token && target.State != route.Confirmed {
			t.Fatal(target)
		}
	}
	s.reconcileRoutes()
	if s.routeJournal.Load() != j {
		t.Fatal("离线期间重复补发覆盖了待核对记录")
	}
	back := start(old.AdminAddr, old.ProxyAddr, old.Token)
	s.reconcileRoutes()
	if s.pendingRoutes(1) || back.Slots()[sid].BackendAddr != replica.addr || back.Slots()[sid].Locked {
		t.Fatal("同 token 重启后没有同步新主路由")
	}
	back.Close()
	live.Close()
	s.Close()
	recv.Close()
	for _, pt := range recv.Metrics["kibikv_ha_route_convergence_duration_seconds"].GetHistogram().GetDataPoints() {
		var deferred, success bool
		for _, attr := range pt.Attributes {
			if attr.Key == "source" {
				deferred = attr.Value.GetStringValue() == "ha_deferred"
			}
			if attr.Key == "success" {
				success = attr.Value.GetBoolValue()
			}
		}
		if deferred && success && pt.Count == 1 {
			return
		}
	}
	t.Fatal("遗漏带停服入口的 HA 下发计时")
}
