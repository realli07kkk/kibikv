package proxy

import (
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/internal/oteltest"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
	"github.com/realli07kkk/kibikv/pkg/telemetry"
	"github.com/realli07kkk/kibikv/pkg/utils/redis"
)

func TestMasterProbeRechecksState(t *testing.T) {
	for _, scene := range []string{"monitor", "topology", "watermark", "evidence", "close"} {
		t.Run(scene, func(t *testing.T) {
			p := newBareProxy(t)
			p.router = NewRouter(newProxyConfig())
			defer p.Close()
			source := redis.NewSentinel("prod", "")
			p.ha.monitor = source
			a := hotKeySwitchBackend(t, "a", "old").Addr()
			m := &models.Slot{Id: 7, BackendAddr: a, BackendAddrGroupId: 1, DispatchEpoch: 1, DispatchSeq: 1}
			mustNoError(t, p.FillSlot(m))
			mustNoError(t, p.switchMasterEpochs(map[int]string{1: a}, map[int]int64{1: 1}, source))
			started, release := make(chan struct{}, 1), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			defer unblock()
			b := redistest.NewServer(t, func(args []string) *redistest.Resp {
				if strings.EqualFold(args[0], "INFO") {
					started <- struct{}{}
					<-release
					return redistest.Bulk("run_id:candidate\r\n")
				}
				return redistest.OK()
			})
			done := make(chan error, 1)
			go func() { done <- p.switchMasterEpochs(map[int]string{1: b.Addr()}, map[int]int64{1: 2}, source) }()
			select {
			case <-started:
			case <-time.After(2 * time.Second):
				t.Fatal("未收到主库探测")
			}
			if !p.mu.TryLock() {
				t.Error("INFO 等待期间仍占用 Proxy.mu")
			} else {
				p.mu.Unlock()
			}
			if !p.router.mu.TryLock() {
				t.Error("INFO 等待期间仍占用 Router.mu")
			} else {
				p.router.mu.Unlock()
			}
			if t.Failed() {
				unblock()
				<-done
				return
			}
			wantEpoch := int64(1)
			switch scene {
			case "monitor":
				mustNoError(t, p.SetSentinels(nil))
			case "topology":
				// 同一地址先锁再解锁，旧轮不能仅凭主库地址判定拓扑有效。
				for _, locked := range []bool{true, false} {
					m.Locked = locked
					m.DispatchSeq++
					mustNoError(t, p.FillSlot(m))
				}
			case "watermark":
				// 同一地址的路由下发序号也会增加，不能只比较 slot 内连接和主库信息。
				m.DispatchSeq++
				mustNoError(t, p.FillSlot(m))
			case "evidence":
				// 地址不变时，提高 Sentinel 配置版本不会改变 slot 表版本。
				mustNoError(t, p.switchMasterEpochs(map[int]string{1: a}, map[int]int64{1: 3}, source))
				wantEpoch = 3
			case "close":
				mustNoError(t, p.Close())
			}
			unblock()
			err := <-done
			if scene == "close" {
				if err != ErrClosedProxy {
					t.Fatalf("关闭后返回 %v", err)
				}
				return
			}
			if scene == "monitor" && err != nil || scene != "monitor" && err != errStaleMasterProbe {
				t.Fatalf("旧探测处理错误 %v", err)
			}
			_, accepted := p.GetSentinels()
			if scene == "monitor" && len(accepted) != 0 || scene != "monitor" && accepted[1] != a {
				t.Fatalf("旧探测污染监控视图 %v", accepted)
			}
			if st := p.router.GetSlot(7); st.BackendAddr != a || st.BackendMaster.Epoch != wantEpoch || p.HasSwitched() {
				t.Fatalf("旧探测覆盖路由 %+v", st)
			}
		})
	}
}

