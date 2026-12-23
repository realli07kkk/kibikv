package topom

import (
	stdcontext "context"
	"maps"
	"net"
	"reflect"
	"slices"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/route"
	"github.com/realli07kkk/kibikv/pkg/utils/errors"
	"github.com/realli07kkk/kibikv/pkg/utils/log"
)

// withGroup 只构建下发视图，不把尚未获全体确认的升主或解除维护写回共享缓存。
func (ctx *context) withGroup(g *models.Group) *context {
	v := &context{group: maps.Clone(ctx.group), slots: ctx.slots, proxy: ctx.proxy, method: ctx.method, confirmedMasterGroup: ctx.confirmedMasterGroup}
	v.group[g.Id] = g
	v.stopped = ctx.stopped
	v.hosts.m = make(map[string]net.IP)
	return v
}

// 路由写仍持有 topoWriteMu。独立的输入副本允许普通状态锁在 DNS 和 HTTP 期间释放。
type routeDispatch struct {
	view       *context
	base       *topoSnapshot
	tokens     []string
	epoch, seq int64
}

func (s *Topom) planDispatch(ctx *context, slots []*models.SlotMapping) *routeDispatch {
	v := &context{method: ctx.method, confirmedMasterGroup: ctx.confirmedMasterGroup, group: make(map[int]*models.Group), proxy: make(map[string]*models.Proxy)}
	v.hosts.m = make(map[string]net.IP)
	v.stopped = ctx.stopped
	for _, m := range slots {
		v.slots = append(v.slots, cloneSlotMapping(m))
		for _, gid := range [...]int{m.GroupId, m.Action.TargetId} {
			if g := ctx.group[gid]; g != nil && v.group[gid] == nil {
				v.group[gid] = cloneGroup(g)
			}
		}
	}
	for token, p := range ctx.proxy {
		v.proxy[token] = cloneProxy(p)
	}
	epoch, seq := s.nextDispatchVersion()
	return &routeDispatch{view: v, base: s.topo.Load(), tokens: slices.Sorted(maps.Keys(v.proxy)), epoch: epoch, seq: seq}
}

func (p *routeDispatch) current(cur *topoSnapshot) bool {
	if cur == p.base {
		return true
	}
	if cur == nil || p.base == nil || !reflect.DeepEqual(cur.proxy, p.base.proxy) || cur.forwardMethod != p.base.forwardMethod {
		return false
	}
	for _, m := range p.view.slots {
		if cur.slots[m.Id] != p.base.slots[m.Id] {
			return false
		}
	}
	for gid := range p.view.group {
		if cur.groupVersion[gid] != p.base.groupVersion[gid] || !reflect.DeepEqual(cur.group[gid], p.base.group[gid]) {
			return false
		}
	}
	return true
}

func (s *Topom) confirmOwnership() error {
	return s.confirmOwnershipContext(stdcontext.Background())
}

func (s *Topom) confirmOwnershipContext(ctx stdcontext.Context) (result error) {
	if s.closedFlag.Load() {
		return ErrClosedTopom
	}
	revision := s.lockRevision.Load()
	if revision <= 0 {
		return ErrNotOnline
	}
	if s.otel.MetricsEnabled() {
		defer func() {
			if revision != s.lockRevision.Load() {
				return
			}
			if result != nil {
				s.observations.lockCheckFailures.Add(1)
				s.observations.lockConfirmed.Store(0)
			} else {
				s.observations.lockConfirmed.Store(1)
			}
		}()
	}
	info, err := s.store.ShowLockContext(ctx)
	if err != nil {
		return err
	}
	if info == nil {
		return models.ErrLockGone
	}
	if info.CreateRevision != revision || info.Topom == nil || info.Topom.OwnerID != s.model.OwnerID || info.Lease != 0 || revision != s.lockRevision.Load() || s.closedFlag.Load() {
		return models.ErrLockOwnershipChanged
	}
	return nil
}

// 仅在持有 mu 时登记，Close 发布 closed 后不再接收新下发。
// 关闭流程等待在途下发归还状态锁，再释放协调器所有权。
func (s *Topom) sendDispatch(p *routeDispatch, allowPending bool) error {
	for gid := range p.view.group {
		s.groupOps[gid].publishing = true
	}
	s.bg.Add(1)
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		for gid := range p.view.group {
			s.groupOps[gid].publishing = false
		}
		s.bg.Done()
	}()

	if err := s.confirmOwnership(); err != nil {
		return err
	}
	intent := p.intent()
	if err := s.storeDispatch(intent, true); err != nil {
		return err
	}
	result := *intent
	result.Targets = slices.Clone(intent.Targets)
	for i := range result.Targets {
		result.Targets[i].State = route.NotSent
	}

	const budget = 5 * time.Second
	deadline := time.Now().Add(budget)
	ctx, cancel := stdcontext.WithDeadline(stdcontext.Background(), deadline)
	defer cancel()
	failed := proxyFanoutWithin(p.tokens, deadline, budget, func(token string, _ time.Duration) bool {
		if p.view.stopped[token] {
			// 保持 not_sent，不能把退出回执当成路由确认。冲突仍须实际下发解除。
			i, _ := slices.BinarySearch(p.tokens, token)
			return len(result.Targets[i].Conflicts) == 0
		}
		proxy := p.view.proxy[token]
		slots, err := p.view.toSlotSliceWithin(ctx, p.view.slots, proxy)
		if err != nil {
			return false
		}
		stampDispatchVersion(slots, p.epoch, p.seq)
		timeout := time.Until(deadline)
		if timeout <= 0 || s.closedFlag.Load() {
			return false
		}
		i, _ := slices.BinarySearch(p.tokens, token)
		target := &result.Targets[i]
		c := s.newProxyClient(proxy)
		c.SetTimeout(timeout)
		target.State = route.Unknown
		receipt, err := c.ApplySlots(slots)
		if err != nil {
			log.ErrorErrorf(err, "proxy-[%s] resync slots failed", token)
			return false
		}
		if receipt.Legacy {
			target.State = route.Legacy
			return allowPending || len(target.Conflicts) == 0
		}
		target.Conflicts = receipt.Pending
		target.PrimaryOnly = receipt.PrimaryOnly
		target.Digest = receipt.Digest
		if len(receipt.Pending) > 0 {
			target.State = route.Conflict
			return allowPending
		}
		target.State = route.Confirmed
		return true
	})
	if err := s.confirmOwnership(); err != nil {
		return err
	}
	if !p.current(s.topo.Load()) {
		return errors.New("topology changed during slot dispatch")
	}
	result.RetainConflicts(p.view.slots)
	if err := s.storeDispatch(&result, false); err != nil {
		return err
	}
	if len(failed) != 0 {
		return errors.Errorf("proxy-[%s] resync slots failed (dispatch %s)", failed[0], result.ID)
	}
	return nil
}

func (s *Topom) resyncSlotMappings(ctx *context, slots ...*models.SlotMapping) error {
	return s.dispatchSlots(ctx, slots, false)
}

func (s *Topom) dispatchSlots(ctx *context, slots []*models.SlotMapping, allowPending bool) error {
	if len(slots) == 0 {
		return nil
	}
	if len(ctx.proxy) == 0 {
		s.nextDispatchVersion()
		return nil
	}
	p := s.planDispatch(ctx, slots)
	if err := s.sendDispatch(p, allowPending); err != nil {
		return err
	}
	if s.closed {
		return ErrClosedTopom
	}
	if !p.current(s.topo.Load()) {
		return errors.New("topology changed during slot dispatch")
	}
	return nil
}
