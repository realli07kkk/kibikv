package proxy

import (
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/route"
	"github.com/realli07kkk/kibikv/pkg/utils/redis"
)

// MasterRoute 同时用于诊断和组级校验。Since 是首次偏离的 Unix 秒，
// 不随重复报告刷新。Core 的选主版本仍由各 slot 单独校验。
type MasterRoute struct {
	Addr         string                `json:"address"`
	Evidence     models.MasterEvidence `json:"evidence,omitzero"`
	Since        int64                 `json:"pending_since,omitempty"`
	Conflict     string                `json:"conflicting_address,omitempty"`
	PendingEpoch int64                 `json:"pending_sentinel_epoch,omitempty"`
}

func (d *Router) masterRoutes() map[int]MasterRoute {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return maps.Clone(d.masters)
}

func (d *Router) SwitchMasters(masters map[int]string) error {
	return d.observeMasters(masters, nil)
}

// 每个绑定都取不可变快照，同时检查实际路由和发往同一地址的最近一次下发记录。
// A→B→A 会替换 state，仅推进版本会替换 lastDispatch。
type masterBinding struct {
	state    *slotState
	dispatch *models.Slot
}

type masterView struct {
	route    MasterRoute
	alias    aliasCheck
	addr     string
	bindings []masterBinding
}

type masterPlan struct {
	previous  map[int]*masterView
	addresses []string
	ids       map[string]string
}

func (d *Router) masterViews(masters map[int]string) map[int]*masterView {
	groups := make(map[int]*masterView)
	for i := range d.slots {
		slot := &d.slots[i]
		st := slot.state.Load()
		add := func(gid int, bc *sharedBackendConn) {
			if bc == nil || masters[gid] == "" {
				return
			}
			g := groups[gid]
			if g == nil {
				g = &masterView{route: d.masters[gid], alias: d.aliasChecks[gid]}
				groups[gid] = g
			}
			g.addr = bc.Addr()
			g.bindings = append(g.bindings, masterBinding{st, slot.lastDispatch})
		}
		add(st.backendID, st.backendBC)
		add(st.migrateID, st.migrateBC)
	}
	return groups
}

func (v *masterView) next(epoch int64, observed bool) (models.MasterEvidence, bool) {
	old := v.route.Evidence
	if !observed {
		return old, old.Source == ""
	}
	next := old.Election(epoch)
	return next, next.Supersedes(old)
}

// 仅当 Sentinel 在同一配置版本下再次报告同一地址时，才重试尚未完成的身份核对。
// 同一配置版本报告不同地址时，不将其视为新的选举结果。
func (d *Router) planMasters(masters map[int]string, epochs map[int]int64) *masterPlan {
	p := &masterPlan{previous: d.masterViews(masters)}
	for gid, v := range p.previous {
		epoch, ok := epochs[gid]
		if v.retryAlias(masters[gid], epoch, ok) {
			p.addresses = append(p.addresses, v.addr, v.alias.previous)
		} else if _, apply := v.next(epoch, ok); apply && masters[gid] != v.addr {
			p.addresses = append(p.addresses, masters[gid], v.addr)
		}
	}
	return p
}

// 调用方持有 Router.mu，来自 Proxy 的调用还持有外层锁。探测期间释放两者，
// 返回前依照 Proxy → Router 的顺序恢复，随后才能核对监控和各组的快照。
func (p *masterPlan) resolve(d *Router, outer sync.Locker, source *redis.Sentinel) {
	auth := d.config.BackendAuthIdentity()
	d.mu.Unlock()
	defer d.mu.Lock()
	if outer != nil {
		outer.Unlock()
		defer outer.Lock()
	}
	p.ids = d.masterProbe.Resolve(source, auth, p.addresses)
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
	p := d.planMasters(masters, epochs)
	if len(p.addresses) > 0 {
		p.resolve(d, nil, nil)
		if d.closed || d.backendCtx.Err() != nil {
			return ErrClosedRouter
		}
	}
	return d.commitMasters(p, masters, epochs)
}

// 调用方持有写锁。组内任一侧发生变化时整组放弃，未变的组仍可生效。
func (p *masterPlan) recheck(d *Router, masters map[int]string) error {
	var err error
	if len(p.addresses) > 0 {
		current := d.masterViews(masters)
		for gid, prev := range p.previous {
			now := current[gid]
			if now == nil || prev.route != now.route || prev.alias != now.alias || !slices.Equal(prev.bindings, now.bindings) {
				delete(p.previous, gid)
				err = errStaleMasterProbe
			}
		}
		if len(p.previous) != len(current) {
			err = errStaleMasterProbe
		}
		if err != nil {
			d.masterProbe.Discard()
		}
	}
	return err
}