func TestMasterProbeCommitsOnlyCurrentGroups(t *testing.T) {
	p := newBareProxy(t)
	p.router = NewRouter(newProxyConfig())
	defer p.Close()
	a := hotKeySwitchBackend(t, "a", "a").Addr()
	b := hotKeySwitchBackend(t, "b", "b").Addr()
	for gid, addr := range map[int]string{1: a, 2: b} {
		mustNoError(t, p.FillSlot(&models.Slot{Id: gid, BackendAddr: addr, BackendAddrGroupId: gid}))
	}
	started, release := make(chan struct{}, 1), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	c := redistest.NewServer(t, func(args []string) *redistest.Resp {
		if strings.EqualFold(args[0], "INFO") {
			started <- struct{}{}
			<-release
			return redistest.Bulk("run_id:c\r\n")
		}
		return redistest.OK()
	}).Addr()
	done := make(chan error, 1)
	go func() {
		done <- p.switchMasterEpochs(map[int]string{1: c, 2: c}, map[int]int64{1: 2, 2: 2}, nil)
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("未收到主库探测")
	}
	mustNoError(t, p.switchMasterEpochs(map[int]string{1: a, 3: b}, map[int]int64{1: 3}, nil))
	unblock()
	if err := <-done; err != errStaleMasterProbe {
		t.Fatalf("部分过期应要求重试，实际 %v", err)
	}
	_, accepted := p.GetSentinels()
	if accepted[1] != a || accepted[2] != c || accepted[3] != b {
		t.Fatalf("监控视图丢失有效结果或覆盖了新观察 %v", accepted)
	}
	delete(accepted, 3)
	if _, again := p.GetSentinels(); again[3] != b {
		t.Fatal("读方修改了内部的监控结果")
	}
	for gid, want := range map[int]int64{1: 3, 2: 2} {
		if st := p.router.GetSlot(gid); st.BackendMaster.Epoch != want || st.BackendAddr != accepted[gid] {
			t.Fatalf("组 %d 主库视图不一致 %+v", gid, st)
		}
	}
}

// 首轮 PING、INFO 各自小于单地址上限，合计却超过了它。
// 模拟同一实例的两个地址，重复报告不能降低已接受的 Sentinel 配置版本，也不能把副本读当成已确认。
func TestMasterAliasConverges(t *testing.T) {
	for _, scene := range []string{"timeout", "failed", "core", "different"} {
		t.Run(scene, func(t *testing.T) {
			p := newBareProxy(t)
			p.router = NewRouter(newProxyConfig())
			defer p.Close()
			a := hotKeySwitchBackend(t, "a", "same").Addr()
			var ping, info atomic.Int32
			b := redistest.NewServer(t, func(args []string) *redistest.Resp {
				switch strings.ToUpper(args[0]) {
				case "PING":
					if ping.Add(1) == 1 && scene == "timeout" {
						time.Sleep(65 * time.Millisecond)
					}
				case "INFO":
					if scene == "different" {
						info.Add(1)
						return redistest.Bulk("run_id:other\r\n")
					}
					if info.Add(1) == 1 {
						if scene != "timeout" {
							return redistest.Error("ERR unavailable")
						}
						time.Sleep(65 * time.Millisecond)
					}
					return redistest.Bulk("run_id:same\r\n")
				}
				return redistest.OK()
			}).Addr()
			proof := models.MasterEvidence{Source: models.MasterSentinel, Epoch: 1}
			m := &models.Slot{Id: 1, BackendAddr: a, BackendAddrGroupId: 1, BackendMaster: proof, DispatchEpoch: 1, DispatchSeq: 1}
			mustNoError(t, p.FillSlot(m))
			observe := func() {
				t.Helper()
				mustNoError(t, p.switchMasterEpochs(map[int]string{1: b}, map[int]int64{1: 2}, nil))
			}
			observe()
			if st := p.router.GetSlot(1); st.BackendAddr != b || st.BackendMaster.Epoch != 2 || !p.HasSwitched() || info.Load() != 1 {
				t.Fatalf("首次选举未及时采用 B %+v，INFO 次数 %d", st, info.Load())
			}
			if scene != "core" {
				observe()
				if scene != "different" && (p.router.GetSlot(1).BackendAddr != a || info.Load() != 2) {
					t.Errorf("同代际重报未复核别名，INFO 次数 %d", info.Load())
				}
				observe()
				want := int32(2)
				if scene == "different" {
					want = 1
				}
				if info.Load() != want {
					t.Errorf("身份核实后不应继续探测，INFO 次数 %d", info.Load())
				}
			}
			m.BackendMaster = proof.Election(2)
			m.DispatchSeq++
			mustNoError(t, p.FillSlot(m))
			m.DispatchSeq++
			m.Locked = true
			err := p.FillSlot(m)
			st := p.router.GetSlot(m.Id)
			if scene == "different" {
				mustErrorPrefix(t, err, errDispatchConflictPrefix)
				if st.Locked || st.BackendAddr != b || !p.HasSwitched() || st.DispatchSeq != 2 {
					t.Fatalf("不同主库误获确认 %+v", st)
				}
				return
			}
			mustNoError(t, err)
			_, accepted := p.GetSentinels()
			if !st.Locked || st.BackendAddr != a || st.BackendMaster != m.BackendMaster || st.DispatchSeq != 3 ||
				p.HasSwitched() || accepted[1] != a || p.router.masterRoutes()[1].Since != 0 {
				t.Fatalf("别名收敛后 slot 锁或确认异常 %+v %v", st, accepted)
			}
		})
	}
}

