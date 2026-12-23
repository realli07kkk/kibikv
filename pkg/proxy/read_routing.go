package proxy

import (
	"cmp"
	"fmt"
	"math/bits"
	"slices"
	"sync/atomic"
	"time"

	"github.com/realli07kkk/kibikv/pkg/utils/httpx"
)

const ReadRoutingPolicy = "read-routing"

type ReadRoute struct {
	RuleScope
	Match         RequestMatch `json:"match"`
	Route         string       `json:"route"`
	PrimaryWeight int          `json:"primary_weight,omitempty"`
	ReplicaWeight int          `json:"replica_weight,omitempty"`
	SoftLag       int64        `json:"soft_lag_bytes,omitempty"`
	MaxLag        int64        `json:"max_lag_bytes"`
	StickMS       int64        `json:"primary_after_write_ms,omitempty"`
	Lua           bool         `json:"read_only_lua,omitempty"`
}

type readRule struct {
	ReadRoute
	matcher                                                       requestMatcher
	policy                                                        *readPolicy
	matched, primary, replica, local, fallback, rejected, reduced atomic.Uint64
}
type readPolicy struct {
	rules    []*readRule
	samples  atomic.Pointer[replicaSet]
	previous *replicaSet
	stick    bool
}

type ReadCounts struct {
	Reduced  uint64 `json:"reduced"`
	Primary  uint64 `json:"primary"`
	Replica  uint64 `json:"replica"`
	Local    uint64 `json:"local"`
	Fallback uint64 `json:"fallback"`
}

func compileReadPolicy(data []byte) (*readPolicy, error) {
	var specs []ReadRoute
	if err := httpx.DecodeStrictJSON(data, &specs); err != nil {
		return nil, err
	}
	if len(specs) > maxPolicyRules {
		return nil, fmt.Errorf("too many read rules")
	}
	p := new(readPolicy)
	ids := map[string]bool{}
	for _, s := range specs {
		if e := s.validate(ids); e != nil {
			return nil, e
		}
		match, e := compileMatch(s.Match)
		if e != nil {
			return nil, e
		}
		if match.Access == "write" || s.SoftLag < 0 || s.SoftLag > 0 && s.SoftLag >= s.MaxLag || s.MaxLag < 0 || s.MaxLag > 1<<40 || s.StickMS < 0 || s.StickMS > 60000 || s.PrimaryWeight < 0 || s.PrimaryWeight > 10000 || s.ReplicaWeight < 0 || s.ReplicaWeight > 10000 {
			return nil, fmt.Errorf("invalid read filter, lag, consistency window or weight")
		}
		if op := match.Command; op != "" {
			flag := opTable[op].Flag
			if !flag.IsReadOnly() || flag.IsNotAllowed() || flag.IsMasterOnly() && (!s.Lua || !readLua(op)) {
				return nil, fmt.Errorf("command does not support read routing")
			}
		}
		switch s.Route {
		case "replica_only":
			if s.StickMS != 0 {
				return nil, fmt.Errorf("replica_only conflicts with primary window")
			}
		case "primary_only", "prefer_replica", "local_dc_first":
		case "weighted":
			if s.PrimaryWeight == 0 || s.ReplicaWeight == 0 {
				return nil, fmt.Errorf("expected positive primary and replica weights")
			}
		default:
			return nil, fmt.Errorf("invalid read route")
		}
		p.rules = append(p.rules, &readRule{ReadRoute: s, matcher: match, policy: p})
	}
	slices.SortStableFunc(p.rules, func(a, b *readRule) int { return cmp.Compare(b.Priority, a.Priority) })
	return p, nil
}

func (p *readPolicy) install(d *Router, token string) {
	if prev := d.readPolicy.Load(); prev != nil {
		p.previous = prev.samples.Load()
		if p.previous == nil {
			p.previous = prev.previous
		}
	}
	active := p.rules[:0]
	for _, r := range p.rules {
		if !r.applies(token) {
			continue
		}
		active = append(active, r)
		p.stick = p.stick || r.StickMS > 0
	}
	p.rules = active
	if len(active) == 0 {
		d.readPolicy.Store(nil)
	} else {
		d.readPolicy.Store(p)
	}
}

func (p *readPolicy) counters() []RuleCounters {
	a := make([]RuleCounters, 0, len(p.rules))
	for _, r := range p.rules {
		a = append(a, RuleCounters{ID: r.ID, Matched: r.matched.Load(), Rejected: r.rejected.Load(), Reads: &ReadCounts{Reduced: r.reduced.Load(), Primary: r.primary.Load(), Replica: r.replica.Load(), Local: r.local.Load(), Fallback: r.fallback.Load()}})
	}
	return a
}

func readLua(op string) bool { return op == "EVAL_RO" || op == "EVALSHA_RO" }

