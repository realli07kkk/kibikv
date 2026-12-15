package proxy

import (
	"maps"
	"slices"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/route"
	"github.com/realli07kkk/kibikv/pkg/utils/redis"
)

// MasterRoute 同时用于诊断和组级校验。Since 是首次偏离的 Unix 秒，
// 不随重复报告刷新。Dashboard 的任期仍由各槽单独校验。
type MasterRoute struct {
	Addr     string                `json:"address"`
	Evidence models.MasterEvidence `json:"evidence,omitzero"`
	Since    int64                 `json:"pending_since,omitempty"`
	Conflict string                `json:"conflicting_address,omitempty"`
}

func (d *Router) masterRoutes() map[int]MasterRoute {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return maps.Clone(d.masters)
}

func (d *Router) SwitchMasters(masters map[int]string) error {
	return d.observeMasters(masters, nil)
}

func (d *Router) observeMasters(masters map[int]string, epochs map[int]int64) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return ErrClosedRouter
	}
	if len(masters) == 0 {
		// 保留显式空调用刷新 SLOTSMAPPING 缓存的旧约定。
		d.bumpTopoVersion()
		return nil
	}
	cache := &redis.InfoCache{AuthIdentity: d.config.BackendAuthIdentity(), Timeout: 100 * time.Millisecond}
	current := make(map[int]string)
	for i := range d.slots {
		st := d.slots[i].state.Load()
		if st.backendBC != nil && masters[st.backendID] != "" {
			current[st.backendID] = st.backendBC.Addr()
		}
		if st.migrateBC != nil && masters[st.migrateID] != "" {
			current[st.migrateID] = st.migrateBC.Addr()
		}
	}
	changes := make(map[int]string)
	for gid, prev := range current {
		addr := masters[gid]
		state := d.masters[gid]
		epoch, ok := epochs[gid]
		if ok {
			next := state.Evidence.Election(epoch)
			if !next.Supersedes(state.Evidence) {
				// 同代同址重放也不解除尚未获 Dashboard 确认的副本读保护。
				continue
			}
			state.Evidence = next
		} else if state.Evidence.Source != "" {
			// 已经有带代际的事实时，旧版无代际通知不能覆盖它。
			continue
		}
		if addr != prev {
			if id := cache.GetRunId(addr); id != "" && id == cache.GetRunId(prev) {
				addr = prev
			}
		}
		if addr != prev {
			state.Since = time.Now().Unix()
			state.Conflict = ""
			changes[gid] = addr
		}
		if gid > 0 && (ok || addr != prev) {
			state.Addr = addr
			d.masters[gid] = state
		}
	}
	if len(changes) == 0 {
		return nil
	}
	defer d.pruneUserBackendPools()
	batch := d.hotKeyCacheBeginSlotsBatch()
	defer d.hotKeyCacheEndSlotsBatch(batch)
	d.finishMasterUpdate(changes)
	return nil
}

type slotMaster struct {
	gid   int
	addr  string
	proof models.MasterEvidence
}

func (d *Router) applyDashboardSlot(m *models.Slot, method forwardMethod, updated map[int]string) error {
	slot := &d.slots[m.Id]
	old := slot.state.Load()
	targets := [2]slotMaster{{m.BackendAddrGroupId, m.BackendAddr, m.BackendMaster}, {m.MigrateFromGroupId, m.MigrateFrom, m.MigrateMaster}}
	// 迁槽可能同时更换两个主库。两端全部核对后，才可改变任一端的事实或解除锁。
	if old.switched && (old.backendID != m.BackendAddrGroupId || old.migrateID != m.MigrateFromGroupId) {
		return dispatchConflictError("slot %d has unconfirmed master change", m.Id)
	}
	for _, x := range targets {
		if !x.proof.Valid() || x.proof.Source != "" && (x.addr == "" || x.gid <= 0) {
			return dispatchConflictError("invalid master evidence for group %d", x.gid)
		}
		if x.addr == "" || x.gid <= 0 {
			continue
		}
		state, ok := d.masters[x.gid]
		if !ok || x.proof.Supersedes(state.Evidence) || x.addr == state.Addr && (x.proof == state.Evidence || x.proof.Source == "") {
			continue
		}
		state.Conflict = x.addr
		if state.Since == 0 {
			state.Since = time.Now().Unix()
		}
		d.masters[x.gid] = state
		// 普通重发只推进发送水位。锁槽、迁槽及重新分配要求确切应答，不能假报成功。
		if !old.locked && !m.Locked && old.migrateBC == nil && m.MigrateFrom == "" &&
			old.backendID == x.gid && old.backendBC.Addr() == state.Addr && old.method.GetId() == m.ForwardMethod {
			return nil
		}
		return dispatchConflictError("slot %d conflicts with group %d master %s", m.Id, x.gid, state.Addr)
	}
	for _, x := range targets {
		if x.addr == "" || x.gid <= 0 {
			continue
		}
		if route, ok := d.masters[x.gid]; ok && route.Addr == x.addr && route.Since != 0 {
			updated[x.gid] = x.addr
		}
		if x.proof.Source == "" {
			continue
		}
		if state := d.masters[x.gid]; x.proof.Supersedes(state.Evidence) {
			d.masters[x.gid] = MasterRoute{Addr: x.addr, Evidence: x.proof}
			updated[x.gid] = x.addr
		}
	}
	switch {
	// 未带版本的本地/旧版手工重刷仍是显式排空和清缓存屏障。
	case m.DispatchEpoch == 0 && m.DispatchSeq == 0, !old.sameRoute(m, d.config.BackendPrimaryOnly):
		d.fillSlot(m, false, method)
	case old.switched:
		// 同址确认只恢复副本读资格。没有替换槽内连接，保留新主上的会话。
		next := *old
		next.switched = false
		slot.state.Store(&next)
		d.bumpTopoVersion()
	}
	return nil
}