// 在目标地址之前填满本轮 8 个工作协程的时间预算。未开始的地址也必须能在下一轮收敛。
func TestMasterAliasSkipped(t *testing.T) {
	d := testRouter(t)
	a, b := hotKeySwitchBackend(t, "a", "shared"), hotKeySwitchBackend(t, "b", "shared")
	m := &models.Slot{Id: 5, BackendAddr: a.Addr(), BackendAddrGroupId: 1, DispatchEpoch: 1, DispatchSeq: 1}
	mustNoError(t, d.FillSlot(m))
	masters, epochs := map[int]string{1: b.Addr()}, map[int]int64{1: 2}
	release := make(chan struct{})
	defer close(release)
	var waiting []string
	for range 48 {
		be := redistest.NewServer(t, func([]string) *redistest.Resp {
			<-release
			return redistest.OK()
		})
		waiting = append(waiting, be.Addr())
	}
	d.mu.Lock()
	plan := d.planMasters(masters, epochs)
	plan.addresses = append(waiting, plan.addresses...)
	plan.resolve(d, nil, nil)
	err := d.commitMasters(plan, masters, epochs)
	d.mu.Unlock()
	mustNoError(t, err)
	if a.CountCommand("INFO") != 0 || b.CountCommand("INFO") != 0 || d.GetSlot(5).BackendAddr != b.Addr() {
		t.Fatal("未覆盖本轮未执行的身份探测")
	}
	mustNoError(t, d.observeMasters(masters, epochs))
	if a.CountCommand("INFO") != 1 || b.CountCommand("INFO") != 1 || d.GetSlot(5).BackendAddr != a.Addr() {
		t.Fatal("未执行的地址没有在下轮重新核对")
	}
}

func TestMasterAliasRetryBudget(t *testing.T) {
	d := testRouter(t)
	var ready atomic.Bool
	a := redistest.NewServer(t, func(args []string) *redistest.Resp {
		if strings.EqualFold(args[0], "INFO") {
			if !ready.Load() {
				return redistest.Error("ERR missing")
			}
			return redistest.Bulk("run_id:shared\r\n")
		}
		return redistest.OK()
	})
	b := hotKeySwitchBackend(t, "b", "shared")
	checkMetrics := func(pending float64, recovered int64) {
		t.Helper()
		recv := oteltest.Start(t)
		provider, err := telemetry.Open("proxy", "prod", d.collectMasterIdentity)
		mustNoError(t, err)
		provider.Close()
		recv.Close()
		points := recv.Metrics["kibikv_ha_identity_pending_groups"].GetGauge().GetDataPoints()
		if len(points) != 1 || points[0].GetAsDouble() != pending || recv.Sum("kibikv_ha_identity_recovered_total") != recovered ||
			recv.Contains(a.Addr()) || recv.Contains(b.Addr()) {
			t.Fatalf("待复核组或恢复计数错误 %v", recv.Metrics)
		}
	}
	m := &models.Slot{Id: 5, BackendAddr: a.Addr(), BackendAddrGroupId: 1, DispatchEpoch: 1, DispatchSeq: 1}
	mustNoError(t, d.FillSlot(m))
	masters, epochs := map[int]string{1: b.Addr()}, map[int]int64{1: 2}
	mustNoError(t, d.observeMasters(masters, epochs))
	// 同一 Sentinel 配置版本报告不同地址、版本更低或缺少版本时，均不能触发复核或改写已接受的地址。
	mustNoError(t, d.observeMasters(map[int]string{1: a.Addr()}, epochs))
	mustNoError(t, d.observeMasters(masters, map[int]int64{1: 1}))
	mustNoError(t, d.SwitchMasters(map[int]string{1: a.Addr()}))
	if a.CountCommand("INFO") != 1 || d.GetSlot(5).BackendAddr != b.Addr() {
		t.Fatal("无效观察参与了身份复核")
	}
	for range 6 {
		mustNoError(t, d.observeMasters(masters, epochs))
	}
	if a.CountCommand("INFO") != 3 || b.CountCommand("INFO") != 3 || d.GetSlot(5).BackendAddr != b.Addr() {
		t.Fatal("同一选举只允许额外复核两次")
	}
	checkMetrics(1, 0)
	ready.Store(true)
	m.DispatchSeq++
	m.Locked = true
	m.BackendMaster = models.MasterEvidence{Source: models.MasterSentinel, Epoch: 1}
	mustErrorPrefix(t, d.FillSlot(m), errDispatchConflictPrefix)
	if a.CountCommand("INFO") != 3 {
		t.Fatal("旧代际不得借别名复核回切")
	}
	m.BackendMaster.Epoch++
	mustNoError(t, d.FillSlot(m))
	if st := d.GetSlot(5); !st.Locked || d.HasSwitched() || st.BackendAddr != a.Addr() || a.CountCommand("INFO") != 4 {
		t.Fatalf("重试耗尽后 Core 应能独立核对 %+v", st)
	}
	checkMetrics(0, 1)
}

