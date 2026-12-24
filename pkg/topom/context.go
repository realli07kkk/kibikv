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
	// 只设置在带候选保护的 HA 提升上下文。已停服目标仍保留在下发日志中。
	stopped map[string]bool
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
	slot := ctx.slotValue(parent, m, p)
	return &slot
}

func (ctx *context) slotValue(parent stdcontext.Context, m *models.SlotMapping, p *models.Proxy) models.Slot {
	slot := models.Slot{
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

// 字面量直接按值比较。与 net.IP.Equal 一样忽略 IPv6 zone，
// 也把 IPv4 映射地址视作相同的 IPv4。主机名仍使用有时限的视图缓存。
func (ctx *context) replicaIP(parent stdcontext.Context, address string) netip.Addr {
	if ap, err := netip.ParseAddrPort(address); err == nil {
		return ap.Addr().WithZone("").Unmap()
	}
	addr, _ := netip.AddrFromSlice(ctx.lookupIPAddr(parent, address))
	return addr.Unmap()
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
	var ip netip.Addr
	if p != nil {
		dc = p.DataCenter
		ip = ctx.replicaIP(parent, p.AdminAddr)
	}
	getPriority := func(s *models.GroupServer) int {
		if !ip.IsValid() || dc != s.DataCenter {
			return 2
		}
		if ip == ctx.replicaIP(parent, s.Addr) {
			return 0
		} else {
			return 1
		}
	}
	// 同主机、同机房、跨机房分别预留首个地址。同一优先级有多个
	// 候选时正常扩展，保持各自原有顺序。
	var groups struct {
		rows  [3][]string
		first [3]string
	}
	for _, s := range g.Servers {
		if s.ReplicaGroup {
			i := getPriority(s)
			if groups.rows[i] == nil {
				groups.rows[i] = groups.first[i : i : i+1]
			}
			groups.rows[i] = append(groups.rows[i], s.Addr)
		}
	}
	n := 0
	for _, l := range groups.rows {
		if len(l) != 0 {
			groups.rows[n] = l
			n++
		}
	}
	if n == 0 {
		return nil
	}
	return groups.rows[:n:n]
}

func (ctx *context) toSlotSlice(slots []*models.SlotMapping, p *models.Proxy) []*models.Slot {
	slice, _ := ctx.toSlotSliceWithin(stdcontext.Background(), slots, p)
	return slice
}

func (ctx *context) toSlotSliceWithin(parent stdcontext.Context, slots []*models.SlotMapping, p *models.Proxy) ([]*models.Slot, error) {
	// 仅在同一次调用、同一入口内复用副本优先级。迁移各阶段仍逐 slot 解析。
	type template struct {
		base  *models.Slot
		width int
	}
	templates := make(map[int]template)
	var last template
	slice := make([]*models.Slot, len(slots))
	// slot、副本优先级和地址按块持有。下游只保留一个 slot 时，不必连带
	// 保留整张表的可写数据。模板跨块只读，不重复计算同组优先级。
	const block = 128
	for start := 0; start < len(slots); start += block {
		end := min(start+block, len(slots))
		part, out := slots[start:end], slice[start:end]
		values := make([]models.Slot, len(part))
		var rows, addresses int
		for i, m := range part {
			if err := parent.Err(); err != nil {
				return nil, err
			}
			switch m.Action.State {
			case models.ActionNothing, models.ActionPending:
				if last.base == nil || last.base.BackendAddrGroupId != m.GroupId {
					last = templates[m.GroupId]
					if last.base == nil {
						// 本组首 slot 直接落在返回数组里，其副本列表已经独立。
						// 后续同组 slot 只读这个模板，避免再分配一份完整的临时 slot。
						values[i] = ctx.slotValue(parent, m, p)
						last.base = &values[i]
						for _, group := range last.base.ReplicaGroups {
							last.width += len(group)
						}
						templates[m.GroupId] = last
						out[i] = last.base
						continue
					}
				}
				rows += len(last.base.ReplicaGroups)
				addresses += last.width
				out[i] = last.base
			default:
				values[i] = ctx.slotValue(parent, m, p)
				out[i] = &values[i]
			}
		}
		// 返回的每个 slot 都能独立修改，包括对两层切片的 append。
		if err := parent.Err(); err != nil {
			return nil, err
		}
		groups := make([][]string, rows)
		addrs := make([]string, addresses)
		for i, base := range out {
			slot := &values[i]
			if slot == base {
				continue
			}
			*slot = *base
			slot.Id = part[i].Id
			out[i] = slot
			if n := len(base.ReplicaGroups); n != 0 {
				for j, group := range base.ReplicaGroups {
					k := len(group)
					if k == 1 {
						addrs[0] = group[0]
					} else {
						copy(addrs, group)
					}
					groups[j] = addrs[:k:k]
					addrs = addrs[k:]
				}
				slot.ReplicaGroups = groups[:n:n]
				groups = groups[n:]
			}
		}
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
		if g.Failover != nil && g.Failover.Phase != models.Completed {
			return true
		}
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
