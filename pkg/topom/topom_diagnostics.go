package topom

import (
	"cmp"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/utils/redis"
)

// 单轮扇出有并行度和时间预算，返回值始终保留全部预期成员（含超时）。
// 只用快照取地址，不允许请求指定探测端点，不持有拓扑锁做 RPC。
func collectDiagnostic[T any](targets []string, f func(string, time.Duration) *T) map[string]*T {
	results := make(map[string]*T, len(targets))
	for _, name := range targets {
		results[name] = nil
	}
	var mu sync.Mutex
	proxyFanout(targets, 2*time.Second, func(name string, budget time.Duration) bool {
		v := f(name, budget)
		mu.Lock()
		results[name] = v
		mu.Unlock()
		return v != nil
	})
	return results
}

// 跨节点时间差以最早和最晚的样本为准，避免可比性取决于 Proxy 的排序。
type sampleTimeRange struct {
	earliest, latest int64
	set              bool
}

func (r *sampleTimeRange) add(at int64) {
	if !r.set {
		r.earliest, r.latest, r.set = at, at, true
		return
	}
	r.earliest = min(r.earliest, at)
	r.latest = max(r.latest, at)
}

func (r sampleTimeRange) aligned(limit int64) bool {
	return r.set && r.earliest >= 0 && r.latest-r.earliest <= limit
}

type DiagnosticNode struct {
	Address string `json:"address"`
	Group   int    `json:"group"`
	Role    string `json:"role"`
	Reads   bool   `json:"reads"`
}

func diagnosticNodes(snap *topoSnapshot) map[string]DiagnosticNode {
	nodes := make(map[string]DiagnosticNode)
	for id, g := range snap.group {
		for i, srv := range g.Servers {
			n := DiagnosticNode{srv.Addr, id, "replica", srv.ReplicaGroup}
			if i == 0 {
				n.Role = "primary"
				n.Reads = true
			}
			nodes[srv.Addr] = n
		}
	}
	return nodes
}

type EngineLatency struct {
	DiagnosticNode
	Status    string            `json:"status"`
	PingUS    int64             `json:"ping_us"`
	Execution map[string]string `json:"execution,omitempty"`
}

func (s *Topom) engineLatency(nodes map[string]DiagnosticNode) []EngineLatency {
	keys := slices.Sorted(maps.Keys(nodes))
	probes := collectDiagnostic(keys, func(addr string, budget time.Duration) *EngineLatency {
		v := &EngineLatency{DiagnosticNode: nodes[addr], Status: "unavailable"}
		c, err := redis.NewClientWithAuthIdentity(addr, s.config.BackendAuthIdentity(), max(time.Millisecond, budget/4))
		if err != nil {
			return v
		}
		defer c.Close()
		start := time.Now()
		if _, err = c.Do("PING"); err != nil {
			return v
		}
		v.PingUS = time.Since(start).Microseconds()
		v.Status = "info_unavailable"
		stats, err := c.InfoSection("latencystats")
		if err != nil {
			return v
		}
		v.Execution = make(map[string]string)
		for name, val := range stats {
			if cmd, ok := strings.CutPrefix(name, "latency_percentiles_usec_"); ok {
				v.Execution[strings.ToUpper(cmd)] = val
			}
		}
		v.Status = "ok"
		if len(v.Execution) == 0 {
			v.Status = "no_samples"
		}
		return v
	})
	out := make([]EngineLatency, 0, len(keys))
	for _, addr := range keys {
		v := probes[addr]
		if v == nil {
			v = &EngineLatency{DiagnosticNode: nodes[addr], Status: "timeout"}
		}
		out = append(out, *v)
	}
	return out
}

type ProxyLatency struct {
	ErrorCounts map[string]uint64 `json:"error_counts,omitempty"`
	proxy.LatencyPolicy
	Address     string                   `json:"address"`
	Status      string                   `json:"status"`
	WindowStart int64                    `json:"window_start"`
	WindowEnd   int64                    `json:"window_end"`
	ExpiresAt   int64                    `json:"expires_at"`
	Dropped     uint64                   `json:"dropped"`
	Summary     proxy.LatencyPercentiles `json:"summary"`
}

type ClusterSlowRequest struct {
	proxy.SlowRequest
	Proxy string `json:"proxy"`
	Group int    `json:"group"`
}

type CommandError struct {
	Command string `json:"command"`
	Code    string `json:"code"`
	Count   uint64 `json:"count"`
	Samples uint64 `json:"samples"`
}

type LatencyView struct {
	ErrorSources int                                 `json:"error_sources"`
	Errors       []CommandError                      `json:"errors"`
	ErrorCounts  map[string]uint64                   `json:"error_counts"`
	At           int64                               `json:"at"`
	Responded    int                                 `json:"responded"`
	Active       int                                 `json:"active"`
	Comparable   bool                                `json:"comparable"`
	Proxies      []ProxyLatency                      `json:"proxies"`
	Engines      []EngineLatency                     `json:"engines"`
	Stages       map[string]proxy.LatencyPercentiles `json:"stages"`
	Groups       map[string]proxy.LatencyPercentiles `json:"groups"`
	Backends     map[string]proxy.LatencyPercentiles `json:"backends"`
	Commands     map[string]proxy.LatencyPercentiles `json:"commands"`
	Outcomes     map[string]uint64                   `json:"outcomes"`
	Slow         []ClusterSlowRequest                `json:"slow"`
}