// previous 只留下通过复核的组，供 Proxy 同步监控视图。
func (d *Router) commitMasters(p *masterPlan, masters map[int]string, epochs map[int]int64) error {
	if d.transfer != "" {
		return errRouteConflict
	}
	if d.move != nil {
		if masters[d.move.permit.TargetGroup] != "" || masters[d.move.permit.SourceGroup] != "" {
			return errRouteConflict
		}
	}
	err := p.recheck(d, masters)
	changes := make(map[int]string)
	for gid, v := range p.previous {
		addr := masters[gid]
		state := v.route
		epoch, observed := epochs[gid]
		if v.retryAlias(addr, epoch, observed) {
			switch compareIdentity(p.ids, addr, v.alias.previous) {
			case identityUnresolved:
				check := v.alias
				check.retries++
				d.aliasChecks[gid] = check
			case identityDifferent:
				delete(d.aliasChecks, gid)
			case identitySame:
				d.confirmAlias(gid, v.alias.previous)
				changes[gid] = v.alias.previous
			}
			continue
		}
		next, apply := v.next(epoch, observed)
		if !apply {
			continue
		}
		state.Evidence = next
		delete(d.aliasChecks, gid)
		if addr != v.addr {
			switch compareIdentity(p.ids, addr, v.addr) {
			case identitySame:
				addr = v.addr
			case identityUnresolved:
				// 先保留可用的选举结果。超时或未执行探测都不能证明两个地址指向不同主库进程。
				if observed && gid > 0 {
					d.aliasChecks[gid] = aliasCheck{previous: v.addr}
				}
			}
		}
		if addr != v.addr {
			state.Since = time.Now().Unix()
			state.Conflict = ""
			changes[gid] = addr
		}
		if gid > 0 && (observed || addr != v.addr) {
			state.Addr = addr
			d.masters[gid] = state
		}
	}
	if len(changes) > 0 {
		defer d.pruneUserBackendPools()
		batch := d.hotKeyCacheBeginSlotsBatch()
		defer d.hotKeyCacheEndSlotsBatch(batch)
		d.finishMasterUpdate(changes)
	}
	return err
}

type slotMaster struct {
	gid   int
	addr  string
	proof models.MasterEvidence
}

func slotMasters(m *models.Slot) [2]slotMaster {
	return [2]slotMaster{{m.BackendAddrGroupId, m.BackendAddr, m.BackendMaster}, {m.MigrateFromGroupId, m.MigrateFrom, m.MigrateMaster}}
}

func (d *Router) applyCoreSlot(m *models.Slot, method forwardMethod, updated map[int]string, aliases map[int]slotMaster) error {
	slot := &d.slots[m.Id]
	old := slot.state.Load()
	targets := slotMasters(m)
	// slot 迁移可能同时更换两个主库。两端全部核对后，才可改变任一端的事实或解除锁。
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
		if !ok || x.proof.Supersedes(state.Evidence) || x.addr == state.Addr && (x.proof == state.Evidence || x.proof.Source == "") ||
			x.proof == state.Evidence && aliases[x.gid] == x {
			continue
		}
		state.Conflict = x.addr
		if state.Since == 0 {
			state.Since = time.Now().Unix()
		}
		d.masters[x.gid] = state
		// 普通重发只推进发送水位。锁定 slot、迁移 slot 及重新分配要求确切应答，不能假报成功。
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
		if state := d.masters[x.gid]; aliases[x.gid] == x && x.proof == state.Evidence && x.addr != state.Addr {
			d.confirmAlias(x.gid, x.addr)
			updated[x.gid] = x.addr
		}
		// Core 已认可当前地址或提供了更新的证据，不再按旧别名回切。
		delete(d.aliasChecks, x.gid)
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
		// 确认同一地址时只恢复副本读资格。未替换 slot 内的连接，保留新主库上的会话。
		next := *old
		next.switched = false
		slot.state.Store(&next)
		d.bumpTopoVersion()
	}
	return nil
}

// 仅对实际变化的地址触发排空。部分批次携带更高配置版本时，把同组其他 slot 标为
// 等待核对，保持原来的锁、转发方式及 Core 水位，直到收到各自的确认。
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
			delete(d.aliasChecks, gid)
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

// 核对这个批次的全部实际 slot。FillSlots 与读回之间若有更高版本抢先提交，不能替它确认。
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
