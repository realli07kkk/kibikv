package proxy

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
)

var errDrainPending = errors.New("drain_pending")
var errRouteConflict = errors.New("route permit conflicts with installed topology")

// 不持有 Proxy、Router、slot 锁等待网络或旧引用。g.mu 串行化管理动作和选主版本更新。
// 超时保留锁和全部引用，后续相同操作继续观察真实计数。
func waitDrained(ctx context.Context, slots []*Slot) error { return waitForSlotDrain(ctx, slots, nil) }
func waitForSlotDrain(ctx context.Context, slots []*Slot, scripts *[MaxSlotNum]slotScripts) error {
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		if ctx.Err() != nil {
			return errDrainPending
		}
		if scriptsDrained(scripts) && !slices.ContainsFunc(slots, func(s *Slot) bool { return s.inflightTotal() != 0 }) {
			return nil
		}
		select {
		case <-ctx.Done():
			return errDrainPending
		case <-tick.C:
		}
	}
}

func (p *Proxy) applyPermit(ctx context.Context, t models.Term, q models.RoutePermit) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	g := p.control
	if p.router.transfer != "" {
		return errRouteConflict
	}
	authority, ok := g.reader.(models.PermitReader)
	if !ok || !p.IsOnline() {
		return errRouteConflict
	}
	f, err := authority.ReadFailover(ctx, t, q)
	if err != nil {
		return err
	}
	if f == nil || !f.Allows(q.Action) || f.ClusterIdentity != t.ClusterIdentity || f.OperationID != q.Operation || f.Revision != q.Revision || f.Group <= 0 || len(f.Slots) == 0 {
		return errRouteConflict
	}
	if !slices.ContainsFunc(f.Entries, func(e models.FailoverEntry) bool {
		return e.Stopped == "" && e.Token == p.model.Token && e.Boot == p.model.StartTime && e.Epoch > 0 && e.Digest != ""
	}) {
		return errRouteConflict
	}
	if g.frozen == nil {
		g.frozen = map[int]string{}
	}
	if other := g.frozen[f.Group]; other != "" && other != q.Operation {
		return errRouteConflict
	}
	targets, err := p.routeTargets(f, q.Action, t.Epoch)
	if err != nil {
		return err
	}
	var slots []*Slot
	for _, m := range targets {
		slots = append(slots, &p.router.slots[m.Id])
	}
	if q.Action == models.RouteFreeze {
		g.frozen[f.Group] = q.Operation
		d := p.router
		d.mu.Lock()
		for _, s := range slots {
			s.publishBlocked()
		}
		d.bumpTopoVersion()
		d.mu.Unlock()
		if err := waitDrained(ctx, slots); err != nil {
			return err
		}
	} else {
		if q.Action == models.RouteRelease && g.frozen[f.Group] == "" {
			// 上次已解锁但回执丢失。只有全量路由和发布版本完全匹配才返回成功。
			for _, s := range p.Slots() {
				if s.BackendAddrGroupId == f.Group && (s.Locked || s.DispatchSeq != q.Revision || s.BackendAddr != f.Candidate.Address) {
					return errRouteConflict
				}
			}
			return nil
		}
		if g.frozen[f.Group] != q.Operation {
			return errRouteConflict
		}
		if err := waitDrained(ctx, slots); err != nil {
			return err
		}
		if _, err := authority.ReadFailover(ctx, t, q); err != nil {
			return err
		}
		if err := p.FillSlots(targets); err != nil {
			return err
		}
		current := p.Slots()
		for _, m := range targets {
			actual := current[m.Id]
			if actual.Locked != m.Locked || actual.BackendAddr != m.BackendAddr || actual.BackendMaster != m.BackendMaster || actual.DispatchEpoch != t.Epoch || actual.DispatchSeq != q.Revision {
				return errRouteConflict
			}
		}
		if q.Action == models.RouteRelease {
			delete(g.frozen, f.Group)
			g.applied = ""
		}
	}
	_, err = authority.ReadFailover(ctx, t, q)
	return err
}

func (p *Proxy) routeTargets(f *models.Failover, action string, epoch int64) ([]*models.Slot, error) {
	if p.router.masterRoutes()[f.Group].PendingEpoch != 0 {
		return nil, errRouteConflict
	}
	current := p.Slots()
	var out []*models.Slot
	for i, m := range current {
		if m.MigrateFromGroupId == f.Group {
			return nil, errRouteConflict
		}
		if m.BackendAddrGroupId != f.Group {
			continue
		}
		if len(out) >= len(f.Slots) || f.Slots[len(out)] != i || m.MigrateFrom != "" || m.DispatchEpoch > epoch {
			return nil, errRouteConflict
		}
		old := m.BackendAddr == f.Source.Address && m.BackendMaster == f.Master
		promoted := m.BackendAddr == f.Candidate.Address && m.BackendMaster == f.Master.Promotion()
		if !old && !promoted {
			return nil, errRouteConflict
		}
		switch action {
		case models.RouteStage:
			if !m.Locked {
				return nil, errRouteConflict
			}
		case models.RouteRelease:
			if !promoted || !m.Locked && m.DispatchSeq != f.Revision {
				return nil, errRouteConflict
			}
		case models.RouteFreeze:
			if promoted && f.Phase != models.RoleConfirmed && f.Phase != models.RouteConfirmed && f.Phase != models.Completed {
				return nil, errRouteConflict
			}
		default:
			return nil, errRouteConflict
		}
		m.Locked = action != models.RouteRelease
		m.BackendAddr, m.BackendMaster = f.Candidate.Address, f.Master.Promotion()
		m.ReplicaGroups = nil
		m.DispatchEpoch, m.DispatchSeq = epoch, f.Revision
		out = append(out, m)
	}
	if len(out) != len(f.Slots) {
		return nil, errRouteConflict
	}
	return out, nil
}