// 在限流通过后只匹配一次。MGET / EXISTS 的每个分片都遵循同一客户端请求的规则。
func (p *readPolicy) selectRule(f *requestFacts) {
	r := f.r
	if !r.IsReadOnly() {
		if p.stick && f.session != nil {
			f.session.lastWriteMS.Store(time.Now().UnixMilli())
		}
		return
	}
	lua := readLua(r.OpStr)
	if r.IsMasterOnly() && !lua {
		return
	}
	if !f.parsed {
		f.keys = r.keysForPolicy()
		f.parsed = true
	}
	if f.keys.n == 0 {
		return
	}
	now := time.Now().UnixMilli()
	observed := false
	for _, rule := range p.rules {
		if (rule.Mode == "observe" && observed) || (rule.Mode == "enforce" && r.readRule != nil) || lua && !rule.Lua || !rule.active(now/1000) || !rule.matcher.matches(f) {
			continue
		}
		rule.matched.Add(1)
		if rule.Mode == "observe" {
			observed = true
		} else {
			r.readRule = rule
			if rule.StickMS > 0 && f.session != nil {
				last := f.session.lastWriteMS.Load()
				r.stickPrimary = last != 0 && now-last < rule.StickMS
			}
		}
		if observed && r.readRule != nil {
			return
		}
	}
}

type readDecision struct {
	rule     *readRule
	node     *replicaCandidate
	fallback bool
	reduced  bool
}

func (x readDecision) commit(r *Request) {
	if x.rule == nil {
		return
	}
	if x.reduced {
		x.rule.reduced.Add(1)
	}
	if x.node != nil {
		x.rule.replica.Add(1)
		if x.node.Local {
			x.rule.local.Add(1)
		}
		x.node.health.reads.Add(1)
		r.readHealth = x.node.health
	} else {
		x.rule.primary.Add(1)
		if x.fallback {
			x.rule.fallback.Add(1)
		}
	}
}

var errNoReplica = fmt.Errorf("no eligible replica for read-routing policy")

func (r *Request) requiresReplica() bool {
	return r.readRule != nil && r.readRule.Route == "replica_only"
}

func (d *forwardHelper) resolve(s *Slot, st *slotState, r *Request, seed uint) (*BackendConn, readDecision) {
	rule := r.readRule
	if r.ACLIdentity != nil && !r.IsMasterOnly() && len(st.replicaGroups) > 0 && st.migrateBC == nil && !st.switched &&
		!r.requiresReplica() && s.router != nil {
		c := s.router.config
		if c.ACLBackendMaxConnections > 0 || c.ACLBackendMaxPerUser > 0 {
			// 首次读会尝试异步预热副本。先为可回退的读保留主库队列，避免副本耗尽最后一个名额。
			primary := s.primaryBackend(st, r)
			if primary != nil && (c.ACLBackendMaxConnections == 1 || c.ACLBackendMaxPerUser == 1) {
				return primary, readDecision{rule: rule, fallback: rule != nil && rule.Route != "primary_only"}
			}
		}
	}
	if r.tracking != nil {
		if r.requiresReplica() {
			return nil, readDecision{rule: rule}
		}
		return s.primaryBackend(st, r), readDecision{rule: rule}
	}
	if rule == nil {
		return d.pickBackend(s, st, r, seed, r.IsMasterOnly()), readDecision{}
	}
	decision := readDecision{rule: rule}
	primary := rule.Route == "primary_only" || r.stickPrimary
	// 会话种子单调递增，反转低 16 位让小批请求也能分散，避免大权重取模偏斜。
	if rule.Route == "weighted" && int(bits.Reverse16(uint16(seed)))*(rule.PrimaryWeight+rule.ReplicaWeight) < rule.PrimaryWeight*65536 {
		primary = true
	}
	if !primary {
		if bc, node := rule.chooseReplica(s, st, r, seed, &decision); bc != nil {
			decision.node = node
			return bc, decision
		}
		if r.requiresReplica() {
			return nil, decision
		}
		decision.fallback = true
	}
	return s.primaryBackend(st, r), decision
}

// 副本候选必须同时存在于 slot 快照和当前进程的有效采样中。ReplicaGroup 可能包含主节点。
func (rule *readRule) chooseReplica(s *Slot, st *slotState, r *Request, seed uint, decision *readDecision) (*BackendConn, *replicaCandidate) {
	if s.router == nil || st.migrateBC != nil || st.switched || len(st.replicaGroups) == 0 {
		return nil, nil
	}
	set := rule.policy.samples.Load()
	now := time.Now().UnixMilli()
	if set == nil || set.topology != s.router.topoVersion.Load() || now < set.at-1000 || now >= set.until {
		return nil, nil
	}
	localFirst := rule.Route == "local_dc_first"
	for pass := 0; pass < 2; pass++ {
		for _, group := range st.replicaGroups {
			for j := range group {
				shared := group[(int(seed)+j)%len(group)]
				addr := shared.Addr()
				if addr == st.backendBC.Addr() {
					continue
				}
				n := set.nodes[addr]
				if n == nil || n.State != "ready" || n.Group != st.backendID || n.Primary != st.backendBC.Addr() || now >= n.Until || localFirst && n.Local != (pass == 0) {
					continue
				}
				weight := n.weight(rule)
				if weight < 100 {
					decision.reduced = true
				}
				if !n.accepts(seed, weight) {
					continue
				}
				var bc *BackendConn
				if r.ACLIdentity != nil {
					bc = s.router.selectUserBackend(addr, r.Database, seed, true, r.ACLIdentity, false, r.resp3, r.borrows)
				} else {
					bc = shared.BackendConn(r.Database, seed, false)
				}
				if bc != nil {
					return bc, n
				}
			}
		}
		if !localFirst {
			break
		}
	}
	return nil, nil
}
