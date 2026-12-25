package proxy

import (
	"testing"

	"github.com/realli07kkk/kibikv/pkg/models"
)

func TestMasterRouteNoOp(t *testing.T) {
	d := testRouter(t)
	a := hotKeySwitchBackend(t, "a", "a").Addr()
	b := hotKeySwitchBackend(t, "b", "b").Addr()
	m := &models.Slot{Id: 2, BackendAddr: a, BackendAddrGroupId: 2, DispatchEpoch: 10, DispatchSeq: 1, ReplicaGroups: [][]string{{b}}}
	mustNoError(t, d.FillSlot(m))
	check := func(name string, op func() error) {
		t.Helper()
		st, seq := d.slots[2].state.Load(), d.topoVersion.Load()
		mustNoError(t, op())
		if st != d.slots[2].state.Load() || seq != d.topoVersion.Load() || d.HasSwitched() {
			t.Errorf("%s 错误地更新了有效路由", name)
		}
	}
	check("同一主库", func() error { return d.SwitchMasters(map[int]string{2: a}) })
	m.DispatchSeq++
	check("新下发序号", func() error { return d.FillSlot(m) })
	if d.GetSlot(2).DispatchSeq != 2 {
		t.Fatal("未更新下发水位")
	}
	m.ReplicaGroups[0][0] = a
	mustErrorPrefix(t, d.FillSlot(m), errDispatchConflictPrefix)
}

func TestMasterRouteRejectRollback(t *testing.T) {
	d := testRouter(t)
	a := hotKeySwitchBackend(t, "a", "a").Addr()
	b := hotKeySwitchBackend(t, "b", "b").Addr()
	m := &models.Slot{Id: 2, BackendAddr: a, BackendAddrGroupId: 2, DispatchEpoch: 10, DispatchSeq: 1}
	mustNoError(t, d.FillSlot(m))
	mustNoError(t, d.SwitchMasters(map[int]string{2: b}))
	m.DispatchEpoch++
	mustNoError(t, d.FillSlot(m))
	if !d.HasSwitched() || d.GetSlot(2).BackendAddr != b || d.GetSlot(2).DispatchEpoch != 11 {
		t.Error("重新选主后，旧主库地址覆盖了本地记录")
	}
	m.DispatchSeq++
	m.Locked = true
	if err := d.FillSlot(m); err == nil || d.GetSlot(2).Locked {
		t.Fatal("危险操作误确认")
	}
	m.Locked = false
	m.BackendAddr = b
	mustNoError(t, d.FillSlot(m))
	if d.HasSwitched() || d.GetSlot(2).BackendAddr != b {
		t.Fatal("同主核对没有解除副本读保护")
	}
}
func TestMasterRouteEpochBothSides(t *testing.T) {
	d := testRouter(t)
	a, b, c, e := hotKeySwitchBackend(t, "a", "a").Addr(), hotKeySwitchBackend(t, "b", "b").Addr(), hotKeySwitchBackend(t, "c", "c").Addr(), hotKeySwitchBackend(t, "d", "d").Addr()
	proof := models.MasterEvidence{Source: models.MasterSentinel, Epoch: 7}
	m := &models.Slot{Id: 12, BackendAddr: a, BackendAddrGroupId: 1, BackendMaster: proof, MigrateFrom: c, MigrateFromGroupId: 2, MigrateMaster: proof, DispatchEpoch: 2, DispatchSeq: 1, Locked: true}
	other := &models.Slot{Id: 13, BackendAddr: a, BackendAddrGroupId: 1, BackendMaster: proof, DispatchEpoch: 2, DispatchSeq: 1}
	mustNoError(t, d.FillSlots([]*models.Slot{m, other}))
	mustNoError(t, d.observeMasters(map[int]string{1: b, 2: e}, map[int]int64{1: 8, 2: 9}))
	check := func() {
		t.Helper()
		st := d.GetSlot(12)
		if !st.Locked || st.BackendAddr != b || st.MigrateFrom != e || st.BackendMaster.Epoch != 8 || st.MigrateMaster.Epoch != 9 || d.GetSlot(13).BackendAddr != b || !d.HasSwitched() {
			t.Fatalf("切换或保护失效 %+v", st)
		}
	}
	check()
	// 重建后的监控也可能先返回历史主库。Sentinel 配置版本更低或同一版本报告不同地址时，都不能改变主库地址。
	mustNoError(t, d.observeMasters(map[int]string{1: a, 2: c}, map[int]int64{1: 7, 2: 9}))
	check()
	m.DispatchSeq++
	m.Locked = false
	m.BackendAddr, m.BackendMaster = b, proof.Election(8)
	if err := d.FillSlot(m); err == nil {
		t.Fatal("未校验迁出侧的 slot 锁确认")
	}
	check()
	m.MigrateFrom, m.MigrateMaster = e, proof.Election(9)
	mustNoError(t, d.FillSlot(m))
	if d.GetSlot(12).Locked || !d.HasSwitched() {
		t.Fatal("尚未确认组内另一 slot")
	}
	other.BackendMaster, other.BackendAddr = proof.Election(8), b
	other.DispatchSeq++
	mustNoError(t, d.FillSlot(other))
	if d.HasSwitched() || d.masterRoutes()[1].Since != 0 || d.masterRoutes()[2].Since != 0 {
		t.Fatalf("未收敛 %v", d.masterRoutes())
	}
	// 核对后仍拒绝迟到的原主库地址。只有更高的 Sentinel 配置版本才允许再次切换主库。
	other.DispatchSeq++
	other.BackendAddr, other.BackendMaster = a, proof
	mustNoError(t, d.FillSlot(other))
	if d.GetSlot(13).BackendAddr != b || d.masterRoutes()[1].Conflict != a {
		t.Fatal("回退到已过时的事实")
	}
	other.DispatchSeq++
	other.BackendMaster = proof.Election(10)
	mustNoError(t, d.FillSlot(other))
	if d.GetSlot(13).BackendAddr != a || d.GetSlot(12).BackendAddr != a || !d.HasSwitched() {
		t.Fatal("应同时更新组内两侧路由，保留未确认的 slot")
	}
}

func TestMasterRouteConfirmedPromotion(t *testing.T) {
	d := testRouter(t)
	a, b := hotKeySwitchBackend(t, "a", "a").Addr(), hotKeySwitchBackend(t, "b", "b").Addr()
	m := &models.Slot{Id: 3, BackendAddr: a, BackendAddrGroupId: 1, BackendMaster: models.MasterEvidence{Source: models.MasterSentinel, Epoch: 21}, DispatchEpoch: 2, DispatchSeq: 1, Locked: true}
	mustNoError(t, d.FillSlot(m))
	m.BackendMaster = m.BackendMaster.Promotion()
	m.BackendAddr, m.Locked = b, false
	m.DispatchSeq++
	mustNoError(t, d.FillSlot(m))
	mustNoError(t, d.observeMasters(map[int]string{1: a}, map[int]int64{1: 21}))
	if d.GetSlot(3).BackendAddr != b || d.HasSwitched() {
		t.Fatal("移除监控前的旧报告覆盖了已确认的升主")
	}
	mustNoError(t, d.observeMasters(map[int]string{1: a}, map[int]int64{1: 22}))
	if d.GetSlot(3).BackendAddr != a || !d.HasSwitched() {
		t.Fatal("新选举未生效")
	}
}
