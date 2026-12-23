package topom

import (
	stdcontext "context"
	"crypto/rand"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/realli07kkk/kibikv/pkg/audit"
	"github.com/realli07kkk/kibikv/pkg/models"
)

type failoverRequest struct {
	Action  string `json:"action"`
	Group   int    `json:"group"`
	Index   int    `json:"index,omitempty"`
	Ticket  string `json:"ticket,omitempty"`
	ID      string `json:"id,omitempty"`
	Confirm string `json:"confirm,omitempty"`
}

type failoverResult struct {
	Group     int    `json:"group"`
	Mode      string `json:"mode"`
	Status    string `json:"status"`
	Source    string `json:"source"`
	Target    string `json:"target,omitempty"`
	Replicas  int    `json:"replicas"`
	Slots     int    `json:"slots"`
	Proxies   int    `json:"proxies"`
	Offset    string `json:"offset"`
	ID        string `json:"id,omitempty"`
	Ticket    string `json:"ticket,omitempty"`
	Expires   int64  `json:"expires,omitempty"`
	HoldUntil int64  `json:"hold_until,omitempty"`
}

type failoverTicket struct {
	user, ticket, topology string
	sentinelIDs            []string
	expires                int64
	plan                   models.PlannedFailover
}

func failoverView(c *context, gid int, p *models.PlannedFailover, status string) *failoverResult {
	v := &failoverResult{Group: gid, Mode: "direct", Status: status, Source: p.Source, Target: p.Target, Replicas: len(p.RunIDs) - 1,
		Slots: len(c.getSlotMappingsByGroupId(gid)), Proxies: len(c.proxy), Offset: strconv.FormatInt(p.Offset, 10), ID: p.ID, HoldUntil: p.HoldUntil}
	if len(p.Sentinels) != 0 {
		v.Mode = "sentinel"
	}
	if p.Resolved != "" {
		v.Target = p.Resolved
	}
	return v
}

// 协调器写入丢失响应时先触发回读，避免只看到上次发布的快照。
func (s *Topom) currentFailoverSnapshot() (*topoSnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, e := s.newContext(); e != nil {
		return nil, e
	}
	return s.topo.Load(), nil
}

func (s *Topom) checkPlanned(ctx stdcontext.Context, gid, index int, user string) (*failoverResult, error) {
	snap, err := s.currentFailoverSnapshot()
	if err != nil {
		return nil, err
	}
	c := snap.newContext()
	if g := c.group[gid]; g != nil && g.Promoting.Planned != nil {
		return failoverView(c, gid, g.Promoting.Planned, "pending"), nil
	}
	if !s.config.PlannedFailoverEnabled {
		return nil, fmt.Errorf("planned_failover_enabled is disabled")
	}
	g, err := checkFailoverGroup(c, gid, false)
	if err != nil {
		return nil, err
	}
	source := g.Servers[0].Addr
	target := ""
	if len(c.sentinel.Servers) == 0 {
		if index <= 0 || index >= len(g.Servers) {
			return nil, fmt.Errorf("choose one registered replica")
		}
		target = g.Servers[index].Addr
	} else if index != 0 {
		return nil, fmt.Errorf("Sentinel selects the replica, use index 0")
	}
	v, err := s.inspectFailover(ctx, g, c.sentinel.Servers, true)
	if err != nil {
		return nil, err
	}
	defer v.close()
	if v.primary != source {
		return nil, fmt.Errorf("logical and physical primaries differ")
	}
	p := models.PlannedFailover{Source: source, Target: target, RunIDs: v.ids, Offset: v.offset, ReplID: v.info[source]["master_replid"], Sentinels: slices.Clone(c.sentinel.Servers), Epoch: v.epoch}
	if s.failoverTickets == nil {
		s.failoverTickets = make(map[int]*failoverTicket)
	}
	now := time.Now().Unix()
	for id, x := range s.failoverTickets {
		if x.expires <= now {
			delete(s.failoverTickets, id)
		}
	}
	if len(s.failoverTickets) >= 64 && s.failoverTickets[gid] == nil {
		return nil, fmt.Errorf("too many pending previews")
	}
	t := &failoverTicket{user: user, ticket: rand.Text(), topology: topologyDigest(snap),
		sentinelIDs: v.sentinelIDs, expires: now + 90, plan: p}
	s.failoverTickets[gid] = t
	out := failoverView(c, gid, &p, "ready")
	out.Ticket, out.Expires = t.ticket, t.expires
	return out, nil
}

