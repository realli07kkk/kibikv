// Copyright 2016 CodisLabs. All Rights Reserved.
// Licensed under the MIT (MIT-LICENSE.txt) license.

package topom

import (
	"net"
	"strings"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/utils/errors"
	"github.com/realli07kkk/kibikv/pkg/utils/log"
	"github.com/realli07kkk/kibikv/pkg/utils/redis"
)

func (s *Topom) CreateGroup(gid int) error {
	s.topoWriteMu.Lock()
	defer s.topoWriteMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, err := s.newContext()
	if err != nil {
		return err
	}

	if gid <= 0 || gid > models.MaxGroupId {
		return errors.Errorf("invalid group id = %d, out of range", gid)
	}
	if ctx.group[gid] != nil {
		return errors.Errorf("group-[%d] already exists", gid)
	}
	defer s.dirtyGroupCache(gid)

	g := &models.Group{
		Id:      gid,
		Servers: []*models.GroupServer{},
	}
	return s.storeCreateGroup(g)
}

func (s *Topom) RemoveGroup(gid int) error {
	s.topoWriteMu.Lock()
	defer s.topoWriteMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, err := s.newContext()
	if err != nil {
		return err
	}

	g, err := ctx.getGroup(gid)
	if err != nil {
		return err
	}
	if len(g.Servers) != 0 {
		return errors.Errorf("group-[%d] isn't empty", gid)
	}
	defer s.dirtyGroupCache(g.Id)

	return s.storeRemoveGroup(g)
}

func (s *Topom) ResyncGroup(gid int) error {
	s.topoWriteMu.Lock()
	defer s.topoWriteMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, err := s.newContext()
	if err != nil {
		return err
	}

	g, err := ctx.getGroup(gid)
	if err != nil {
		return err
	}

	if err := s.checkGroupForResync(g); err != nil {
		return err
	}
	if err := s.dispatchSlots(ctx, ctx.getSlotMappingsByGroupId(gid), true); err != nil {
		log.Warnf("group-[%d] resync-group failed", g.Id)
		return err
	}
	defer s.dirtyGroupCache(gid)

	g.OutOfSync = s.pendingRoutes(gid)
	g.MasterPending = g.MasterPending && g.OutOfSync
	return s.storeUpdateGroup(g)
}

func (s *Topom) ResyncGroupAll() error {
	s.topoWriteMu.Lock()
	defer s.topoWriteMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, err := s.newContext()
	if err != nil {
		return err
	}

	for _, g := range ctx.group {
		if err := s.checkGroupForResync(g); err != nil {
			return err
		}
	}
	var slots []*models.SlotMapping
	for _, m := range ctx.slots {
		if m.GroupId != 0 || m.Action.TargetId != 0 {
			slots = append(slots, m)
		}
	}
	if err := s.dispatchSlots(ctx, slots, true); err != nil {
		return err
	}
	for _, g := range ctx.group {
		defer s.dirtyGroupCache(g.Id)
		g.OutOfSync = s.pendingRoutes(g.Id)
		g.MasterPending = g.MasterPending && g.OutOfSync
		if err := s.storeUpdateGroup(g); err != nil {
			return err
		}
	}
	return nil
}

// groupAddServerCheck applies the topology preconditions of GroupAddServer and
// returns the group the server would join. Callers hold Topom.mu.
func (s *Topom) groupAddServerCheck(ctx *context, gid int, addr string) (*models.Group, error) {
	if addr == "" {
		return nil, errors.Errorf("invalid server address")
	}

	for _, g := range ctx.group {
		for _, x := range g.Servers {
			if x.Addr == addr {
				return nil, errors.Errorf("server-[%s] already exists", addr)
			}
		}
	}

	g, err := ctx.getGroup(gid)
	if err != nil {
		return nil, err
	}
	if err := s.checkGroupAvailable(g.Id); err != nil {
		return nil, err
	}
	if g.Promoting.State != models.ActionNothing {
		return nil, errors.Errorf("group-[%d] is promoting", g.Id)
	}
	return g, nil
}

