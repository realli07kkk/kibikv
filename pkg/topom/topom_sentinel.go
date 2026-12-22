// Copyright 2016 CodisLabs. All Rights Reserved.
// Licensed under the MIT (MIT-LICENSE.txt) license.

package topom

import (
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/utils/errors"
	"github.com/realli07kkk/kibikv/pkg/utils/log"
	"github.com/realli07kkk/kibikv/pkg/utils/redis"
	"github.com/realli07kkk/kibikv/pkg/utils/sync2"
)

func (s *Topom) AddSentinel(addr string) error {
	s.topoWriteMu.Lock()
	defer s.topoWriteMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, err := s.newContext()
	if err != nil {
		return err
	}

	for _, g := range ctx.group {
		if g.PitrJobID != "" {
			return errors.New("PITR maintenance in progress")
		}
	}
	if ctx.hasPlannedFailover() {
		return errors.New("planned failover in progress")
	}
	if addr == "" {
		return errors.Errorf("invalid sentinel address")
	}
	p := ctx.sentinel

	for _, x := range p.Servers {
		if x == addr {
			return errors.Errorf("sentinel-[%s] already exists", addr)
		}
	}

	sentinel := redis.NewSentinelWithAuthIdentity(s.config.ProductName, s.config.BackendAuthIdentity()).WithTLS(s.config.SentinelTLS())
	if err := sentinel.FlushConfig(addr, s.config.SentinelClientTimeout.Duration()); err != nil {
		return err
	}
	defer s.dirtySentinelCache()

	p.Servers = append(p.Servers, addr)
	p.OutOfSync = true
	return s.storeUpdateSentinel(p)
}

func (s *Topom) DelSentinel(addr string, force bool) error {
	s.topoWriteMu.Lock()
	defer s.topoWriteMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, err := s.newContext()
	if err != nil {
		return err
	}

	if ctx.hasPlannedFailover() {
		return errors.New("planned failover in progress")
	}
	if addr == "" {
		return errors.Errorf("invalid sentinel address")
	}
	p := ctx.sentinel

	var slice []string
	for _, x := range p.Servers {
		if x != addr {
			slice = append(slice, x)
		}
	}
	if len(slice) == len(p.Servers) {
		return errors.Errorf("sentinel-[%s] not found", addr)
	}
	defer s.dirtySentinelCache()

	p.OutOfSync = true
	if err := s.storeUpdateSentinel(p); err != nil {
		return err
	}

	sentinel := redis.NewSentinelWithAuthIdentity(s.config.ProductName, s.config.BackendAuthIdentity()).WithTLS(s.config.SentinelTLS())
	if err := sentinel.RemoveGroupsAll([]string{addr}, s.config.SentinelClientTimeout.Duration()); err != nil {
		log.WarnErrorf(err, "remove sentinel %s failed", addr)
		if !force {
			return errors.Errorf("remove sentinel %s failed", addr)
		}
	}

	p.Servers = slice
	return s.storeUpdateSentinel(p)
}

func (s *Topom) SwitchMasters(masters map[int]string) error {
	return s.switchObservedMasters(masters, nil)
}

func (s *Topom) switchObservedMasters(masters map[int]string, source *redis.Sentinel) error {
	return s.switchMasterEpochs(masters, nil, source)
}

func (s *Topom) switchMasterEpochs(masters map[int]string, epochs map[int]int64, source *redis.Sentinel) error {
	s.topoWriteMu.Lock()
	defer s.topoWriteMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosedTopom
	}
	if source != nil && source != s.ha.monitor {
		return nil
	}
	accepted := make(map[int]string, len(masters))
	var first error
	cache := &redis.InfoCache{AuthIdentity: s.config.BackendAuthIdentity(), Timeout: time.Millisecond * 100}
	for gid, master := range masters {
		epoch, observed := epochs[gid]
		if err := s.trySwitchGroupMaster(gid, master, epoch, observed, cache); err != nil {
			log.WarnErrorf(err, "sentinel switch group master failed")
			if first == nil {
				first = err
			}
		}
		if snap := s.topo.Load(); snap != nil {
			if g := snap.group[gid]; g != nil && len(g.Servers) > 0 {
				accepted[gid] = g.Servers[0].Addr
				if g.Election != nil {
					accepted[gid] = g.Election.Addr
				}
			}
		}
	}
	s.ha.masters = accepted
	s.publishStatsView()
	if len(epochs) > 0 {
		if err := s.publishMasterChanges(); err != nil && first == nil {
			first = err
		}
	}
	return first
}

