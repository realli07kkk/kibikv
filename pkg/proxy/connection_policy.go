package proxy

import (
	"cmp"
	"container/heap"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"reflect"
	"slices"
	"time"

	"github.com/realli07kkk/kibikv/pkg/utils/httpx"
)

const ConnectionPolicy = "connection-limit"
const maxConnectionSources = 16384

var errConnectionLimit = errors.New("proxy connection limit exceeded")

type ConnectionRule struct {
	RuleScope
	Source string `json:"source,omitempty"`
	Online int    `json:"max_online,omitempty"`
	Rate   int    `json:"new_per_second,omitempty"`
	Burst  int    `json:"burst,omitempty"`
}

type connectionRule struct {
	ConnectionRule
	network          netip.Prefix
	stats            RuleCounters
	interval, window time.Duration
	sources          map[netip.Addr]*sourceDebt
	expiry           debtHeap
}

// next 是该 IP 的额度全部恢复的时刻。只记录未恢复额度，绝不按 IP 永久累积。
type sourceDebt struct {
	ip   netip.Addr
	next time.Time
	idx  int
}
type debtHeap []*sourceDebt

func (h debtHeap) Len() int           { return len(h) }
func (h debtHeap) Less(i, j int) bool { return h[i].next.Before(h[j].next) }
func (h debtHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i]; h[i].idx = i; h[j].idx = j }
func (h *debtHeap) Push(v any)        { x := v.(*sourceDebt); x.idx = len(*h); *h = append(*h, x) }
func (h *debtHeap) Pop() any {
	i := len(*h) - 1
	x := (*h)[i]
	(*h)[i] = nil
	*h = (*h)[:i]
	return x
}

type connectionPolicy struct {
	rules   []*connectionRule
	tracked [2]int
}

func compileConnectionPolicy(rules []byte) (*connectionPolicy, error) {
	var specs []ConnectionRule
	if e := httpx.DecodeStrictJSON(rules, &specs); e != nil {
		return nil, e
	}
	if len(specs) > maxPolicyRules {
		return nil, fmt.Errorf("too many connection rules")
	}
	p := new(connectionPolicy)
	ids := make(map[string]bool)
	for i, s := range specs {
		if err := s.validate(ids); err != nil {
			return nil, fmt.Errorf("rule %d: %w", i+1, err)
		}
		if s.Online < 0 || s.Online > 1<<30 || s.Rate < 0 || s.Rate > 1000000 || s.Burst < 0 || s.Burst > 1000000 ||
			s.Rate == 0 && (s.Online == 0 || s.Burst != 0) {
			return nil, fmt.Errorf("rule %d: invalid connection budget", i+1)
		}
		r := &connectionRule{ConnectionRule: s, stats: RuleCounters{ID: s.ID}}
		if s.Source != "" {
			var e error
			r.network, e = policyNetwork(s.Source)
			if e != nil {
				return nil, e
			}
		}
		if s.Rate > 0 {
			if r.Burst == 0 {
				r.Burst = r.Rate
			}
			r.interval = (time.Second + time.Duration(r.Rate) - 1) / time.Duration(r.Rate)
			r.window = r.interval * time.Duration(r.Burst)
			r.sources = make(map[netip.Addr]*sourceDebt)
		}
		p.rules = append(p.rules, r)
	}
	slices.SortStableFunc(p.rules, func(a, b *connectionRule) int { return cmp.Compare(b.Priority, a.Priority) })
	return p, nil
}

func (r *connectionRule) tier() int {
	if r.Mode == "observe" {
		return 1
	}
	return 0
}

// 连接准入、当前在线计数与额度一起由会话注册锁保护。热更新不驱逐在线连接。
func (p *connectionPolicy) install(d *Router, token string) {
	clientSessions.Lock()
	defer clientSessions.Unlock()
	old := make(map[string]*connectionRule)
	if previous := d.sessions.limits; previous != nil {
		for _, r := range previous.rules {
			old[r.ID] = r
		}
	}
	local := p.rules[:0]
	for _, r := range p.rules {
		if !r.applies(token) {
			continue
		}
		if prev := old[r.ID]; prev != nil && reflect.DeepEqual(prev.ConnectionRule, r.ConnectionRule) {
			r = prev
		}
		local = append(local, r)
		p.tracked[r.tier()] += len(r.sources)
	}
	p.rules = local
	d.sessions.limits = p
	if len(local) == 0 {
		d.sessions.limits = nil
	}
}

func (p *connectionPolicy) counters() []RuleCounters {
	clientSessions.RLock()
	defer clientSessions.RUnlock()
	out := make([]RuleCounters, 0, len(p.rules))
	for _, r := range p.rules {
		out = append(out, r.stats)
	}
	return out
}

func (p *connectionPolicy) expire(r *connectionRule, now time.Time) {
	for range 16 {
		if len(r.expiry) == 0 || r.expiry[0].next.After(now) {
			return
		}
		x := heap.Pop(&r.expiry).(*sourceDebt)
		delete(r.sources, x.ip)
		p.tracked[r.tier()]--
	}
}

func (p *connectionPolicy) take(r *connectionRule, ip netip.Addr, now time.Time) bool {
	if r.Rate == 0 {
		return true
	}
	t := r.tier()
	p.expire(r, now)
	if x := r.sources[ip]; x != nil {
		next := now
		if x.next.After(now) {
			next = x.next
		}
		next = next.Add(r.interval)
		if next.Sub(now) > r.window {
			return false
		}
		x.next = next
		heap.Fix(&r.expiry, x.idx)
		return true
	}
	if p.tracked[t] >= maxConnectionSources {
		for _, other := range p.rules {
			if other.tier() == t && other != r {
				p.expire(other, now)
			}
			if p.tracked[t] < maxConnectionSources {
				break
			}
		}
		if p.tracked[t] >= maxConnectionSources {
			r.stats.Saturated++
			return false
		}
	}
	x := &sourceDebt{ip: ip, next: now.Add(r.interval)}
	r.sources[ip] = x
	heap.Push(&r.expiry, x)
	p.tracked[t]++
	return true
}

func (p *connectionPolicy) allow(ip netip.Addr, online int, now time.Time) bool {
	var seen [2]bool
	accepted := true
	for _, r := range p.rules {
		t := r.tier()
		if seen[t] || !r.active(now.Unix()) || r.network.IsValid() && !r.network.Contains(ip) {
			continue
		}
		seen[t] = true
		r.stats.Matched++
		if r.Online > 0 && online >= r.Online || !p.take(r, ip, now) {
			if t == 1 {
				r.stats.WouldReject++
			} else {
				r.stats.Rejected++
				accepted = false
			}
		}
		if seen[0] && seen[1] {
			break
		}
	}
	return accepted
}

func clientIP(s *Session) netip.Addr {
	if s.Conn == nil || s.Conn.Sock == nil {
		return netip.Addr{}
	}
	peer := s.Conn.Sock.RemoteAddr()
	if a, ok := peer.(*net.TCPAddr); ok {
		return a.AddrPort().Addr().Unmap().WithZone("")
	}
	if peer != nil {
		if a, e := netip.ParseAddrPort(peer.String()); e == nil {
			return a.Addr().Unmap().WithZone("")
		}
	}
	return netip.Addr{}
}

func clientRejectMessage(err error) string {
	if err == ErrTooManySessions {
		return "ERR max number of clients reached"
	}
	return "ERR " + err.Error()
}