func (s *Topom) GroupAddServer(gid int, dc, addr string) error {
	s.topoWriteMu.Lock()
	defer s.topoWriteMu.Unlock()

	// The topology preconditions are cheap and are checked before the admission
	// round trips, exactly like the historical ordering.
	s.mu.Lock()
	ctx, err := s.newContext()
	if err != nil {
		s.mu.Unlock()
		return err
	}
	candidate, err := s.groupAddServerCheck(ctx, gid, addr)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	first := len(candidate.Servers) == 0
	s.mu.Unlock()

	// Replicas take the same path: every server must be a Valkey kibikv-server
	// before it can join a group. Adding a server always checks it in real time
	// (D12 first line of defense), and the check runs outside Topom.mu so the
	// admission RPCs cannot block the Core.
	if s.managed != nil && s.managed.resources[addr].Kind != "server" {
		return errors.New("server outside cluster inventory")
	}
	runID, err := s.admittedSlotServerRunID(s.stats.redisp, addr, true)
	if err != nil {
		return err
	}
	if s.managed != nil {
		if err := s.managed.client.ReserveServer(gid, addr, runID); err != nil {
			return err
		}
	}
	if first && s.config.FunctionBackfillEnabled {
		if err := s.backfillFunctions(engineNode{Group: gid, Address: addr, Role: "primary"}); err != nil {
			return err
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, err = s.newContext()
	if err != nil {
		return err
	}
	g, err := s.groupAddServerCheck(ctx, gid, addr)
	if err != nil {
		return err
	}

	if p := ctx.sentinel; len(p.Servers) != 0 {
		defer s.dirtySentinelCache()
		p.OutOfSync = true
		if err := s.storeUpdateSentinel(p); err != nil {
			return err
		}
	}
	defer s.dirtyGroupCache(g.Id)

	if err := s.syncACLToRedisAddr(addr, ctx.acl); err != nil {
		log.ErrorErrorf(err, "redis %s sync acl failed", addr)
		return errors.Errorf("redis %s sync acl failed", addr)
	}

	g.Servers = append(g.Servers, &models.GroupServer{Addr: addr, DataCenter: dc})
	return s.storeUpdateGroup(g)
}

func (s *Topom) GroupDelServer(gid int, addr string) error {
	s.topoWriteMu.Lock()
	defer s.topoWriteMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, err := s.newContext()
	if err != nil {
		return err
	}

	g, err := ctx.getGroup(gid)
	if err != nil {
		return err
	}
	index, err := ctx.getGroupIndex(g, addr)
	if err != nil {
		return err
	}

	if err := s.checkGroupAvailable(g.Id); err != nil {
		return err
	}
	if g.Promoting.State != models.ActionNothing {
		return errors.Errorf("group-[%d] is promoting", g.Id)
	}

	if index == 0 {
		if len(g.Servers) != 1 || ctx.isGroupInUse(g.Id) {
			return errors.Errorf("group-[%d] can't remove master, still in use", g.Id)
		}
	}

	if p := ctx.sentinel; len(p.Servers) != 0 {
		defer s.dirtySentinelCache()
		p.OutOfSync = true
		if err := s.storeUpdateSentinel(p); err != nil {
			return err
		}
	}
	defer s.dirtyGroupCache(g.Id)

	if index != 0 && g.Servers[index].ReplicaGroup {
		g.OutOfSync = true
	}

	var slice = make([]*models.GroupServer, 0, len(g.Servers))
	for i, x := range g.Servers {
		if i != index {
			slice = append(slice, x)
		}
	}
	if len(slice) == 0 {
		g.OutOfSync = false
	}

	g.Servers = slice

	return s.storeUpdateGroup(g)
}

// 先读角色，避免崩溃恢复时再次执行含 CLIENT KILL 的升主事务。
func (s *Topom) ensureGroupMaster(addr, expectedID string) error {
	c, err := redis.NewClientWithAuthIdentity(addr, s.config.BackendAuthIdentity(), time.Second)
	if err != nil {
		return errors.Errorf("connect to promotion candidate %s: %w", addr, err)
	}
	defer c.Close()
	if expectedID != "" {
		info, err := c.InfoOnly()
		if err != nil || info["run_id"] != expectedID {
			return errors.New("promotion candidate identity changed")
		}
	}
	role, err := c.Role()
	if err != nil {
		return errors.Errorf("read role of %s: %w", addr, err)
	}
	switch role {
	case "MASTER":
		return nil
	case "SLAVE", "REPLICA":
	default:
		return errors.Errorf("unexpected role %q of %s", role, addr)
	}
	if err := s.confirmOwnership(); err != nil {
		return err
	}
	if err := c.SetMaster("NO:ONE"); err != nil {
		return errors.Errorf("promote %s: %w", addr, err)
	}
	role, err = c.Role()
	if err != nil {
		return errors.Errorf("confirm role of %s: %w", addr, err)
	}
	if role != "MASTER" {
		return errors.Errorf("promotion of %s unconfirmed, role %q", addr, role)
	}
	return nil
}

func (s *Topom) checkGroupAvailable(gid int) error {
	if err := s.checkGroupIdle(gid); err != nil {
		return err
	}
	if g := s.cache.group[gid]; g != nil && (g.Election != nil || g.MasterPending || s.masterConflict(gid)) {
		return errors.Errorf("group-[%d] master reconciliation pending", gid)
	}
	return nil
}

func (s *Topom) checkGroupIdle(gid int) error {
	if gid < 0 || gid > models.MaxGroupId {
		return errors.Errorf("invalid group %d", gid)
	}
	op := &s.groupOps[gid]
	switch {
	case s.cache.group[gid] != nil && s.cache.group[gid].PitrJobID != "":
		return errors.Errorf("group-[%d] under PITR maintenance", gid)
	case op.publishing:
		return errors.Errorf("group-[%d] route update in progress", gid)
	case op.syncing:
		return errors.Errorf("group-[%d] replication change in progress", gid)
	case op.migrating.Load() != 0:
		return errors.Errorf("group-[%d] slots-migration is running", gid)
	}
	return nil
}

// 只重试持久化的原候选。重新加锁后再次核对，避免把已完成的旧任务当作新升主。
func (s *Topom) resumePromotions() {
	snap, err := s.readTopoSnapshot()
	if err != nil {
		return
	}
	for gid, g := range snap.group {
		if g.Failover != nil {
			continue
		}
		if p := g.Promoting.Planned; p != nil {
			// 不走普通提升，响应丢失或 Core 重启后只核对物理角色和路由。
			if p.Submitted || p.Resolved != "" {
				s.resumePlanned(gid, p.ID)
			}
			continue
		}
		i := g.Promoting.Index
		if g.Promoting.State == models.ActionNothing || i < 0 || i >= len(g.Servers) {
			continue
		}
		if err := s.promoteServer(gid, g.Servers[i].Addr, g.Promoting.State, nil); err != nil {
			log.WarnErrorf(err, "resume promotion of group-[%d]", gid)
		}
	}
}

func (s *Topom) GroupPromoteServer(gid int, addr string) error {
	return s.promoteServer(gid, addr, "", nil)
}

func (s *Topom) promoteServer(gid int, addr, resumeState string, guard *promotionGuard) error {
	s.topoWriteMu.Lock()
	defer s.topoWriteMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, err := s.newContext()
	if err != nil {
		return err
	}

	g, err := ctx.getGroup(gid)
	if err != nil {
		return err
	}
	index, err := ctx.getGroupIndex(g, addr)
	if err != nil {
		return err
	}

	if g.Failover != nil {
		return errors.New("managed promotion requires its original operation")
	}
	if g.Promoting.Planned != nil {
		return errors.New("planned failover in progress")
	}
	if g.Promoting.State != models.ActionNothing {
		if index != g.Promoting.Index {
			return errors.Errorf("group-[%d] is promoting index = %d", g.Id, g.Promoting.Index)
		}
	} else {
		if index == 0 {
			return errors.Errorf("group-[%d] can't promote master", g.Id)
		}
	}
	if resumeState != "" && g.Promoting.State != resumeState {
		return nil
	}
	if err := s.checkGroupAvailable(gid); err != nil {
		return err
	}

	if err := ctx.checkProxyRouting(); err != nil {
		return err
	}
	if guard != nil {
		if g.Promoting.State != "" || g.Servers[0].Addr != guard.master || len(ctx.sentinel.Servers) > 0 {
			return errors.New("stale HA promotion")
		}
		for _, x := range g.Servers {
			if x.Action.State == models.ActionSyncing || x.Action.State == models.ActionPending {
				return errors.New("replication action in progress")
			}
		}
		g.Promoting.RunID, g.Promoting.ReplID, g.Promoting.MaxDown = guard.runID, guard.replID, guard.maxDown
		if err := s.verifyPromotion(g, addr, false); err != nil {
			s.dirtyGroupCache(gid)
			return err
		}
	}
	if g.Promoting.RunID != "" && len(ctx.sentinel.Servers) == 0 {
		for token, p := range ctx.proxy {
			if p.StopDigest != "" && s.stoppedProxies[token] == p.StopDigest {
				if ctx.stopped == nil {
					ctx.stopped = make(map[string]bool)
				}
				ctx.stopped[token] = true
			}
		}
		if len(ctx.stopped) != 0 {
			if len(ctx.stopped) == len(ctx.proxy) {
				s.dirtyGroupCache(gid)
				return errors.New("HA promotion requires a surviving proxy")
			}
			log.Warnf("group-[%d] HA deferring routes for %d stopped proxies", gid, len(ctx.stopped))
		}
	}
	resumingFinished := g.Promoting.State == models.ActionFinished
	switch g.Promoting.State {

	case models.ActionNothing:

		defer s.dirtyGroupCache(g.Id)

		log.Warnf("group-[%d] will promote index = %d", g.Id, index)

		g.Promoting.Index = index
		g.Promoting.State = models.ActionPreparing
		if err := s.storeUpdateGroup(g); err != nil {
			return err
		}

		fallthrough

	case models.ActionPreparing:

		defer s.dirtyGroupCache(g.Id)

		log.Warnf("group-[%d] resync to prepared", g.Id)

		slots := ctx.getSlotMappingsByGroupId(g.Id)

		g = cloneGroup(g)
		g.Promoting.State = models.ActionPrepared
		if err := s.resyncSlotMappings(ctx.withGroup(g), slots...); err != nil {
			log.Warnf("group-[%d] resync-rollback to preparing", g.Id)
			g.Promoting.State = models.ActionPreparing
			s.resyncSlotMappings(ctx.withGroup(g), slots...)
			log.Warnf("group-[%d] resync-rollback to preparing, done", g.Id)
			return err
		}
		g.Promoting.HAUnsubmitted = g.Promoting.RunID != "" && len(ctx.sentinel.Servers) == 0
		if err := s.storeUpdateGroup(g); err != nil {
			return err
		}

		fallthrough

	case models.ActionPrepared:

		if p := ctx.sentinel; len(p.Servers) != 0 {
			defer s.dirtySentinelCache()
			p.OutOfSync = true
			if err := s.storeUpdateSentinel(p); err != nil {
				return err
			}
			groupIds := map[int]bool{g.Id: true}
			sentinel := redis.NewSentinelWithAuthIdentity(s.config.ProductName, s.config.BackendAuthIdentity()).WithTLS(s.config.SentinelTLS())
			if err := sentinel.RemoveGroups(p.Servers, s.config.SentinelClientTimeout.Duration(), groupIds); err != nil {
				return errors.Errorf("group-[%d] remove sentinels failed: %w", g.Id, err)
			}
			if s.ha.masters != nil {
				delete(s.ha.masters, gid)
				s.publishStatsView()
			}
		}

		defer s.dirtyGroupCache(g.Id)

		var index = g.Promoting.Index
		if g.Promoting.RunID != "" {
			if err := s.verifyPromotion(g, addr, guard == nil); err != nil {
				if len(ctx.proxy) > 0 && len(ctx.sentinel.Servers) == 0 && len(ctx.stopped) == 0 && s.originalReplicationRestored(g) {
					// 部分入口可能先解锁。发布前先退回 preparing，任何中断后都必须重新锁定 slot。
					next := cloneGroup(g)
					next.Promoting.State = models.ActionPreparing
					next.Promoting.HAUnsubmitted = false
					if err := s.storeUpdateGroup(next); err != nil {
						return err
					}
					next = cloneGroup(next)
					next.Promoting = models.Group{}.Promoting
					release := ctx.withGroup(next)
					if err := s.publishFailoverRoutes(routeHARetained, release, release.getSlotMappingsByGroupId(gid)); err != nil {
						return err
					}
					log.Warnf("group-[%d] original replication restored before promotion, keeping primary", gid)
					return s.storeUpdateGroup(next)
				}
				return err
			}
			// 先持久化发送边界。写入失败、断连或响应丢失后均按可能已执行处理。
			if g.Promoting.HAUnsubmitted {
				g = cloneGroup(g)
				g.Promoting.HAUnsubmitted = false
				if err := s.storeUpdateGroup(g); err != nil {
					return err
				}
			}
		}
		// prepared 仍会锁住所有相关 slot。角色确认之前不发布新的主库和副本顺序。
		if err := s.ensureGroupMaster(g.Servers[index].Addr, g.Promoting.RunID); err != nil {
			return err
		}
		g.Servers = promotedMembers(g, ctx.maxSyncActionIndex()+1, true)
		g.Master = g.Master.Promotion()
		g.Promoting.Index = 0
		g.Promoting.State = models.ActionFinished
		if err := s.storeUpdateGroup(g); err != nil {
			return err
		}

		fallthrough

	case models.ActionFinished:
		// 兼容旧版本在真正升主前写入的 finished，以及确认后丢应答的重试。
		if resumingFinished {
			if g.Promoting.RunID != "" {
				if err := s.verifyPromotion(g, addr, true); err != nil {
					return err
				}
			}
			if err := s.ensureGroupMaster(g.Servers[0].Addr, g.Promoting.RunID); err != nil {
				return err
			}
		}
		ctx.confirmedMasterGroup = g.Id

		log.Warnf("group-[%d] resync to finished", g.Id)

		slots := ctx.getSlotMappingsByGroupId(g.Id)

		if err := s.publishFailoverRoutes(routePromotion, ctx, slots); err != nil {
			log.Warnf("group-[%d] resync to finished failed", g.Id)
			return err
		}
		defer s.dirtyGroupCache(g.Id)

		g = &models.Group{
			Master:  g.Master,
			Id:      g.Id,
			Servers: g.Servers,
		}
		return s.storeUpdateGroup(g)

	default:

		return errors.Errorf("group-[%d] action state is invalid", gid)

	}
}

func (s *Topom) trySwitchGroupMaster(gid int, election masterElection, ids map[string]string) error {
	ctx, err := s.newContext()
	if err != nil {
		return err
	}
	g, err := ctx.getGroup(gid)
	if err != nil {
		return err
	}

	next, apply := election.next(g)
	if !apply {
		return nil
	}
	observed := election.observed
	index := election.member(g, ids)
	if index < 0 {
		return errors.Errorf("group-[%d] doesn't have server %s with runid = '%s'", g.Id, election.addr, ids[election.addr])
	}
	if index == 0 && next == g.Master {
		return nil
	}
	defer s.dirtyGroupCache(g.Id)
	if index == 0 {
		if g.Promoting.State != models.ActionNothing {
			return nil
		}
		nextGroup := cloneGroup(g)
		nextGroup.Master = next
		nextGroup.Election = nil
		nextGroup.MasterPending = observed && len(ctx.proxy) > 0 && ctx.isGroupInUse(gid)
		return s.storeUpdateGroup(nextGroup)
	}

	log.Warnf("group-[%d] will switch master to server[%d] = %s", g.Id, index, g.Servers[index].Addr)

	if err := s.checkGroupIdle(gid); err != nil {
		if observed && s.groupOps[gid].migrating.Load() > 0 && g.Promoting.State == models.ActionNothing && g.PitrJobID == "" {
			candidate := models.MasterCandidate{Addr: g.Servers[index].Addr, Evidence: next}
			if g.Election != nil && *g.Election == candidate {
				return nil
			}
			pending := cloneGroup(g)
			pending.Election = &candidate
			return s.storeUpdateGroup(pending)
		}
		return err
	}
	if g.Promoting.State != models.ActionNothing {
		return errors.Errorf("group-[%d] is promoting", gid)
	}
	g = cloneGroup(g)
	g.Election = nil
	g.MasterPending = observed && len(ctx.proxy) > 0 && ctx.isGroupInUse(gid)
	for _, server := range g.Servers {
		clearSyncAction(server)
	}
	g.Servers[0], g.Servers[index] = g.Servers[index], g.Servers[0]
	g.Master = next
	g.OutOfSync = true
	if err := s.storeUpdateGroup(g); err != nil {
		return err
	}
	if g.MasterPending && s.otel.MetricsEnabled() {
		s.observations.failover.switchedMaster(g)
	}
	return nil
}

func (s *Topom) EnableReplicaGroups(gid int, addr string, value bool) error {
	s.topoWriteMu.Lock()
	defer s.topoWriteMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, err := s.newContext()
	if err != nil {
		return err
	}

	g, err := ctx.getGroup(gid)
	if err != nil {
		return err
	}
	index, err := ctx.getGroupIndex(g, addr)
	if err != nil {
		return err
	}

	if err := s.checkGroupAvailable(g.Id); err != nil {
		return err
	}
	if g.Promoting.State != models.ActionNothing {
		return errors.Errorf("group-[%d] is promoting", g.Id)
	}
	defer s.dirtyGroupCache(g.Id)

	if len(g.Servers) != 1 && ctx.isGroupInUse(g.Id) {
		g.OutOfSync = true
	}
	g.Servers[index].ReplicaGroup = value

	return s.storeUpdateGroup(g)
}

func (s *Topom) EnableReplicaGroupsAll(value bool) error {
	s.topoWriteMu.Lock()
	defer s.topoWriteMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, err := s.newContext()
	if err != nil {
		return err
	}

	for _, g := range ctx.group {
		if err := s.checkGroupAvailable(g.Id); err != nil {
			return err
		}
	}
	for _, g := range ctx.group {
		if g.Promoting.State != models.ActionNothing {
			return errors.Errorf("group-[%d] is promoting", g.Id)
		}
		defer s.dirtyGroupCache(g.Id)

		var dirty bool
		for _, x := range g.Servers {
			if x.ReplicaGroup != value {
				x.ReplicaGroup = value
				dirty = true
			}
		}
		if !dirty {
			continue
		}
		if len(g.Servers) != 1 && ctx.isGroupInUse(g.Id) {
			g.OutOfSync = true
		}
		if err := s.storeUpdateGroup(g); err != nil {
			return err
		}
	}
	return nil
}

func clearSyncAction(x *models.GroupServer) {
	x.Action = (models.GroupServer{}).Action
}

func (s *Topom) SyncCreateAction(addr string) error {
	s.topoWriteMu.Lock()
	defer s.topoWriteMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, err := s.newContext()
	if err != nil {
		return err
	}

	g, index, err := ctx.getGroupByServer(addr)
	if err != nil {
		return err
	}
	if err := s.checkGroupAvailable(g.Id); err != nil {
		return err
	}
	if g.Promoting.State != models.ActionNothing {
		return errors.Errorf("group-[%d] is promoting", g.Id)
	}

	if g.Servers[index].Action.State == models.ActionPending {
		return errors.Errorf("server-[%s] action already exist", addr)
	}
	defer s.dirtyGroupCache(g.Id)

	clearSyncAction(g.Servers[index])
	g.Servers[index].Action.Index = ctx.maxSyncActionIndex() + 1
	g.Servers[index].Action.State = models.ActionPending
	return s.storeUpdateGroup(g)
}

func (s *Topom) SyncRemoveAction(addr string) error {
	s.topoWriteMu.Lock()
	defer s.topoWriteMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, err := s.newContext()
	if err != nil {
		return err
	}

	g, index, err := ctx.getGroupByServer(addr)
	if err != nil {
		return err
	}
	if err := s.checkGroupAvailable(g.Id); err != nil {
		return err
	}
	if g.Promoting.State != models.ActionNothing {
		return errors.Errorf("group-[%d] is promoting", g.Id)
	}

	if g.Servers[index].Action.State == models.ActionNothing {
		return errors.Errorf("server-[%s] action doesn't exist", addr)
	}
	defer s.dirtyGroupCache(g.Id)

	clearSyncAction(g.Servers[index])
	return s.storeUpdateGroup(g)
}

// 已重新取得锁且后台任务尚未启动。接管前的 syncing 可能已经执行过
// SLAVEOF，保留原上游与复制历史供核对，不能自动重发或推断执行成功。
func (s *Topom) failInterruptedSyncActions(ctx *context) error {
	for _, g := range ctx.group {
		var next *models.Group
		for i, server := range g.Servers {
			if server.Action.State != models.ActionSyncing {
				continue
			}
			if next == nil {
				next = cloneGroup(g)
			}
			next.Servers[i].Action.State = "synced_failed"
			log.Warnf("server-[%s] interrupted replication change, verify role and upstream", server.Addr)
		}
		if next != nil {
			if s.closedFlag.Load() {
				return ErrClosedTopom
			}
			if err := s.storeUpdateGroup(next); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Topom) SyncActionPrepare() (string, error) {
	return s.prepareSyncAction(nil)
}

func (s *Topom) prepareSyncAction(generation *syncGeneration) (string, error) {
	s.topoWriteMu.Lock()
	defer s.topoWriteMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, err := s.newContext()
	if err != nil {
		return "", err
	}

	addr := ctx.minSyncActionIndex(func(gid int) bool { return s.checkGroupAvailable(gid) == nil })
	if addr == "" {
		return "", nil
	}

	g, index, err := ctx.getGroupByServer(addr)
	if err != nil {
		return "", err
	}
	if err := s.checkGroupAvailable(g.Id); err != nil {
		return "", err
	}
	if g.Promoting.State != models.ActionNothing {
		return "", nil
	}

	if g.Servers[index].Action.State != models.ActionPending {
		return "", errors.Errorf("server-[%s] action state is invalid", addr)
	}
	defer s.dirtyGroupCache(g.Id)

	log.Warnf("server-[%s] action prepare", addr)

	g.Servers[index].Action.Index = 0
	g.Servers[index].Action.State = models.ActionSyncing
	s.groupOps[g.Id].syncSeq++
	err = s.storeUpdateGroup(g)
	if generation != nil {
		*generation = s.syncIdentity(g, index)
	}
	return addr, err
}

func (s *Topom) SyncActionComplete(addr string, failed bool) error {
	return s.completeSyncAction(addr, failed, nil)
}

type syncGeneration struct {
	gid, index int
	seq        uint64
	master     string
	evidence   models.MasterEvidence
	server     models.GroupServer
}

// 同组其它副本入队和 ResyncGroup 都会更新组版本，但不改变已经准备好的复制方向。
// 在准备、执行和补记最终状态时按同一动作和上游复核。相同地址取消重建也会获得新序号。
func (s *Topom) syncIdentity(g *models.Group, index int) syncGeneration {
	// 副本读开关和机房标签只影响路由，不能让同一复制动作的执行或结果补记失效。
	target := g.Servers[index]
	return syncGeneration{
		gid: g.Id, index: index, seq: s.groupOps[g.Id].syncSeq,
		master: g.Servers[0].Addr, evidence: g.Master,
		server: models.GroupServer{Addr: target.Addr, Action: target.Action},
	}
}

func (s *Topom) completeSyncAction(addr string, failed bool, expected *syncGeneration) error {
	s.topoWriteMu.Lock()
	defer s.topoWriteMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, err := s.newContext()
	if err != nil {
		return err
	}

	g, index, err := ctx.getGroupByServer(addr)
	if err != nil {
		return nil
	}
	if expected != nil && *expected != s.syncIdentity(g, index) {
		return nil
	}
	if g.Promoting.State != models.ActionNothing {
		return nil
	}

	if g.Servers[index].Action.State != models.ActionSyncing {
		return nil
	}
	defer s.dirtyGroupCache(g.Id)

	log.Warnf("server-[%s] action failed = %t", addr, failed)

	var state string
	if !failed {
		state = "synced"
	} else {
		state = "synced_failed"
	}
	g.Servers[index].Action.State = state
	return s.storeUpdateGroup(g)
}

func (s *Topom) newSyncActionExecutor(addr string) (func() error, error) {
	return s.syncExecutor(addr, nil)
}

func (s *Topom) syncExecutor(addr string, generation *syncGeneration) (func() error, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, err := s.newContext()
	if err != nil {
		return nil, err
	}

	g, index, err := ctx.getGroupByServer(addr)
	if err != nil {
		return nil, nil
	}

	if g.Servers[index].Action.State != models.ActionSyncing {
		return nil, nil
	}

	var master = "NO:ONE"
	if index != 0 {
		master = g.Servers[0].Addr
	}
	gid := g.Id
	identity := s.syncIdentity(g, index)
	action := g.Servers[index].Action
	if generation != nil && *generation != identity {
		return nil, errors.New("stale replication action")
	}
	return func() error {
		s.mu.Lock()
		ctx, err := s.newContext()
		if err != nil {
			s.mu.Unlock()
			return err
		}
		current, idx, err := ctx.getGroupByServer(addr)
		op := &s.groupOps[gid]
		if err != nil || s.syncIdentity(current, idx) != identity ||
			current.Promoting.State != models.ActionNothing || current.Servers[idx].Action.State != models.ActionSyncing ||
			(index != 0 && current.Servers[0].Addr != master) || s.checkGroupAvailable(gid) != nil {
			s.mu.Unlock()
			return errors.New("stale replication action")
		}
		op.syncing = true
		s.mu.Unlock()
		defer func() { s.mu.Lock(); op.syncing = false; s.mu.Unlock() }()
		c, err := redis.NewClientWithAuthIdentity(addr, s.config.BackendAuthIdentity(), 5*time.Second)
		if err != nil {
			log.WarnErrorf(err, "create redis client to %s failed", addr)
			return err
		}
		defer c.Close()
		if action.PreviousMaster != "" {
			if index == 0 {
				return errors.New("cannot reattach a master")
			}
			target, err := redis.NewClientWithAuthIdentity(master, s.config.BackendAuthIdentity(), time.Second)
			if err != nil {
				return err
			}
			info, err := target.InfoOnly()
			target.Close()
			if err != nil || info["role"] != "master" || info["run_id"] != action.MasterRunID || (info["master_replid2"] != action.ReplID && info["master_replid"] != action.ReplID) {
				return errors.New("new master replication identity changed")
			}
			info, err = c.InfoOnly()
			if err != nil || (info["role"] != "slave" && info["role"] != "replica") || info["loading"] != "0" || info["master_sync_in_progress"] != "0" ||
				info["master_replid"] != action.ReplID || net.JoinHostPort(info["master_host"], info["master_port"]) != action.PreviousMaster {
				return errors.New("replica no longer follows original master")
			}
		}
		if err := s.confirmOwnership(); err != nil {
			return err
		}
		if err := c.SetMaster(master); err != nil {
			log.WarnErrorf(err, "redis %s set master to %s failed", addr, master)
			return err
		}
		info, err := c.InfoOnly()
		if err != nil {
			return err
		}
		role := strings.ToLower(info["role"])
		if index == 0 {
			if role != "master" {
				return errors.New("master role unconfirmed")
			}
		} else if (role != "slave" && role != "replica") || net.JoinHostPort(info["master_host"], info["master_port"]) != master {
			return errors.New("replication upstream unconfirmed")
		}
		return nil
	}, nil
}

// 两种提升共用原成员排序、禁用旧副本读和清理同步动作的规则。租约模式不调度未保护的重挂命令。
func promotedMembers(g *models.Group, next int, resync bool) []*models.GroupServer {
	index := g.Promoting.Index
	var slice = make([]*models.GroupServer, 0, len(g.Servers))
	slice = append(slice, g.Servers[index])
	for i, x := range g.Servers {
		if i != index && i != 0 {
			slice = append(slice, x)
		}
	}
	slice = append(slice, g.Servers[0])

	for i, x := range slice {
		clearSyncAction(x)
		// 自动升主后，仅重挂可证明仍属于旧复制链的其他副本。
		// 旧主可能有独立写入，需要人工核对。
		if g.Promoting.RunID != "" && i > 0 {
			x.ReplicaGroup = false
			if resync && i < len(slice)-1 {
				x.Action.Index = next
				next++
				x.Action.State = models.ActionPending
				x.Action.PreviousMaster = g.Servers[0].Addr
				x.Action.ReplID = g.Promoting.ReplID
				x.Action.MasterRunID = g.Promoting.RunID
			}
		}
	}

	return slice
}
