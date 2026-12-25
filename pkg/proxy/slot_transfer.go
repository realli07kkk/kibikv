package proxy

import (
	"context"
	"reflect"
	"slices"
	"sync/atomic"
	"time"

	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/utils/redis"
)

// ApplySlotMove 复用准入的请求摘要和逐次随机质询。每个回执只适用于一个入口和一个阶段。
func (c *ApiClient) ApplySlotMove(ctx context.Context, a models.Admission, q models.SlotMovePermit, key consoleauth.Key) error {
	_, err := c.controlRequest(ctx, controlMessage{Admission: a, Move: &q}, key)
	return err
}

// g.mu 串行化入口变更。复制期间沿用稳定路由，所有命令仍走原处理链。
// 冻结以后只允许同一操作安装已锁定目标，收到归属提交证明才开放请求。
func (p *Proxy) applySlotMove(parent context.Context, t models.Term, q models.SlotMovePermit) error {
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	g, d := p.control, p.router
	reader, ok := g.reader.(models.SlotMoveReader)
	if !ok || !p.IsOnline() {
		return errRouteConflict
	}
	m, err := reader.ReadSlotMove(ctx, t, q)
	if err != nil {
		return err
	}
	if m == nil || m.ID != q.ID || m.Phase != q.Phase || m.Term != t || m.Slot < 0 || m.Slot >= MaxSlotNum || m.Databases != int(p.config.BackendNumberDatabases) || m.From == m.To || m.From < 1 || m.To < 1 {
		return errRouteConflict
	}
	i := slices.IndexFunc(m.Entries, func(e models.SlotMoveEntry) bool { return e.Token == p.model.Token })
	if i < 0 {
		return errRouteConflict
	}
	e := m.Entries[i]
	if e.Boot != p.model.StartTime || e.Address != p.model.AdminAddr || len(e.Before) != 64 || len(e.After) != 64 || e.Route.Id != m.Slot || e.Route.ForwardMethod != m.Method ||
		e.Route.BackendAddrGroupId != m.To || e.Route.BackendAddr != m.Target.Address || e.Route.BackendMaster != m.TargetMaster || e.Route.Locked || e.Route.MigrateFrom != "" || e.Route.MigrateFromGroupId != 0 {
		return errRouteConflict
	}
	s := &d.slots[m.Slot]
	if q.Phase == models.MovePublish {
		// 可能要等待目标建立连接。阻塞结束后再读原管理锁，最终检查不能放到解锁之后。
		target, err := redis.NewPinnedClient(ctx, m.Target.Address, p.config.BackendAuthIdentity(), time.Second)
		if err != nil {
			return errRouteConflict
		}
		defer target.Close()
		current := func() bool {
			info, err := target.Info()
			return err == nil && info["run_id"] == m.Target.BootID && info["role"] == "master" && info["kibikv_control_protocol"] == "1" && ctx.Err() == nil
		}
		if !current() {
			return errRouteConflict
		}
		final, err := reader.ReadSlotMove(ctx, t, q)
		if err != nil || !reflect.DeepEqual(final, m) || !current() {
			return errRouteConflict
		}
		return p.installSlotMove(t, q, m, e, s)
	}
	if err = p.installSlotMove(t, q, m, e, s); err != nil {
		return err
	}
	if q.Phase == models.MoveFreeze {
		if err = waitForSlotDrain(ctx, []*Slot{s}, d.scripts); err != nil {
			return err
		}
	}
	_, err = reader.ReadSlotMove(ctx, t, q)
	return err
}