func latencySummaries(m map[string]*proxy.LatencyHistogram) map[string]proxy.LatencyPercentiles {
	out := make(map[string]proxy.LatencyPercentiles, len(m))
	for k, h := range m {
		out[k] = h.Summary()
	}
	return out
}

func clusterLatency(snap *topoSnapshot, samples map[string]*proxy.LatencySnapshot, nodes map[string]DiagnosticNode) *LatencyView {
	v := &LatencyView{At: time.Now().Unix(), Comparable: len(samples) > 0}
	data := proxy.NewLatencyData()
	v.ErrorCounts = make(map[string]uint64)
	v.Errors = []CommandError{}
	faults := proxy.NewLatencyData()
	var first *proxy.LatencySnapshot
	var starts, ends sampleTimeRange
	for _, token := range slices.Sorted(maps.Keys(samples)) {
		p := ProxyLatency{Address: snap.proxy[token].ProxyAddr, Status: "unavailable"}
		if r := samples[token]; r != nil {
			v.Responded++
			p.LatencyPolicy = r.LatencyPolicy
			p.WindowStart, p.WindowEnd, p.ExpiresAt, p.Dropped = r.WindowStart, r.WindowEnd, r.ExpiresAt, r.Dropped
			switch {
			case r.Active:
				p.Status = "active"
				v.Active++
			case r.SampleEvery == 0:
				p.Status = "off"
			default:
				p.Status = "expired"
			}
			if first == nil {
				first = r
			}
			starts.add(r.WindowStart)
			ends.add(r.WindowEnd)
			if first.SampleEvery != r.SampleEvery || first.Active != r.Active || r.WindowStart > r.WindowEnd {
				v.Comparable = false
			}
			if total := r.Data.Stages["total"]; total != nil {
				p.Summary = total.Summary()
			}
			distribution := r.Data
			distribution.Errors = nil
			data.Merge(distribution)
			if r.Data.Errors != nil {
				v.ErrorSources++
				faults.Merge(proxy.LatencyData{Commands: r.Data.Commands, Errors: r.Data.Errors})
				p.ErrorCounts = make(map[string]uint64)
				for _, codes := range r.Data.Errors {
					for code, n := range codes {
						p.ErrorCounts[code] += n
						v.ErrorCounts[code] += n
					}
				}
			}
			for _, row := range r.Slow {
				v.Slow = append(v.Slow, ClusterSlowRequest{row, p.Address, nodes[row.Backend].Group})
			}
		} else {
			v.Comparable = false
		}
		v.Proxies = append(v.Proxies, p)
	}
	v.Comparable = v.Comparable && starts.aligned(10) && ends.aligned(3)
	slices.SortFunc(v.Slow, func(a, b ClusterSlowRequest) int { return cmp.Compare(b.At, a.At) })
	if len(v.Slow) > 128 {
		v.Slow = v.Slow[:128]
	}
	for cmd, codes := range faults.Errors {
		for code, n := range codes {
			v.Errors = append(v.Errors, CommandError{cmd, code, n, faults.Commands[cmd].Samples})
		}
	}
	slices.SortFunc(v.Errors, func(a, b CommandError) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.Command, b.Command), cmp.Compare(a.Code, b.Code))
	})
	v.Stages = latencySummaries(data.Stages)
	v.Commands = latencySummaries(data.Commands)
	groups := make(map[string]*proxy.LatencyHistogram)
	for addr, h := range data.Backends {
		name := "unmapped"
		if node, ok := nodes[addr]; ok {
			name = "Group " + strconv.Itoa(node.Group)
		}
		if groups[name] == nil {
			groups[name] = new(proxy.LatencyHistogram)
		}
		groups[name].Merge(*h)
	}
	v.Groups = latencySummaries(groups)
	v.Backends = latencySummaries(data.Backends)
	v.Outcomes = data.Outcomes
	return v
}

func (s *Topom) Latency(policy *proxy.LatencyPolicy) (*LatencyView, error) {
	if policy != nil {
		if err := policy.Validate(); err != nil {
			return nil, err
		}
	}
	s.latencyMu.Lock()
	defer s.latencyMu.Unlock()
	snap, err := s.readTopoSnapshot()
	if err != nil {
		return nil, err
	}
	samples := collectDiagnostic(slices.Sorted(maps.Keys(snap.proxy)), func(token string, budget time.Duration) *proxy.LatencySnapshot {
		c := s.newProxyClient(snap.proxy[token])
		c.SetTimeout(budget)
		v, err := c.Latency(policy)
		if err != nil {
			return nil
		}
		return v
	})
	nodes := diagnosticNodes(snap)
	view := clusterLatency(snap, samples, nodes)
	if policy == nil {
		view.Engines = s.engineLatency(nodes)
	}
	return view, nil
}
