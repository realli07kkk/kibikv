package topom

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
)

func openRouteTestTopom(t *testing.T) *Topom {
	cfg := newStatsTestConfig()
	cfg.RDBAnalysisWorkspace = t.TempDir()
	cfg.DataMigrationWorkspace = t.TempDir()
	tm := openTopomWithConfig(t, cfg)
	t.Cleanup(func() { tm.Close() })
	return tm
}

// 只延迟组 2 的路由应答，检查针对组 1 的再次探测能否在管理客户端超时前完成。
func TestHealthDuringSlowGroupResync(t *testing.T) {
	tm := openRouteTestTopom(t)
	var probeAt = time.Now()
	seen := make(chan time.Duration, 2)
	backend := redistest.NewServer(t, func(args []string) *redistest.Resp {
		if strings.ToUpper(args[0]) == "INFO" {
			seen <- time.Since(probeAt)
		}
		return statsTestHandler(args)
	})
	start, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(start)
		<-release
		fmt.Fprint(w, "\"OK\"")
	}))
	defer slow.Close()
	defer unblock()
	contextCreateGroup(t, tm, statsTestGroup(1, backend.Addr()))
	contextCreateGroup(t, tm, statsTestGroup(2, "127.0.0.1:2"))
	contextUpdateSlotMapping(t, tm, &models.SlotMapping{Id: 9, GroupId: 2})
	contextCreateProxy(t, tm, &models.Proxy{Token: "slow", AdminAddr: strings.TrimPrefix(slow.URL, "http://")})
	if _, err := tm.newContext(); err != nil {
		t.Fatal(err)
	}
	c := newApiClient(tm)
	done := make(chan error, 1)
	go func() { done <- tm.ResyncGroup(2) }()
	select {
	case <-start:
	case err := <-done:
		t.Fatalf("resync did not send %v", err)
	case <-time.After(time.Second):
		t.Fatal("no resync")
	}
	before := time.Now()
	if _, e := c.Health(nil, false); e != nil {
		t.Fatal(e)
	}
	t.Logf("normal health=%s", time.Since(before))
	before = time.Now()
	h, e := c.Health([]int{1}, true)
	elapsed := time.Since(before)
	if !tm.mu.TryLock() {
		t.Error("重同步仍跨网络持有全局互斥锁")
	} else {
		tm.mu.Unlock()
	}
	unblock()
	if er := <-done; er != nil {
		t.Fatal(er)
	}
	select {
	case hit := <-seen:
		t.Logf("INFO received %s after setup started, group1 probe API=%s err=%v", hit, elapsed, e)
	default:
		t.Fatal("no INFO sent")
	}
	if e != nil || elapsed > time.Second || h.Servers[backend.Addr()] == nil || !h.Servers[backend.Addr()].Probe {
		t.Errorf("慢同步期间定向复探未按时返回有效样本 %v", e)

	}
}

// 使用真实的 slot 迁移执行器初始化和 QPS 发布，观察 slot 迁移批次循环的退出条件。
// 无须实际移动任何键，故不对重新扫描耗时或吞吐作推断。
func TestMigrationUnaffectedByQPS(t *testing.T) {
	tm := openRouteTestTopom(t)
	src := newAdmissionFakeServer(t, "valkey", "review-src")
	defer src.Close()
	dst := newAdmissionFakeServer(t, "valkey", "review-dst")
	defer dst.Close()
	migratingSlot(t, tm, src, dst)
	a, err := tm.newSlotActionMigration(100)
	if err != nil || a == nil {
		t.Fatalf("migration setup %v", err)
	}
	defer a.close()
	if a.cancelled() {
		t.Fatal("session already cancelled before update")
	}
	if _, err := tm.UpdateProxyQPSLimit(&ProxyQPSLimitUpdateRequest{Limit: 100}); err != nil {
		t.Fatal(err)
	}
	if a.cancelled() {
		t.Errorf("unrelated QPS update invalidates migration entry: %v", tm.topo.Load().proxyQPSLimit)
	}
}
func TestMasterElectionSurvivesReload(t *testing.T) {
	tm := openRouteTestTopom(t)
	const a, b = "127.0.0.1:1", "127.0.0.1:2"
	contextCreateGroup(t, tm, statsTestGroup(1, a, b))
	contextUpdateSlotMapping(t, tm, &models.SlotMapping{Id: 1, GroupId: 1})
	report := func(addr string, epoch int64) {
		t.Helper()
		if err := tm.switchMasterEpochs(map[int]string{1: addr}, map[int]int64{1: epoch}, nil); err != nil {
			t.Fatal(err)
		}
	}
	report(a, 0)
	report(b, 8)
	if err := tm.Reload(); err != nil {
		t.Fatal(err)
	}
	report(a, 7)
	report(a, 8)
	slots, err := tm.Slots()
	if err != nil || slots[1].BackendAddr != b || slots[1].BackendMaster.Epoch != 8 || slots[1].BackendMaster.Source != models.MasterSentinel {
		t.Fatalf("迟到通知覆盖主库 %v %v", slots[1], err)
	}
	report(a, 9)
	if g := getGroup(t, tm, 1); g.Master.Epoch != 9 || g.Servers[0].Addr != a {
		t.Fatal(g)
	}
}