func TestMasterAliasRecheckStale(t *testing.T) {
	for _, scene := range []string{"sentinel", "core", "monitor", "watermark", "tenure"} {
		t.Run(scene, func(t *testing.T) {
			p := newBareProxy(t)
			p.router = NewRouter(newProxyConfig())
			defer p.Close()
			source := redis.NewSentinel("prod", "")
			p.ha.monitor = source
			started, release := make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			defer unblock()
			var attempts atomic.Int32
			a := redistest.NewServer(t, func(args []string) *redistest.Resp {
				if strings.EqualFold(args[0], "INFO") {
					if attempts.Add(1) == 1 {
						return redistest.Error("ERR missing")
					}
					close(started)
					<-release
					return redistest.Bulk("run_id:shared\r\n")
				}
				return redistest.OK()
			}).Addr()
			b := hotKeySwitchBackend(t, "b", "shared").Addr()
			m := models.Slot{Id: 5, BackendAddr: a, BackendAddrGroupId: 1, DispatchEpoch: 1, DispatchSeq: 1}
			mustNoError(t, p.FillSlot(&m))
			observe := func(epoch int64) error {
				return p.switchMasterEpochs(map[int]string{1: b}, map[int]int64{1: epoch}, source)
			}
			mustNoError(t, observe(2))
			m.BackendMaster = models.MasterEvidence{Source: models.MasterSentinel, Epoch: 2}
			m.DispatchSeq, m.Locked = 2, true
			done := make(chan error, 1)
			go func() {
				if scene == "sentinel" {
					done <- observe(2)
				} else {
					done <- p.FillSlot(&m)
				}
			}()
			select {
			case <-started:
			case err := <-done:
				t.Fatalf("没有触发复核 %v", err)
			case <-time.After(2 * time.Second):
				t.Fatal("等待 INFO 超时")
			}
			if !p.mu.TryLock() {
				t.Fatal("复核时仍占用 Proxy.mu")
			}
			p.mu.Unlock()
			if !p.router.mu.TryLock() {
				t.Fatal("复核时仍占用 Router.mu")
			}
			p.router.mu.Unlock()
			wantEpoch := int64(2)
			switch scene {
			case "monitor":
				mustNoError(t, p.SetSentinels(nil))
			case "watermark":
				other := m
				other.BackendAddr, other.Locked, other.DispatchSeq = b, false, 3
				mustNoError(t, p.FillSlot(&other))
			case "tenure":
				mustNoError(t, p.FillSlot(&models.Slot{Id: 6, DispatchEpoch: 2, DispatchSeq: 1}))
			default:
				mustNoError(t, observe(3))
				wantEpoch = 3
			}
			unblock()
			err := <-done
			switch scene {
			case "sentinel":
				if err != errStaleMasterProbe {
					t.Fatalf("应丢弃旧选举的复核结果 %v", err)
				}
			case "watermark":
				mustErrorPrefix(t, err, errStaleSeqPrefix)
			case "tenure":
				mustErrorPrefix(t, err, errStaleEpochPrefix)
			default:
				mustErrorPrefix(t, err, errDispatchConflictPrefix)
			}
			if st := p.router.GetSlot(5); st.BackendAddr != b || st.BackendMaster.Epoch != wantEpoch || st.Locked || p.router.aliasRecoveries != 0 {
				t.Fatalf("过期结果污染当前路由 %+v", st)
			}
		})
	}
}

