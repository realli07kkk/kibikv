// Copyright 2016 CodisLabs. All Rights Reserved.
// Licensed under the MIT (MIT-LICENSE.txt) license.

package topom

import (
	stdcontext "context"
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/utils/errors"
	"github.com/realli07kkk/kibikv/pkg/utils/log"
)

const MaxSlotNum = models.MaxSlotNum

type context struct {
	slots []*models.SlotMapping
	group map[int]*models.Group
	proxy map[string]*models.Proxy

	sentinel *models.Sentinel
	acl      *models.ACL

	proxyQPSLimit *models.ProxyQPSLimit

	hosts struct {
		sync.Mutex
		m      map[string]net.IP
		lookup func(stdcontext.Context, string) ([]net.IPAddr, error)
	}
	method int
	// 只在本次已确认主角色的分发中解锁。磁盘上的旧 finished 不证明已升主。
	confirmedMasterGroup int
}

func (ctx *context) getSlotMapping(sid int) (*models.SlotMapping, error) {
	if len(ctx.slots) != MaxSlotNum {
		return nil, errors.Errorf("invalid number of slots = %d/%d", len(ctx.slots), MaxSlotNum)
	}
	if sid >= 0 && sid < MaxSlotNum {
		return ctx.slots[sid], nil
	}
	return nil, errors.Errorf("slot-[%d] doesn't exist", sid)
}

func (ctx *context) getSlotMappingsByGroupId(gid int) []*models.SlotMapping {
	var slots = []*models.SlotMapping{}
	for _, m := range ctx.slots {
		if m.GroupId == gid || m.Action.TargetId == gid {
			slots = append(slots, m)
		}
	}
	return slots
}

func (ctx *context) maxSlotActionIndex() (maxIndex int) {
	for _, m := range ctx.slots {
		if m.Action.State != models.ActionNothing {
			maxIndex = max(maxIndex, m.Action.Index)
		}
	}
	return maxIndex
}

func (ctx *context) isSlotLocked(m *models.SlotMapping) bool {
	switch m.Action.State {
	case models.ActionNothing, models.ActionPending:
		return ctx.isGroupLocked(m.GroupId)
	case models.ActionPreparing:
		return ctx.isGroupLocked(m.GroupId)
	case models.ActionPrepared:
		return true
	case models.ActionMigrating:
		return ctx.isGroupLocked(m.GroupId) || ctx.isGroupLocked(m.Action.TargetId)
	case models.ActionFinished:
		return ctx.isGroupLocked(m.Action.TargetId)
	default:
		log.Panicf("slot-[%d] action state is invalid:\n%s", m.Id, m.Encode())
	}
	return false
}

func (ctx *context) toSlot(parent stdcontext.Context, m *models.SlotMapping, p *models.Proxy) *models.Slot {
	slot := &models.Slot{
		Id:     m.Id,
		Locked: ctx.isSlotLocked(m),

		ForwardMethod: ctx.method,
	}
	switch m.Action.State {
	case models.ActionNothing, models.ActionPending:
		slot.BackendAddr = ctx.getGroupMaster(m.GroupId)
		slot.BackendAddrGroupId = m.GroupId
		slot.ReplicaGroups = ctx.toReplicaGroups(parent, m.GroupId, p)
	case models.ActionPreparing:
		slot.BackendAddr = ctx.getGroupMaster(m.GroupId)
		slot.BackendAddrGroupId = m.GroupId
	case models.ActionPrepared:
		fallthrough
	case models.ActionMigrating:
		slot.BackendAddr = ctx.getGroupMaster(m.Action.TargetId)
		slot.BackendAddrGroupId = m.Action.TargetId
		slot.MigrateFrom = ctx.getGroupMaster(m.GroupId)
		slot.MigrateFromGroupId = m.GroupId
	case models.ActionFinished:
		slot.BackendAddr = ctx.getGroupMaster(m.Action.TargetId)
		slot.BackendAddrGroupId = m.Action.TargetId
	default:
		log.Panicf("slot-[%d] action state is invalid:\n%s", m.Id, m.Encode())
	}
	if g := ctx.group[slot.BackendAddrGroupId]; g != nil {
		slot.BackendMaster = g.Master
	}
	if g := ctx.group[slot.MigrateFromGroupId]; g != nil {
		slot.MigrateMaster = g.Master
	}
	return slot
}

// 主机缓存以单次拓扑视图为界。解析时不持锁，其他 Proxy 的字面量地址和缓存命中可直接返回。
// 并发解析同一名称时以最先发布的值为准，不能把调用方已取消的结果发布给其他入口。
func (ctx *context) lookupIPAddr(parent stdcontext.Context, addr string) net.IP {
	if parent.Err() != nil {
		return nil
	}
	ctx.hosts.Lock()
	ip, ok := ctx.hosts.m[addr]
	ctx.hosts.Unlock()
	if ok {
		return ip
	}

	ip = ctx.resolveRouteIP(parent, addr)
	if parent.Err() != nil {
		return nil
	}
	ctx.hosts.Lock()
	defer ctx.hosts.Unlock()
	if prev, ok := ctx.hosts.m[addr]; ok {
		return prev
	}
	ctx.hosts.m[addr] = ip
	return ip
}

