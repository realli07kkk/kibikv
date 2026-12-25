package topom

import (
	"encoding/json"
	"maps"
	"slices"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/route"
	"github.com/realli07kkk/kibikv/pkg/utils/errors"
	"github.com/realli07kkk/kibikv/pkg/utils/log"
)

// 只在初始化或 topoWriteMu 独占下更换日志。写响应不明时，下一次操作先读取协调器，
// 由业务 revision + MVCC revision 拒绝可能迟到的旧请求。
func (s *Topom) loadRouteJournal() error {
	raw, err := s.store.Client().Read(models.RouteJournalPath(s.config.ProductName), false)
	if err != nil {
		return err
	}
	var j route.Journal
	if raw != nil {
		if err := json.Unmarshal(raw, &j); err != nil {
			return errors.Errorf("read route journal: %w", err)
		}
		if err := j.Validate(); err != nil {
			return err
		}
		if j.Revision == 0 {
			return errors.New("missing route journal revision")
		}
	} else {
		j.Version = 1
	}
	s.routeJournal.Store(&j)
	s.journalUncertain.Store(false)
	return nil
}

func (s *Topom) storeDispatch(d *route.Dispatch, intent bool) error {
	if s.journalUncertain.Load() {
		if err := s.loadRouteJournal(); err != nil {
			return err
		}
	}
	j := s.routeJournal.Load()
	if intent {
		d.InheritConflicts(j)
	}
	next := j.With(d)
	if err := next.Validate(); err != nil {
		return err
	}
	raw, err := json.Marshal(next)
	if err != nil {
		return err
	}
	if err := s.store.Client().Update(models.RouteJournalPath(s.config.ProductName), raw); err != nil {
		s.journalUncertain.Store(true)
		return errors.Errorf("store dispatch %s: %w", d.ID, err)
	}
	s.routeJournal.Store(next)
	return nil
}

func (p *routeDispatch) intent() *route.Dispatch {
	targets := make([]route.Target, len(p.tokens))
	for i, token := range p.tokens {
		// 在请求返回前崩溃，接管者必须按结果未知处理。
		targets[i] = route.Target{Token: token, Started: p.view.proxy[token].StartTime, State: route.Unknown}
	}
	return route.NewDispatch(p.epoch, p.seq, time.Now().Unix(), p.view.toSlotSlice(p.view.slots, nil), slices.Sorted(maps.Keys(p.view.group)), targets)
}

func (s *Topom) pendingRoutes(gid int) bool {
	if j := s.routeJournal.Load(); j != nil {
		for _, op := range j.Pending {
			if slices.Contains(op.Groups, gid) {
				return true
			}
		}
	}
	return false
}

// 只从当前已提交的稳定拓扑构造新下发。不会重演旧批次中的 slot 锁、升主或解除维护。
// 有独立状态机的操作由原状态机及人工核对负责。
func (s *Topom) reconcileRoutes() {
	if s.closedFlag.Load() || !s.topoWriteMu.TryLock() {
		return
	}
	defer s.topoWriteMu.Unlock()
	if s.journalUncertain.Load() {
		if err := s.loadRouteJournal(); err != nil {
			log.WarnErrorf(err, "reload route journal")
			return
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || len(s.pendingSlots) != 0 {
		return
	}
	if err := s.resumeMasterChanges(); err != nil {
		log.WarnErrorf(err, "resume pending group master changes")
		return
	}
	j := s.routeJournal.Load()
	if j.PendingCount() == 0 {
		return
	}
	ctx, err := s.newContext()
	if err != nil || len(ctx.proxy) == 0 || ctx.checkProxyRouting() != nil {
		return
	}
	var slots []*models.SlotMapping
	for _, op := range j.Pending {
		// 已停服的进程无法接收补发。不要让反复拨号占用拓扑写锁或把 not_sent 改成 unknown。
		// 新进程纳管、入口移除、其余入口失败或成员变化时仍按稳定拓扑重算。
		if s.waitingForStoppedProxies(ctx, op) {
			continue
		}
		for _, id := range op.Slots {
			m := ctx.slots[id]
			g := ctx.group[m.GroupId]
			if m.Action.State != models.ActionNothing || ctx.isSlotLocked(m) || g == nil || g.Promoting.State != models.ActionNothing ||
				len(g.Servers) == 0 || s.checkGroupAvailable(m.GroupId) != nil {
				continue
			}
			slots = append(slots, m)
		}
	}
	if len(slots) != 0 {
		if err := s.resyncSlotMappings(ctx, slots...); err != nil {
			log.WarnErrorf(err, "reconcile %d stable routes", len(slots))
		}
	}
}

func (s *Topom) waitingForStoppedProxies(ctx *context, op *route.Dispatch) bool {
	if len(s.stoppedProxies) == 0 || len(op.Targets) != len(ctx.proxy) {
		return false
	}
	for _, t := range op.Targets {
		p := ctx.proxy[t.Token]
		if p == nil || p.StartTime != t.Started || len(t.Conflicts) != 0 {
			return false
		}
		if t.State == route.Confirmed || t.State == route.Legacy {
			continue
		}
		if t.State != route.NotSent || p.StopDigest == "" || p.StopDigest != s.stoppedProxies[t.Token] {
			return false
		}
	}
	return true
}

// 仅阻止仍在集群中的入口报告的主库冲突。常规重同步和更高配置版本的
// Sentinel 观察使用独立的核对入口，不能被自己的保护条件挡住。
func (s *Topom) masterConflict(gid int) bool {
	j := s.routeJournal.Load()
	if j.PendingCount() == 0 {
		return false
	}
	view := s.topo.Load()
	for _, op := range j.Pending {
		if !slices.Contains(op.Groups, gid) {
			continue
		}
		for _, target := range op.Targets {
			if !slices.Contains(target.Conflicts, gid) {
				continue
			}
			if view == nil {
				return true
			}
			if view.proxy[target.Token] == nil {
				continue
			}
			for _, id := range op.Slots {
				if m := view.slots[id]; m.GroupId == gid || m.Action.TargetId == gid {
					return true
				}
			}
		}
	}
	return false
}