func TestMasterAliasCoreBatch(t *testing.T) {
	d := testRouter(t)
	to := hotKeySwitchBackend(t, "new", "to")
	from := hotKeySwitchBackend(t, "old", "from")
	toAlias := hotKeySwitchBackend(t, "new", "to")
	fromAlias := hotKeySwitchBackend(t, "old", "from")
	other := hotKeySwitchBackend(t, "other", "other")
	proof := models.MasterEvidence{Source: models.MasterSentinel, Epoch: 7}
	m := models.Slot{Id: 1, BackendAddrGroupId: 1, BackendAddr: to.Addr(), BackendMaster: proof,
		MigrateFromGroupId: 2, MigrateFrom: from.Addr(), MigrateMaster: proof, Locked: true, DispatchEpoch: 1, DispatchSeq: 1}
	sibling := models.Slot{Id: 2, BackendAddrGroupId: 1, BackendAddr: to.Addr(), BackendMaster: proof, DispatchEpoch: 1, DispatchSeq: 1}
	mustNoError(t, d.FillSlots([]*models.Slot{&m, &sibling}))

	// 迁入侧已证明同一进程，但迁出侧不同。不能部分改址、解除锁或推进该 slot 水位。
	m.DispatchSeq++
	m.BackendAddr, m.MigrateFrom, m.Locked = toAlias.Addr(), other.Addr(), false
	mustErrorPrefix(t, d.FillSlot(&m), errDispatchConflictPrefix)
	if st := d.GetSlot(1); !st.Locked || st.DispatchSeq != 1 || st.BackendAddr != to.Addr() || d.aliasRecoveries != 0 {
		t.Fatalf("错误地接受了单侧别名 %+v", st)
	}

	// 同组同证据下两个不同地址不能按遍历顺序择一。其他组依旧独立应用。
	unrelated := models.Slot{Id: 3, BackendAddrGroupId: 3, BackendAddr: other.Addr(), BackendMaster: proof, DispatchEpoch: 1, DispatchSeq: 2}
	m.MigrateFrom = fromAlias.Addr()
	sibling.DispatchSeq++
	sibling.BackendAddr, sibling.Locked = other.Addr(), true
	mustErrorPrefix(t, d.FillSlots([]*models.Slot{&m, &sibling, &unrelated}), errDispatchConflictPrefix)
	if d.GetSlot(3).DispatchSeq != 2 || !d.GetSlot(1).Locked || d.GetSlot(2).Locked || d.aliasRecoveries != 0 {
		t.Fatal("冲突批次误确认别名或阻塞了无关组")
	}

	// 同组的另一 slot 暂时没有回执，须改址并保留副本读保护。
	mustNoError(t, d.FillSlot(&m))
	if st := d.GetSlot(1); st.Locked || st.BackendAddr != m.BackendAddr || st.MigrateFrom != m.MigrateFrom || d.aliasRecoveries != 2 {
		t.Fatalf("未确认迁入和迁出两端 %+v", st)
	}
	if st := d.GetSlot(2); st.BackendAddr != m.BackendAddr || st.DispatchSeq != 1 || !d.HasSwitched() {
		t.Fatalf("同组其他 slot 未保留确认屏障 %+v", st)
	}
	sibling.BackendAddr, sibling.Locked = m.BackendAddr, false
	mustNoError(t, d.FillSlot(&sibling))
	mustNoError(t, d.FillSlot(&m))
	if d.HasSwitched() || d.aliasRecoveries != 2 {
		t.Fatal("逐 slot 确认或幂等重发错误")
	}
}