func (ctx *context) resolveRouteIP(parent stdcontext.Context, addr string) net.IP {
	if ap, err := netip.ParseAddrPort(addr); err == nil {
		return ap.Addr().AsSlice()
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil || host == "" {
		return nil
	}
	budget, cancel := stdcontext.WithTimeout(parent, 50*time.Millisecond)
	defer cancel()
	if _, err := net.DefaultResolver.LookupPort(budget, "tcp", port); err != nil {
		return nil
	}
	lookup := ctx.hosts.lookup
	if lookup == nil {
		lookup = net.DefaultResolver.LookupIPAddr
	}
	ips, err := lookup(budget, host)
	if err != nil || len(ips) == 0 {
		return nil
	}
	// 与原来 ResolveTCPAddr("tcp", ...) 对普通双栈主机名的选择一致。
	for _, entry := range ips {
		if entry.IP.To4() != nil {
			return entry.IP
		}
	}
	return ips[0].IP
}

func (ctx *context) toReplicaGroups(parent stdcontext.Context, gid int, p *models.Proxy) [][]string {
	g := ctx.group[gid]
	switch {
	case g == nil:
		return nil
	case g.Promoting.State != models.ActionNothing:
		return nil
	case len(g.Servers) <= 1:
		return nil
	}
	var dc string
	var ip net.IP
	if p != nil {
		dc = p.DataCenter
		ip = ctx.lookupIPAddr(parent, p.AdminAddr)
	}
	getPriority := func(s *models.GroupServer) int {
		if ip == nil || dc != s.DataCenter {
			return 2
		}
		if ip.Equal(ctx.lookupIPAddr(parent, s.Addr)) {
			return 0
		} else {
			return 1
		}
	}
	var groups [3][]string
	for _, s := range g.Servers {
		if s.ReplicaGroup {
			p := getPriority(s)
			groups[p] = append(groups[p], s.Addr)
		}
	}
	var replicas [][]string
	for _, l := range groups {
		if len(l) != 0 {
			replicas = append(replicas, l)
		}
	}
	return replicas
}

func (ctx *context) toSlotSlice(slots []*models.SlotMapping, p *models.Proxy) []*models.Slot {
	slice, _ := ctx.toSlotSliceWithin(stdcontext.Background(), slots, p)
	return slice
}

func (ctx *context) toSlotSliceWithin(parent stdcontext.Context, slots []*models.SlotMapping, p *models.Proxy) ([]*models.Slot, error) {
	slice := make([]*models.Slot, len(slots))
	for i, m := range slots {
		if err := parent.Err(); err != nil {
			return nil, err
		}
		slice[i] = ctx.toSlot(parent, m, p)
	}
	if err := parent.Err(); err != nil {
		return nil, err
	}
	return slice, nil
}

func (ctx *context) getGroup(gid int) (*models.Group, error) {
	if g := ctx.group[gid]; g != nil {
		return g, nil
	}
	return nil, errors.Errorf("group-[%d] doesn't exist", gid)
}

func (ctx *context) getGroupIndex(g *models.Group, addr string) (int, error) {
	for i, x := range g.Servers {
		if x.Addr == addr {
			return i, nil
		}
	}
	return -1, errors.Errorf("group-[%d] doesn't have server-[%s]", g.Id, addr)
}

func (ctx *context) getGroupByServer(addr string) (*models.Group, int, error) {
	for _, g := range ctx.group {
		for i, x := range g.Servers {
			if x.Addr == addr {
				return g, i, nil
			}
		}
	}
	return nil, -1, errors.Errorf("server-[%s] doesn't exist", addr)
}

func (ctx *context) maxSyncActionIndex() (maxIndex int) {
	for _, g := range ctx.group {
		for _, x := range g.Servers {
			if x.Action.State == models.ActionPending {
				maxIndex = max(maxIndex, x.Action.Index)
			}
		}
	}
	return maxIndex
}

func (ctx *context) minSyncActionIndex(available func(int) bool) string {
	var d *models.GroupServer
	for _, g := range ctx.group {
		if g.Promoting.State != models.ActionNothing || !available(g.Id) {
			continue
		}
		for _, x := range g.Servers {
			if x.Action.State == models.ActionPending {
				if d == nil || x.Action.Index < d.Action.Index {
					d = x
				}
			}
		}
	}
	if d == nil {
		return ""
	}
	return d.Addr
}

func (ctx *context) getGroupMaster(gid int) string {
	if g := ctx.group[gid]; g != nil && len(g.Servers) != 0 && g.Servers[0] != nil {
		return g.Servers[0].Addr
	}
	return ""
}

func (ctx *context) getGroupMasters() map[int]string {
	var masters = make(map[int]string)
	for _, g := range ctx.group {
		if len(g.Servers) != 0 {
			masters[g.Id] = g.Servers[0].Addr
		}
	}
	return masters
}

func (ctx *context) isGroupInUse(gid int) bool {
	for _, m := range ctx.slots {
		if m.GroupId == gid || m.Action.TargetId == gid {
			return true
		}
	}
	return false
}

func (ctx *context) isGroupLocked(gid int) bool {
	if g := ctx.group[gid]; g != nil && g.PitrJobID != "" {
		return true
	}
	if g := ctx.group[gid]; g != nil {
		switch g.Promoting.State {
		case models.ActionNothing:
			return false
		case models.ActionPreparing:
			return false
		case models.ActionPrepared:
			return true
		case models.ActionFinished:
			return ctx.confirmedMasterGroup != gid
		default:
			log.Panicf("invalid state of group-[%d] = %s", g.Id, g.Encode())
		}
	}
	return false
}

func (ctx *context) isGroupPromoting(gid int) bool {
	if g := ctx.group[gid]; g != nil {
		return g.Promoting.State != models.ActionNothing
	}
	return false
}

func (ctx *context) getProxy(token string) (*models.Proxy, error) {
	if p := ctx.proxy[token]; p != nil {
		return p, nil
	}
	return nil, errors.Errorf("proxy-[%s] doesn't exist", token)
}

func (ctx *context) maxProxyId() (maxId int) {
	for _, p := range ctx.proxy {
		maxId = max(maxId, p.Id)
	}
	return maxId
}