func (s *Topom) checkGroupForResync(g *models.Group) error {
	if g.Election != nil {
		return errors.Errorf("group-[%d] master change pending", g.Id)
	}
	return s.checkGroupIdle(g.Id)
}

// 所有选举更新已写入协调器后，一次下发受影响的槽。持有 topoWriteMu 和 mu。
// 不更改人工标记的其他组，也不重放数据库命令。
func (s *Topom) publishMasterChanges() error {
	snap := s.topo.Load()
	if snap == nil {
		return nil
	}
	var pending []int
	for gid, g := range snap.group {
		if g.MasterPending && g.Promoting.State == models.ActionNothing && s.checkGroupForResync(g) == nil {
			pending = append(pending, gid)
		}
	}
	if len(pending) == 0 {
		return nil
	}
	ctx, err := s.newContext()
	if err != nil {
		return err
	}
	groups := make(map[int]bool, len(pending))
	for _, gid := range pending {
		groups[gid] = true
	}
	var slots []*models.SlotMapping
	for _, m := range ctx.slots {
		if groups[m.GroupId] || groups[m.Action.TargetId] {
			slots = append(slots, m)
		}
	}
	if err := s.publishSentinelRoutes(ctx, slots, pending); err != nil {
		return err
	}
	for _, gid := range pending {
		g, err := ctx.getGroup(gid)
		if err != nil {
			return err
		}
		next := cloneGroup(g)
		next.OutOfSync, next.MasterPending = false, false
		if err := s.storeUpdateGroup(next); err != nil {
			s.dirtyGroupCache(gid)
			return err
		}
		delete(s.observations.failover.switched, gid)
	}
	return nil
}

// 先排空旧的迁移执行器，再提交已持久化的 Sentinel 候选。地址变更始终校验候选仍在组内。
func (s *Topom) resumeMasterChanges() error {
	snap := s.topo.Load()
	if snap == nil {
		return nil
	}
	for gid, g := range snap.group {
		if e := g.Election; e != nil && s.checkGroupIdle(gid) == nil {
			if e.Addr == "" || e.Evidence.Source != models.MasterSentinel || !e.Evidence.Supersedes(g.Master) ||
				e.Evidence.Generation != g.Master.Generation {
				return errors.Errorf("group-[%d] invalid pending election", gid)
			}
			if err := s.trySwitchGroupMaster(gid, e.Addr, e.Evidence.Epoch, true, &redis.InfoCache{AuthIdentity: s.config.BackendAuthIdentity(), Timeout: 100 * time.Millisecond}); err != nil {
				return err
			}
		}
	}
	return s.publishMasterChanges()
}