func (p *Proxy) installSlotMove(t models.Term, q models.SlotMovePermit, m *models.SlotMove, e models.SlotMoveEntry, s *Slot) error {
	d, g := p.router, p.control
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed || !d.online || d.move != nil || d.transfer != "" && d.transfer != m.ID || s.state.Load().switched || d.proxyMaxEpoch > t.Epoch {
		return errRouteConflict
	}
	for gid, addr := range map[int]string{m.From: m.Source.Address, m.To: m.Target.Address} {
		state, ok := d.masters[gid]
		if ok && (state.Addr != addr || state.Conflict != "" || state.PendingEpoch > state.Evidence.Epoch) {
			return errRouteConflict
		}
	}
	if target, ok := d.masters[m.To]; ok && target.Evidence != m.TargetMaster {
		return errRouteConflict
	}
	cur := s.snapshot()
	if cur.MigrateFrom != "" || cur.ForwardMethod != m.Method {
		return errRouteConflict
	}
	if q.Phase == models.MovePublish && d.transfer == "" {
		if g.applied == e.After && cur.DispatchEpoch == t.Epoch && cur.DispatchSeq == q.Revision && cur.BackendAddr == m.Target.Address && cur.BackendAddrGroupId == m.To && !cur.Locked {
			return nil
		}
		return errRouteConflict
	}
	if g.applied != e.Before {
		return errRouteConflict
	}
	if q.Phase == models.MoveCopy || q.Phase == models.MoveFreeze {
		if cur.BackendAddr != m.Source.Address || cur.BackendAddrGroupId != m.From || cur.BackendMaster != m.SourceMaster || cur.Locked != (d.transfer == m.ID) {
			return errRouteConflict
		}
		if d.transfer == "" && len(g.frozen) != 0 {
			return errRouteConflict
		}
		if q.Phase == models.MoveCopy {
			if cur.Locked {
				return errRouteConflict
			}
			return nil
		}
		if d.scripts == nil {
			return errRouteConflict
		}
		for i := range d.slots {
			gid := d.slots[i].state.Load().backendID
			if gid == m.From || gid == m.To {
				d.scripts[i].blocked.Store(true)
			}
		}
		d.transfer = m.ID
		g.frozen = map[int]string{m.From: m.ID, m.To: m.ID}
		s.publishBlocked()
		d.bumpTopoVersion()
		return nil
	}
	if d.transfer != m.ID || g.frozen[m.From] != m.ID || g.frozen[m.To] != m.ID || !cur.Locked || s.inflightTotal() != 0 {
		return errRouteConflict
	}
	desired := e.Route
	desired.DispatchEpoch, desired.DispatchSeq = t.Epoch, q.Revision
	switch q.Phase {
	case models.MoveStage:
		desired.Locked = true
		if cur.DispatchEpoch == t.Epoch && cur.DispatchSeq == q.Revision && cur.BackendAddr == desired.BackendAddr && cur.BackendAddrGroupId == m.To {
			return nil
		}
		if cur.BackendAddr != m.Source.Address || cur.BackendAddrGroupId != m.From || cur.BackendMaster != m.SourceMaster {
			return errRouteConflict
		}
		if apply, err := d.checkDispatchSeq(&desired); err != nil || !apply {
			return errRouteConflict
		}
		if d.masters == nil {
			d.masters = make(map[int]MasterRoute)
		}
		d.masters[m.To] = MasterRoute{Addr: m.Target.Address, Evidence: m.TargetMaster}
		d.fillSlot(&desired, false, s.state.Load().method)
		d.recordDispatch(&desired)
		d.pruneUserBackendPools()
	case models.MovePublish:
		if cur.BackendAddr != m.Target.Address || cur.BackendAddrGroupId != m.To || cur.BackendMaster != m.TargetMaster || cur.DispatchEpoch != t.Epoch || cur.DispatchSeq >= q.Revision {
			return errRouteConflict
		}
		next := *s.state.Load()
		next.locked = false
		d.recordDispatch(&desired)
		d.bumpTopoVersion()
		d.transfer = ""
		g.frozen = nil
		g.applied = e.After
		s.unblock(&next)
		for i := range d.scripts {
			d.scripts[i].blocked.Store(false)
		}
	default:
		return errRouteConflict
	}
	return nil
}

// 脚本和函数可在执行时计算键名。只看声明键无法阻止从同一主库的另一 slot
// 改写冻结数据。登记和解除均以实际入队、收到后端回复或失败为界。
type slotScripts struct {
	blocked  atomic.Bool
	inflight atomic.Int64
}

func (d *Router) beginScript(id int, r *Request) bool {
	if d.scripts == nil {
		return true
	}
	s := &d.scripts[id]
	s.inflight.Add(1)
	if s.blocked.Load() {
		s.inflight.Add(-1)
		return false
	}
	r.script = s
	return true
}
func (r *Request) finishScript() {
	if s := r.script; s != nil {
		r.script = nil
		s.inflight.Add(-1)
	}
}
func scriptsDrained(scripts *[MaxSlotNum]slotScripts) bool {
	if scripts != nil {
		for i := range scripts {
			s := &scripts[i]
			if s.blocked.Load() && s.inflight.Load() != 0 {
				return false
			}
		}
	}
	return true
}