func TestHealthProbeBudgetIncludesPublication(t *testing.T) {
	tm := openRouteTestTopom(t)
	server := redistest.NewServer(t, statsTestHandler)
	contextCreateGroup(t, tm, statsTestGroup(1, server.Addr()))
	if _, err := tm.newContext(); err != nil {
		t.Fatal(err)
	}
	tm.mu.Lock()
	done := make(chan error, 1)
	go func() {
		h, err := tm.Health([]int{1}, true)
		if err == nil && (h.Servers[server.Addr()] == nil || !h.Servers[server.Addr()].Probe) {
			err = fmt.Errorf("missing real-time probe")
		}
		done <- err
	}()
	select {
	case err := <-done:
		tm.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		tm.mu.Unlock()
		<-done
		t.Fatal("发布阻塞导致复探丢失")
	}
	waitForStatsView(t, tm, server.Addr())
	v, err := tm.Stats()
	if err != nil {
		t.Fatal(err)
	}
	if c := v.Coordinator; c.DeferredProbes != 1 || c.ProbeBatches != 1 || c.ProbeNetworkNS == 0 || c.ProbePublishNS == 0 {
		t.Fatalf("复探分段统计错误 %+v", c)
	}
}
func TestMasterElectionDrainsMigrationBeforePublish(t *testing.T) {
	tm := openTopom(t)
	defer tm.Close()
	src := newAdmissionFakeServer(t, "valkey", "previous")
	dst := newAdmissionFakeServer(t, "valkey", "destination")
	next := newAdmissionFakeServer(t, "valkey", "elected")
	defer src.Close()
	defer dst.Close()
	defer next.Close()
	migratingSlot(t, tm, src, dst)
	contextUpdateGroup(t, tm, statsTestGroup(200, src.Addr, next.Addr))
	p, c := openProxy(t)
	defer c.Shutdown()
	contextCreateProxy(t, tm, p)
	if err := tm.ResyncGroup(200); err != nil {
		t.Fatal(err)
	}
	m, err := tm.newSlotActionMigration(100)
	if err != nil || m == nil {
		t.Fatal(err)
	}
	defer m.close()
	report := func(addr string, epoch int64) {
		t.Helper()
		if err := tm.switchMasterEpochs(map[int]string{200: addr}, map[int]int64{200: epoch}, nil); err != nil {
			t.Fatal(err)
		}
	}
	report(next.Addr, 9)
	report(src.Addr, 8)
	g := getGroup(t, tm, 200)
	if g.Servers[0].Addr != src.Addr || g.Election == nil || g.Election.Addr != next.Addr || !m.cancelled() {
		t.Fatalf("旧批次未排空 %+v", g)
	}
	if err := tm.SlotActionComplete(100); err == nil {
		t.Fatal("切主过程中确认了旧批次")
	}
	m.close()
	if other, err := tm.newSlotActionMigration(100); err != nil || other != nil {
		t.Fatal("在旧主开启了新批次", err)
	}
	tm.reconcileRoutes()
	g = getGroup(t, tm, 200)
	if g.Servers[0].Addr != next.Addr || g.Election != nil || g.MasterPending || g.OutOfSync || g.Master.Epoch != 9 {
		t.Fatal(g)
	}
	slots, err := c.Slots()
	if err != nil || slots[100].MigrateFrom != next.Addr || slots[100].MigrateMaster.Epoch != 9 || slots[100].BackendAddr != dst.Addr {
		t.Fatal(err, slots[100])
	}
	seq := tm.dispatchSeq
	report(src.Addr, 9)
	report(next.Addr, 9)
	stats, err := tm.Stats()
	if err != nil || stats.HA.Masters["200"] != next.Addr || tm.dispatchSeq != seq {
		t.Fatal("迟到报告影响选举或触发重复下发", err)
	}
}
func TestReinitDoesNotHoldStateLockOrStartChangedProxy(t *testing.T) {
	tm := openTopom(t)
	defer tm.Close()
	begun, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	var started atomic.Bool
	var model models.Proxy
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/fillslots/"):
			close(begun)
			<-release
		case strings.HasSuffix(r.URL.Path, "/model"):
			<-release
			p := model
			p.StartTime = "replacement"
			json.NewEncoder(w).Encode(p)
			return
		case strings.Contains(r.URL.Path, "/start/"):
			started.Store(true)
		}
		fmt.Fprint(w, `"OK"`)
	}))
	defer proxy.Close()
	defer unblock()
	model = models.Proxy{Token: "changing", AdminAddr: strings.TrimPrefix(proxy.URL, "http://"), StartTime: "original"}
	contextCreateProxy(t, tm, &model)
	done := make(chan error, 1)
	go func() { done <- tm.ReinitProxy("changing") }()
	select {
	case <-begun:
	case <-time.After(2 * time.Second):
		t.Fatal("no reinit")
	}
	if !tm.mu.TryLock() {
		t.Error("reinit held global lock")
	} else {
		tm.mu.Unlock()
	}
	if !tm.topo.Load().proxy[model.Token].ReinitRequired {
		t.Error("missing durable guard")
	}
	unblock()
	if err := <-done; err == nil || started.Load() || !tm.topo.Load().proxy[model.Token].ReinitRequired {
		t.Fatal("started changed process", err)
	}
}