func (s *Topom) rewatchSentinels(servers []string) {
	if s.ha.monitor != nil {
		s.ha.monitor.Cancel()
		s.ha.monitor = nil
	}
	if len(servers) == 0 {
		s.ha.masters = nil
		s.publishStatsView()
	} else {
		s.ha.monitor = redis.NewSentinelWithAuthIdentity(s.config.ProductName, s.config.BackendAuthIdentity()).WithTLS(s.config.SentinelTLS())
		s.ha.monitor.LogFunc = log.Warnf
		s.ha.monitor.ErrFunc = log.WarnErrorf
		if !s.closed && s.otel.MetricsEnabled() {
			monitor := s.ha.monitor
			f := &s.observations.failover
			for _, server := range servers {
				s.bg.Go(func() { monitor.ObserveElection(server, f.observe, func() { f.subscriptionErrors.Add(1) }) })
			}
		}
		go func(p *redis.Sentinel) {
			var trigger = make(chan struct{}, 1)
			delayUntil := func(deadline time.Time) {
				for !p.IsCanceled() {
					var d = deadline.Sub(time.Now())
					if d <= 0 {
						return
					}
					time.Sleep(min(d, time.Second))
				}
			}
			go func() {
				defer close(trigger)
				callback := func() {
					select {
					case trigger <- struct{}{}:
					default:
					}
				}
				for !p.IsCanceled() {
					timeout := time.Minute * 15
					retryAt := time.Now().Add(time.Second * 10)
					if !p.Subscribe(servers, timeout, callback) {
						delayUntil(retryAt)
					} else {
						callback()
					}
				}
			}()
			go func() {
				for range trigger {
					var success int
					for i := 0; i != 10 && !p.IsCanceled() && success != 2; i++ {
						timeout := time.Second * 5
						masters, epochs, err := p.MastersWithEpoch(servers, timeout)
						if err != nil {
							log.WarnErrorf(err, "fetch group masters failed")
						} else {
							if !p.IsCanceled() {
								if err := s.switchMasterEpochs(masters, epochs, p); err != nil {
									log.WarnErrorf(err, "publish sentinel masters failed")
								} else {
									success++
								}
							}
						}
						delayUntil(time.Now().Add(time.Second * 5))
					}
				}
			}()
		}(s.ha.monitor)
	}
	log.Warnf("rewatch sentinels = %v", servers)
}

func (s *Topom) ResyncSentinels() error {
	s.topoWriteMu.Lock()
	defer s.topoWriteMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, err := s.newContext()
	if err != nil {
		return err
	}
	if ctx.hasPlannedFailover() {
		return errors.New("planned failover in progress")
	}
	defer s.dirtySentinelCache()

	p := ctx.sentinel
	p.OutOfSync = true
	if err := s.storeUpdateSentinel(p); err != nil {
		return err
	}

	config := &redis.MonitorConfig{
		Quorum:               s.config.SentinelQuorum,
		ParallelSyncs:        s.config.SentinelParallelSyncs,
		DownAfter:            s.config.SentinelDownAfter.Duration(),
		FailoverTimeout:      s.config.SentinelFailoverTimeout.Duration(),
		NotificationScript:   s.config.SentinelNotificationScript,
		ClientReconfigScript: s.config.SentinelClientReconfigScript,
	}

	sentinel := redis.NewSentinelWithAuthIdentity(s.config.ProductName, s.config.BackendAuthIdentity()).WithTLS(s.config.SentinelTLS())
	if err := sentinel.RemoveGroupsAll(p.Servers, s.config.SentinelClientTimeout.Duration()); err != nil {
		log.WarnErrorf(err, "remove sentinels failed")
	}
	if err := sentinel.MonitorGroups(p.Servers, s.config.SentinelClientTimeout.Duration(), config, ctx.getGroupMasters()); err != nil {
		log.WarnErrorf(err, "resync sentinels failed")
		return err
	}
	s.rewatchSentinels(p.Servers)

	var fut sync2.Future
	for _, p := range ctx.proxy {
		fut.Add()
		go func(p *models.Proxy) {
			err := s.newProxyClient(p).SetSentinels(ctx.sentinel)
			if err != nil {
				log.ErrorErrorf(err, "proxy-[%s] resync sentinel failed", p.Token)
			}
			fut.Done(p.Token, err)
		}(p)
	}
	for t, v := range fut.Wait() {
		switch err := v.(type) {
		case error:
			if err != nil {
				return errors.Errorf("proxy-[%s] sentinel failed", t)
			}
		}
	}

	p.OutOfSync = false
	return s.storeUpdateSentinel(p)
}
