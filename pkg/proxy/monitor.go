package proxy

import (
	"net/http"
	"slices"
	"time"

	"github.com/realli07kkk/kibikv/pkg/audit"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

// 只有启用历史采集的管理端才读取扩展统计。不经管理 API 暴露命令参数或客户端地址。
type MonitorSnapshot struct {
	Audit              audit.Status                  `json:"audit"`
	Stats              *Stats                        `json:"stats"`
	Boot               string                        `json:"boot"`
	Input              int64                         `json:"input"`
	Output             int64                         `json:"output"`
	Pending            int64                         `json:"pending"`
	MaxPending         int64                         `json:"max_pending"`
	RecentConnections  int                           `json:"recent_connections"`
	BackendConnections int                           `json:"backend_connections"`
	BackendReady       int                           `json:"backend_ready"`
	RemainingQPS       float64                       `json:"remaining_qps"`
	Rules              map[string][]RuleCounters     `json:"rules"`
	Latency            map[string]LatencyPercentiles `json:"latency,omitempty"`
	ErrorCounts        map[string]uint64             `json:"error_counts,omitempty"`
	Slow               []SlowRequest                 `json:"slow,omitempty"`
	CaptureID          string                        `json:"capture_id,omitempty"`
	WindowSeconds      float64                       `json:"window_seconds,omitempty"`
	SampleEvery        int                           `json:"sample_every,omitempty"`
	Stable             bool                          `json:"stable"`
	Slots              []MonitorSlot                 `json:"slots,omitempty"`
	Keys               []TrafficKey                  `json:"keys,omitempty"`
}

type MonitorSlot struct {
	Slot     int    `json:"slot"`
	Group    int    `json:"group"`
	Requests uint64 `json:"visits"`
	Bytes    uint64 `json:"bytes"`
	Writes   uint64 `json:"writes"`
	P99US    int64  `json:"p99_us"`
}

func (v *MonitorSnapshot) pool(p *sharedBackendConnPool) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, bc := range p.pool {
		for i := range bc.conns {
			if x := bc.conns[i].Load(); x != nil {
				for _, c := range *x {
					if c == nil {
						continue
					}
					v.BackendConnections++
					if c.IsConnected() {
						v.BackendReady++
					}
				}
			}
		}
	}
}

func (d *Router) monitorConnections(v *MonitorSnapshot, now time.Time) {
	// 在一把锁下同时取得已退出连接的累计值与仍在线的指针，避免关闭时双计。
	d.sessions.registry.RLock()
	v.Input, v.Output = d.sessions.closedIn, d.sessions.closedOut
	active := make([]*Session, 0, len(d.sessions.registry.sessions))
	for _, s := range d.sessions.registry.sessions {
		if s.owner == d {
			active = append(active, s)
		}
	}
	d.sessions.registry.RUnlock()
	for _, s := range active {
		v.Input += s.flow.io.In.Load()
		v.Output += s.flow.io.Out.Load()
		pending := max(0, s.Ops.Load()-s.flow.finished.Load())
		v.Pending += pending
		v.MaxPending = max(v.MaxPending, pending)
	}
	v.RecentConnections, _ = d.sessions.admissions.snapshot(now.Unix())
	v.pool(d.pool.primary)
	v.pool(d.pool.replica)
	pools := d.userPools.snapshot.Load()
	for _, all := range []map[userBackendPoolKey]*sharedBackendConnPool{pools.primary, pools.replica} {
		for _, p := range all {
			v.pool(p)
		}
	}
}

func (l *QPSLimiter) remaining(now time.Time) float64 {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	n := float64(l.limit.Load())
	return min(n, float64(l.tokens)+float64(l.fraction)/1e9+max(0, now.Sub(l.last).Seconds())*n)
}

func (s *Proxy) monitorSnapshot(now time.Time) *MonitorSnapshot {
	d := s.router
	v := &MonitorSnapshot{Audit: d.audit.log.Status(), Stats: s.Stats(StatsCmds | StatsRuntime), Boot: d.sessions.boot, Rules: make(map[string][]RuleCounters)}
	v.Stats.Ops.Cmd = slices.DeleteFunc(v.Stats.Ops.Cmd, func(op *OpStats) bool { return DiagnosticCommand(op.OpStr) == "(unknown)" })
	d.monitorConnections(v, now)
	v.RemainingQPS = d.qpsLimiter.remaining(now)
	for _, kind := range PolicyKinds() {
		v.Rules[kind] = d.policyStatus(kind).Counters
	}
	if a := d.latency.snapshot(now); a.Active {
		v.Latency = make(map[string]LatencyPercentiles)
		v.ErrorCounts = make(map[string]uint64)
		for cmd, x := range a.Data.Commands {
			v.Latency[cmd] = x.Summary()
		}
		for _, m := range a.Data.Errors {
			for code, n := range m {
				v.ErrorCounts[code] += n
			}
		}
		v.Slow = a.Slow[:min(16, len(a.Slow))]
	}
	if t := d.trafficSnapshot(now, 60); t.Active {
		v.CaptureID = t.CaptureID
		v.SampleEvery = t.SampleEvery
		v.WindowSeconds = float64(t.EndMS-t.StartMS) / 1000
		v.Stable = !t.TopologyChanged && t.Dropped == 0 && v.WindowSeconds >= 1
		v.Keys = t.Keys[:min(16, len(t.Keys))]
		for _, x := range t.Slots {
			v.Stable = v.Stable && !x.Unstable
			v.Slots = append(v.Slots, MonitorSlot{x.ID, x.Group, x.Visits(), x.Bytes(), x.Writes, x.Latency.Summary().P99})
		}
	}
	return v
}

func (s *apiServer) Monitor(w http.ResponseWriter, r *http.Request) {
	if e := s.verifyXAuth(r); e != nil {
		s.writeError(w, e)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	s.writeJSON(w, s.proxy.monitorSnapshot(time.Now()))
}
func (c *ApiClient) Monitor() (*MonitorSnapshot, error) {
	v := new(MonitorSnapshot)
	return v, rpc.ApiGetJsonWithTimeout(c.encodeURL("/api/proxy/monitor/%s", c.xauth), v, c.timeout)
}
