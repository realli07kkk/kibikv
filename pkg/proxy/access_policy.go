package proxy

import (
	"cmp"
	"errors"
	"fmt"
	"net/netip"
	"reflect"
	"slices"

	"github.com/realli07kkk/kibikv/pkg/utils/httpx"
)

const AccessPolicy = "access-control"

var errAccessDenied = errors.New("proxy access denied")

type AccessRule struct {
	RuleScope
	Action  string   `json:"action"`
	Sources []string `json:"sources,omitempty"`
	Groups  []string `json:"groups,omitempty"`
}

type accessRule struct {
	AccessRule
	nets  []netip.Prefix
	stats RuleCounters
}
type accessPolicy struct{ rules []*accessRule }

func parseAccessSources(sources []string) ([]netip.Prefix, error) {
	if len(sources) > 256 {
		return nil, fmt.Errorf("at most 256 sources per rule")
	}
	nets := make([]netip.Prefix, 0, len(sources))
	for _, src := range sources {
		n, e := policyNetwork(src)
		if e != nil || slices.Contains(nets, n) {
			return nil, fmt.Errorf("invalid or duplicate source, expected IP or canonical CIDR")
		}
		nets = append(nets, n)
	}
	return nets, nil
}

// 地址组与引用它的规则在同一版本内编译，禁止嵌套和悬空引用。
func compileAccessPolicy(data []byte) (*accessPolicy, error) {
	var specs []AccessRule
	if e := httpx.DecodeStrictJSON(data, &specs); e != nil {
		return nil, e
	}
	if len(specs) > maxPolicyRules {
		return nil, fmt.Errorf("too many access rules")
	}
	ids := map[string]bool{}
	groups := map[string][]netip.Prefix{}
	p := new(accessPolicy)
	for i, r := range specs {
		if r.Action == "group" && r.Mode == "" {
			r.Mode = "observe"
		}
		if e := r.validate(ids); e != nil {
			return nil, fmt.Errorf("rule %d: %w", i+1, e)
		}
		networks, e := parseAccessSources(r.Sources)
		if e != nil {
			return nil, fmt.Errorf("rule %d: %w", i+1, e)
		}
		switch r.Action {
		case "group":
			if len(networks) == 0 || len(r.Groups) != 0 || r.Disabled || len(r.Targets) != 0 || r.Priority != 0 || r.Mode != "observe" || r.StartsAt != 0 || r.ExpiresAt != 0 {
				return nil, fmt.Errorf("invalid address group")
			}
			groups[r.ID] = networks
		case "allow", "deny", "whitelist":
			if len(networks)+len(r.Groups) == 0 || len(r.Groups) > 32 {
				return nil, fmt.Errorf("access rule requires sources or address groups")
			}
			p.rules = append(p.rules, &accessRule{AccessRule: r, nets: networks, stats: RuleCounters{ID: r.ID}})
		default:
			return nil, fmt.Errorf("invalid access action")
		}
	}
	total := 0
	for _, r := range p.rules {
		for i, id := range r.Groups {
			nets, ok := groups[id]
			if !ok || slices.Contains(r.Groups[:i], id) {
				return nil, fmt.Errorf("unknown or repeated address group")
			}
			r.nets = append(r.nets, nets...)
		}
		total += len(r.nets)
		if total > 4096 {
			return nil, fmt.Errorf("expanded access policy exceeds 4096 sources")
		}
	}
	slices.SortStableFunc(p.rules, func(a, b *accessRule) int { return cmp.Compare(b.Priority, a.Priority) })
	return p, nil
}
func (p *accessPolicy) install(d *Router, token string) {
	clientSessions.Lock()
	defer clientSessions.Unlock()
	previous := map[string]*accessRule{}
	if old := d.sessions.access; old != nil {
		for _, r := range old.rules {
			previous[r.ID] = r
		}
	}
	local := p.rules[:0]
	for _, r := range p.rules {
		if !r.applies(token) {
			continue
		}
		if old := previous[r.ID]; old != nil && reflect.DeepEqual(old.AccessRule, r.AccessRule) && slices.Equal(old.nets, r.nets) {
			r = old
		}
		local = append(local, r)
	}
	p.rules = local
	d.sessions.access = p
	if len(local) == 0 {
		d.sessions.access = nil
	}
}
func (p *accessPolicy) counters() []RuleCounters {
	clientSessions.RLock()
	defer clientSessions.RUnlock()
	out := make([]RuleCounters, 0, len(p.rules))
	for _, r := range p.rules {
		out = append(out, r.stats)
	}
	return out
}

type AccessDecision struct {
	Allowed   bool   `json:"allowed"`
	Rule      string `json:"rule,omitempty"`
	Fallback  bool   `json:"fallback,omitempty"`
	WouldDeny bool   `json:"would_deny"`
	Observe   string `json:"observe,omitempty"`
}

// 观察和执行各自选首条命中。只有未命中该模式的任何规则时才应用白名单兜底。
func (p *accessPolicy) decide(ip netip.Addr, now int64, token string, record bool) AccessDecision {
	var winner, fallback [2]*accessRule
	for _, r := range p.rules {
		t := 0
		if r.Mode == "observe" {
			t = 1
		}
		if winner[t] != nil || !r.active(now) || !record && !r.applies(token) {
			continue
		}
		if r.Action == "whitelist" && fallback[t] == nil {
			fallback[t] = r
		}
		for _, n := range r.nets {
			if n.Contains(ip) {
				winner[t] = r
				break
			}
		}
		if winner[0] != nil && winner[1] != nil {
			break
		}
	}
	dec := AccessDecision{Allowed: true}
	for t, r := range winner {
		outside := r == nil
		if outside {
			r = fallback[t]
			if r == nil {
				continue
			}
		}
		deny := outside || r.Action == "deny"
		if t == 0 {
			dec.Rule = r.ID
			dec.Allowed = !deny
			dec.Fallback = outside
		} else {
			dec.Observe = r.ID
			dec.WouldDeny = deny
		}
		if record {
			r.stats.Matched++
			if deny {
				if t == 0 {
					r.stats.Rejected++
				} else {
					r.stats.WouldReject++
				}
			}
		}
	}
	return dec
}

func PreviewAccess(rules []byte, source string, tokens []string, now int64) (map[string]AccessDecision, error) {
	ip, err := netip.ParseAddr(source)
	if err != nil || ip.Zone() != "" {
		return nil, fmt.Errorf("preview requires a single IP")
	}
	p, err := compileAccessPolicy(rules)
	if err != nil {
		return nil, err
	}
	out := make(map[string]AccessDecision)
	for _, t := range tokens {
		out[t] = p.decide(ip.Unmap(), now, t, false)
	}
	return out, nil
}
