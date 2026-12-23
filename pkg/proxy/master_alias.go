package proxy

import (
	"maps"
	"sync"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/utils/redis"
)

// 每组至多保留当前选举的一对地址。当前地址和完整证据保存在 masters，
// 只记待核对的旧地址，不跨轮复用 run_id。次数用尽后仍允许新的 Dashboard 下发复核。
const maxAliasRetries = 2

type aliasCheck struct {
	previous string
	retries  int
}

type identityResult uint8

const (
	identityUnresolved identityResult = iota
	identitySame
	identityDifferent
)

func compareIdentity(ids map[string]string, a, b string) identityResult {
	switch {
	case ids[a] == "" || ids[b] == "":
		return identityUnresolved
	case ids[a] == ids[b]:
		return identitySame
	default:
		return identityDifferent
	}
}

func (v *masterView) retryAlias(addr string, epoch int64, observed bool) bool {
	return observed && v.alias.previous != "" && v.alias.retries < maxAliasRetries &&
		addr == v.addr && addr == v.route.Addr && v.route.Evidence == v.route.Evidence.Election(epoch)
}

// 只校正地址，保留选举证据和首次偏离时间。恢复副本读仍由 Dashboard 逐 slot 确认。
func (d *Router) confirmAlias(gid int, addr string) {
	state := d.masters[gid]
	state.Addr = addr
	state.Conflict = ""
	d.masters[gid] = state
	delete(d.aliasChecks, gid)
	d.aliasRecoveries++
}

// 同组同证据下必须有唯一的目标地址。多个目标仍交给逐 slot 冲突检查，不影响无关组。
func (d *Router) aliasCandidates(slots []*models.Slot) map[int]string {
	var candidates map[int]string
	for _, m := range slots {
		for _, x := range slotMasters(m) {
			if x.addr == "" || x.proof.Source != models.MasterSentinel || x.proof != d.masters[x.gid].Evidence {
				continue
			}
			if apply, _ := d.checkDispatchSeq(m); !apply {
				continue
			}
			if candidates == nil {
				candidates = make(map[int]string)
			}
			if addr, ok := candidates[x.gid]; ok && addr != x.addr {
				candidates[x.gid] = ""
			} else {
				candidates[x.gid] = x.addr
			}
		}
	}
	for gid, addr := range candidates {
		if addr == "" || addr == d.masters[gid].Addr {
			delete(candidates, gid)
		}
	}
	return candidates
}

// 同一选举的 Dashboard 登记地址也可能与本地选举地址不同。
// 每个批次只做一轮探测。结果仅适用于本批次、同组同证据的指定地址。
func (d *Router) dashboardAliases(slots []*models.Slot, owner *Proxy) (map[int]slotMaster, error) {
	candidates := d.aliasCandidates(slots)
	if len(candidates) == 0 {
		return nil, nil
	}
	p := &masterPlan{previous: d.masterViews(candidates)}
	for gid, v := range p.previous {
		p.addresses = append(p.addresses, candidates[gid], v.route.Addr)
	}
	var outer sync.Locker
	var monitor *redis.Sentinel
	if owner != nil {
		outer, monitor = &owner.mu, owner.ha.monitor
	}
	p.resolve(d, outer, monitor)
	if owner != nil && owner.closed {
		return nil, ErrClosedProxy
	}
	if d.closed || d.backendCtx.Err() != nil {
		return nil, ErrClosedRouter
	}
	if err := d.checkDispatchEpochBatch(slots); err != nil {
		d.masterProbe.Discard()
		return nil, err
	}
	if owner != nil && (monitor != owner.ha.monitor || monitor != nil && monitor.IsCanceled()) {
		d.masterProbe.Discard()
		return nil, nil
	}

	// 作废组仍走普通的下发检查，按当前证据拒绝冲突。其余组可以独立确认。
	p.recheck(d, candidates)
	confirmed := make(map[int]slotMaster)
	for gid, v := range p.previous {
		addr := candidates[gid]
		switch compareIdentity(p.ids, addr, v.route.Addr) {
		case identitySame:
			confirmed[gid] = slotMaster{gid, addr, v.route.Evidence}
		case identityDifferent:
			if addr == v.alias.previous {
				delete(d.aliasChecks, gid)
			}
		}
	}
	return confirmed, nil
}

// 只同步两端检查均已通过且实际生效的别名。锁外可能仍有观察者引用原 map。
func (s *Proxy) syncConfirmedAliases(aliases map[int]slotMaster) {
	if len(aliases) == 0 || len(s.ha.masters) == 0 {
		return
	}
	next := maps.Clone(s.ha.masters)
	for gid, x := range aliases {
		if state := s.router.masters[gid]; next[gid] != "" && state.Addr == x.addr && state.Evidence == x.proof {
			next[gid] = x.addr
		}
	}
	s.ha.masters = next
}