func (s *Topom) savePlannedGroup(g *models.Group) error {
	if err := s.storeUpdateGroup(g); err != nil {
		s.dirtyGroupCache(g.Id)
		return fmt.Errorf("planned failover state not confirmed, reload group before continuing")
	}
	return nil
}

// topoWriteMu 串行化写入，mu 只保护协调器和路由发布，不跨内核选举等待。
func (s *Topom) lockPlannedGroup(gid int, t *failoverTicket) (*models.Group, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.newContext()
	if err != nil {
		return nil, err
	}
	g, err := checkFailoverGroup(c, gid, false)
	if err != nil {
		return nil, err
	}
	if err := s.checkGroupAvailable(gid); err != nil {
		return nil, err
	}
	p := t.plan
	if topologyDigest(s.topo.Load()) != t.topology || !slices.Equal(p.Sentinels, c.sentinel.Servers) || time.Now().Unix() >= t.expires {
		return nil, fmt.Errorf("failover preview expired or topology changed")
	}
	p.ID, p.Started = rand.Text(), time.Now().Unix()
	g = cloneGroup(g)
	// prepared 在新 Proxy 加入或 Dashboard 重启时仍锁定 slot。负索引阻止旧的续跑逻辑选择候选。
	g.Promoting.State, g.Promoting.Index, g.Promoting.Planned = models.ActionPrepared, -1, &p
	if err := s.savePlannedGroup(g); err != nil {
		return nil, err
	}
	if err := s.resyncSlotMappingsByGroupId(c, gid); err != nil {
		return nil, fmt.Errorf("could not lock every proxy, no failover issued, inspect pending group")
	}
	return g, nil
}

func (s *Topom) startPlanned(ctx stdcontext.Context, gid int, t *failoverTicket) (*failoverResult, error) {
	snap, err := s.currentFailoverSnapshot()
	if err != nil {
		return nil, err
	}
	if topologyDigest(snap) != t.topology || !slices.Equal(t.plan.Sentinels, snap.sentinel.Servers) {
		return nil, fmt.Errorf("failover topology changed")
	}
	group, err := checkFailoverGroup(snap.newContext(), gid, false)
	if err != nil {
		return nil, err
	}
	// 确认前进程已变更时不要先持久化一个注定无法完成的锁。
	before, err := s.inspectFailover(ctx, group, t.plan.Sentinels, true)
	if err != nil {
		return nil, err
	}
	before.close()
	if !before.matchesPlan(&t.plan, t.sentinelIDs) {
		return nil, fmt.Errorf("failover evidence changed, check again")
	}
	g, err := s.lockPlannedGroup(gid, t)
	if err != nil {
		return nil, err
	}
	p := g.Promoting.Planned
	s.recordEvent("failover_lock", strconv.Itoa(gid), "prepared")
	v, err := s.inspectFailover(ctx, g, p.Sentinels, true)
	if err != nil {
		return nil, fmt.Errorf("locked, no failover issued: %w", err)
	}
	defer v.close()
	if !v.matchesPlan(p, t.sentinelIDs) || time.Now().Unix() >= t.expires {
		return nil, fmt.Errorf("locked, replication history or preview changed, no failover issued")
	}
	c := v.sentinel
	cmd := "SENTINEL"
	args := []any{"FAILOVER", s.sentinelName(gid), "COORDINATED"}
	if len(p.Sentinels) == 0 {
		host, port, e := net.SplitHostPort(p.Target)
		if e != nil {
			return nil, fmt.Errorf("invalid replica address")
		}
		c = v.clients[p.Source]
		cmd, args = "FAILOVER", []any{"TO", host, port, "TIMEOUT", 10000}
	}
	// 先记录可能送达，再送出一次。即使响应未知也不得由后台任务重放。
	g = cloneGroup(g)
	p = g.Promoting.Planned
	p.Offset, p.Submitted, p.HoldUntil = v.offset, true, time.Now().Unix()+v.wait
	s.mu.Lock()
	err = s.markFailoverSubmitted(g)
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if err := s.confirmOwnershipContext(ctx); err != nil {
		return nil, err
	}
	reply, e := c.Do(cmd, args...)
	status := "accepted"
	if e != nil || reply != "OK" {
		status = "unconfirmed"
	}
	s.recordEvent("failover_dispatch", strconv.Itoa(gid), status)
	return failoverView(s.topo.Load().newContext(), gid, p, status), nil
}

