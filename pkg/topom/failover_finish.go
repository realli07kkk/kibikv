package topom

import (
	stdcontext "context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
)

// 复核不会执行 FAILOVER、强制提升或解除仍有歧义的 slot 锁。
func (s *Topom) resumePlanned(gid int, id string) {
	_, _ = s.plannedFailover(stdcontext.Background(), failoverRequest{Group: gid, Action: "verify", ID: id}, "")
}

func checkFailoverOutcome(p *models.PlannedFailover, v *failoverInspection, keep bool, now int64) error {
	if p.Resolved != "" && v.primary != p.Resolved || v.offset < p.Offset || !maps.Equal(v.ids, p.RunIDs) {
		return fmt.Errorf("primary, process identity or watermark changed, keep slots locked")
	}
	m := v.info[v.primary]
	if v.primary == p.Source {
		if !keep && p.Resolved == "" {
			return fmt.Errorf("primary unchanged, check failover before releasing slots")
		}
		if now < p.HoldUntil || m["master_replid"] != p.ReplID || v.epoch != p.Epoch {
			return fmt.Errorf("wait for failover timeout and verify original replication history")
		}
		return nil
	}
	if keep || !p.Submitted || p.Target != "" && v.primary != p.Target || len(p.Sentinels) > 0 && v.epoch <= p.Epoch {
		return fmt.Errorf("unconfirmed target or election, keep slots locked")
	}
	limit, e := strconv.ParseInt(m["second_repl_offset"], 10, 64)
	if e != nil || limit <= p.Offset || m["master_replid2"] != p.ReplID || m["master_replid"] == p.ReplID {
		return fmt.Errorf("new primary does not confirm the original replication history")
	}
	return nil
}

func (s *Topom) finishPlanned(ctx stdcontext.Context, gid int, id string, keep bool) (*failoverResult, error) {
	snap, e := s.currentFailoverSnapshot()
	if e != nil {
		return nil, e
	}
	c := snap.newContext()
	g, e := checkFailoverGroup(c, gid, true)
	if e != nil {
		return nil, e
	}
	p := g.Promoting.Planned
	if p.ID != id || !slices.Equal(c.sentinel.Servers, p.Sentinels) {
		return nil, fmt.Errorf("planned operation changed")
	}
	v, e := s.inspectFailover(ctx, g, p.Sentinels, false)
	if e != nil {
		return nil, e
	}
	defer v.close()
	if e := checkFailoverOutcome(p, v, keep, time.Now().Unix()); e != nil {
		return nil, e
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c, e = s.newContext()
	if e != nil {
		return nil, e
	}
	g, e = checkFailoverGroup(c, gid, true)
	if e != nil {
		return nil, e
	}
	if e := s.checkGroupAvailable(gid); e != nil {
		return nil, e
	}
	if g.Promoting.Planned.ID != id || !slices.Equal(c.sentinel.Servers, p.Sentinels) || ctx.Err() != nil {
		return nil, fmt.Errorf("stale failover verification")
	}
	idx, e := c.getGroupIndex(g, v.primary)
	if e != nil {
		return nil, e
	}
	g = cloneGroup(g)
	p = g.Promoting.Planned
	// 先持久化已核准的新顺序，仍锁定 slot。部分 Proxy 未确认时下次只重发这版路由。
	if p.Resolved == "" {
		p.Resolved = v.primary
		g.Servers[0], g.Servers[idx] = g.Servers[idx], g.Servers[0]
		if len(p.Sentinels) > 0 {
			g.Master = g.Master.Election(v.epoch)
		} else if v.primary != p.Source {
			g.Master = g.Master.Promotion()
		}
		g.Promoting.State = models.ActionFinished
		if v.primary != p.Source {
			for _, x := range g.Servers {
				clearSyncAction(x)
				x.ReplicaGroup = false
			}
		}
		if err := s.savePlannedGroup(g); err != nil {
			return nil, err
		}
	}
	next := &models.Group{Id: gid, Servers: cloneGroup(g).Servers, Master: g.Master}
	order := c.maxSyncActionIndex() + 1
	for _, x := range next.Servers {
		if v.cascaded[x.Addr] {
			x.Action.Index = order
			order++
			x.Action.State = models.ActionPending
			x.Action.PreviousMaster = p.Source
			x.Action.ReplID = v.info[v.primary]["master_replid"]
			x.Action.MasterRunID = v.ids[v.primary]
		}
	}
	// 仅此次分发去掉锁，不能让并发读者看到尚未确认完成的拓扑。
	release := s.topo.Load().newContext()
	release.group = maps.Clone(c.group)
	release.group[gid] = next
	if err := s.publishFailoverRoutes(routePlanned, release, release.getSlotMappingsByGroupId(gid)); err != nil {
		return nil, fmt.Errorf("physical role verified, proxy publish incomplete, verify again")
	}
	if err := s.savePlannedGroup(next); err != nil {
		return nil, err
	}
	if len(p.Sentinels) > 0 {
		if s.ha.masters == nil {
			s.ha.masters = make(map[int]string)
		}
		s.ha.masters[gid] = v.primary
		s.publishStatsView()
		s.rewatchSentinels(c.sentinel.Servers)
	}
	status := "switched"
	if v.primary == p.Source {
		status = "kept"
	}
	s.recordEvent("failover_finish", strconv.Itoa(gid), status)
	return failoverView(c, gid, p, status), nil
}