// 仅对实际变化的地址触发排空。部分批次携带更高代际时，把同组其他槽标为
// 等待核对，保持原来的锁、转发方式及 Dashboard 水位，直到收到各自的确认。
func (d *Router) finishMasterUpdate(updated map[int]string) {
	if len(d.masters) == 0 && len(updated) == 0 {
		return
	}
	active := make(map[int]bool)
	pending := make(map[int]bool)
	for i := range d.slots {
		st := d.slots[i].state.Load()
		to, from := updated[st.backendID], updated[st.migrateID]
		moveTo := st.backendBC != nil && to != "" && to != st.backendBC.Addr()
		moveFrom := st.migrateBC != nil && from != "" && from != st.migrateBC.Addr()
		if moveTo || moveFrom {
			m := d.slots[i].snapshot()
			if moveTo {
				m.BackendAddr = to
			}
			if moveFrom {
				m.MigrateFrom = from
			}
			d.fillSlot(m, true, nil)
			st = d.slots[i].state.Load()
		}
		for _, gid := range [...]int{st.backendID, st.migrateID} {
			if gid > 0 {
				active[gid] = true
				if st.switched {
					pending[gid] = true
				}
			}
		}
	}
	for gid, state := range d.masters {
		if !active[gid] {
			delete(d.masters, gid)
			continue
		}
		if pending[gid] && state.Since == 0 {
			state.Since = time.Now().Unix()
		}
		if !pending[gid] && updated[gid] != "" {
			state.Since, state.Conflict = 0, ""
		}
		if !pending[gid] && state.Since != 0 && state.Conflict == "" {
			state.Since = 0
		}
		if !pending[gid] && state.Evidence.Source == "" {
			delete(d.masters, gid)
			continue
		}
		d.masters[gid] = state
	}
}

func (st *slotState) sameRoute(m *models.Slot, primaryOnly bool) bool {
	if st.locked != m.Locked || st.backendID != m.BackendAddrGroupId || st.backendBC.Addr() != m.BackendAddr ||
		st.migrateID != m.MigrateFromGroupId || st.migrateBC.Addr() != m.MigrateFrom || st.method.GetId() != m.ForwardMethod {
		return false
	}
	if primaryOnly {
		return true
	}
	i := 0
	for _, group := range m.ReplicaGroups {
		if len(group) == 0 {
			continue
		}
		if i >= len(st.replicaGroups) || len(st.replicaGroups[i]) != len(group) {
			return false
		}
		for j, addr := range group {
			if st.replicaGroups[i][j].Addr() != addr {
				return false
			}
		}
		i++
	}
	return i == len(st.replicaGroups)
}

// 核对这个批次的全部实际槽。FillSlots 与读回之间若有更高版本抢先提交，不能替它确认。
func (d *Router) routeReceipt(requested []*models.Slot) (*route.Receipt, error) {
	d.mu.RLock()
	if d.closed {
		d.mu.RUnlock()
		return nil, ErrClosedRouter
	}
	reply := &route.Receipt{Epoch: requested[0].DispatchEpoch, Seq: requested[0].DispatchSeq, PrimaryOnly: d.config.BackendPrimaryOnly}
	pending := make(map[int]struct{})
	effective := make([]*models.Slot, len(requested))
	for i, m := range requested {
		slot := &d.slots[m.Id]
		if slot.lastEpoch != reply.Epoch || slot.lastSeq != reply.Seq {
			d.mu.RUnlock()
			return nil, dispatchConflictError("slot %d changed before receipt", m.Id)
		}
		effective[i] = slot.snapshot()
		st := slot.state.Load()
		for _, gid := range [...]int{st.backendID, st.migrateID} {
			if gid > 0 && (st.switched || d.masters[gid].Since != 0) {
				pending[gid] = struct{}{}
			}
		}
	}
	d.mu.RUnlock()
	reply.Pending = slices.Sorted(maps.Keys(pending))
	reply.Digest = route.Digest(effective, reply.PrimaryOnly)
	reply.SetUnaffected(effective)
	return reply, nil
}