func (s *Topom) markFailoverSubmitted(g *models.Group) error {
	c, e := s.newContext()
	if e != nil {
		return e
	}
	cur, e := checkFailoverGroup(c, g.Id, true)
	if e != nil {
		return e
	}
	if cur.Promoting.Planned.ID != g.Promoting.Planned.ID || cur.Promoting.Planned.Submitted || !slices.Equal(c.sentinel.Servers, g.Promoting.Planned.Sentinels) {
		return fmt.Errorf("stale planned failover")
	}
	if e := s.checkGroupAvailable(g.Id); e != nil {
		return e
	}
	return s.savePlannedGroup(g)
}

func (s *Topom) plannedFailover(parent stdcontext.Context, q failoverRequest, user string) (*failoverResult, error) {
	if q.Group < 1 || q.Group > models.MaxGroupId {
		return nil, fmt.Errorf("invalid failover group")
	}
	if !s.failoverMu.TryLock() {
		return nil, fmt.Errorf("planned failover busy")
	}
	defer s.failoverMu.Unlock()
	ctx, cancel := stdcontext.WithTimeout(parent, 6*time.Second)
	defer cancel()
	if q.Action == "check" && q.Confirm == "" && q.Ticket == "" && q.ID == "" {
		return s.checkPlanned(ctx, q.Group, q.Index, user)
	}
	if !s.topoWriteMu.TryLock() {
		return nil, fmt.Errorf("topology change in progress")
	}
	defer s.topoWriteMu.Unlock()
	if q.Index != 0 {
		return nil, fmt.Errorf("target fixed by failover preview")
	}
	switch q.Action {
	case "start":
		t := s.failoverTickets[q.Group]
		if !s.config.PlannedFailoverEnabled || q.Confirm != "FAILOVER" || q.ID != "" || t == nil || t.user != user || q.Ticket != t.ticket || time.Now().Unix() >= t.expires {
			return nil, fmt.Errorf("fresh failover preview and confirmation required")
		}
		delete(s.failoverTickets, q.Group)
		return s.startPlanned(ctx, q.Group, t)
	case "verify", "keep":
		if q.ID != "" && q.Ticket == "" && (q.Action == "verify" && q.Confirm == "" || q.Action == "keep" && q.Confirm == "KEEP") {
			return s.finishPlanned(ctx, q.Group, q.ID, q.Action == "keep")
		}
	}
	return nil, fmt.Errorf("invalid failover action or confirmation")
}

func (a *apiServer) GroupFailover(w http.ResponseWriter, r *http.Request) {
	var q failoverRequest
	if !a.engineRequest(w, r, &q, 4096) {
		return
	}
	v, e := a.topom.plannedFailover(r.Context(), q, audit.Actor(r))
	if e != nil {
		a.writeError(w, e)
		return
	}
	a.writeJSON(w, v)
}
