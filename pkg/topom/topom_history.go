package topom

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/realli07kkk/kibikv/pkg/monitor"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/utils/log"
)

const clusterResource = "cluster/total"

type historyCollector struct {
	store    atomic.Pointer[monitor.Store]
	degraded atomic.Bool
	latest   atomic.Pointer[monitor.Frame]
	export   atomic.Pointer[exportFrame]
	mu       sync.Mutex
	previous map[string]counterSample
	up       map[string]bool
	downAt   map[string]int64
	state    map[string]string
	switches int64
	eventMu  sync.Mutex
	events   []monitor.Event
	dropped  int
}

type counterSample struct {
	at     int64
	boot   string
	values map[string]float64
}
type historyDiagnostic struct {
	Address     string              `json:"address"`
	CaptureID   string              `json:"capture_id,omitempty"`
	SampleEvery int                 `json:"sample_every,omitempty"`
	Seconds     float64             `json:"seconds,omitempty"`
	Stable      bool                `json:"stable"`
	Keys        []proxy.TrafficKey  `json:"keys,omitempty"`
	Slow        []proxy.SlowRequest `json:"slow,omitempty"`
}
type frameBuilder struct {
	*monitor.Frame
	h           *historyCollector
	counters    map[string]counterSample
	state       map[string]string
	up          map[string]bool
	diagnostics []historyDiagnostic
}

func (h *historyCollector) frame(now time.Time) *frameBuilder {
	f := &frameBuilder{Frame: monitor.NewFrame(now.Unix()), h: h, counters: make(map[string]counterSample), state: make(map[string]string), up: make(map[string]bool)}
	if h.downAt == nil {
		h.downAt = make(map[string]int64)
	}
	h.eventMu.Lock()
	f.Events, h.events = h.events, nil
	f.Dropped, h.dropped = h.dropped, 0
	h.eventMu.Unlock()
	return f
}

// 运维事件必须传固定动作名和公开资源标识，不能传原始请求体或错误文本。
func (s *Topom) recordEvent(kind, resource, detail string) {
	s.telemetryEvent(kind)
	if !s.config.HistoryEnabled && !s.config.AlertsEnabled {
		return
	}
	h := &s.history
	h.eventMu.Lock()
	defer h.eventMu.Unlock()
	if len(h.events) >= 64 {
		h.dropped++
		return
	}
	h.events = append(h.events, monitor.Event{At: time.Now().Unix(), Kind: kind, Resource: resource, Detail: detail})
}

func (f *frameBuilder) inc(resource, key string, n float64) {
	f.Set(resource, key, f.Values[resource][key]+n)
}
func (f *frameBuilder) maxValue(resource, key string, n float64) {
	f.Set(resource, key, max(f.Values[resource][key], n))
}
func (f *frameBuilder) ratio(resource, out, numerator, denominator string) {
	row := f.Values[resource]
	n, ok := row[numerator]
	if d := row[denominator]; ok && d > 0 {
		f.Set(resource, out, 100*n/d)
	}
}
func (f *frameBuilder) availability(resource string, ok bool) {
	f.up[resource] = ok
	f.Set(resource, "online", 0)
	if ok {
		f.Set(resource, "online", 1)
	}
	was, known := f.h.up[resource]
	if !ok && (!known || was) {
		f.h.downAt[resource] = f.At
		f.Event("offline", resource, "探测失败")
	} else if known && ok && !was {
		seconds := f.At - f.h.downAt[resource]
		f.Set(resource, "recovery_seconds", float64(seconds))
		f.Event("recovered", resource, fmt.Sprintf("探测恢复，异常持续 %d 秒", seconds))
		delete(f.h.downAt, resource)
	}
}
func (f *frameBuilder) transition(resource, kind, value string) {
	key := kind + "/" + resource
	if old, ok := f.h.state[key]; ok && value != old {
		f.Event(kind, resource, value)
		if kind == "primary" {
			f.h.switches++
		}
	}
	f.state[key] = value
}

// 只比较同一进程连续两次有效采样。重启、统计清空和缺测后首个点不补零。
func (f *frameBuilder) delta(id, boot string, values map[string]float64) map[string]float64 {
	old, ok := f.h.previous[id]
	f.counters[id] = counterSample{f.At, boot, values}
	if !ok || boot == "" || boot != old.boot || old.at >= f.At {
		return nil
	}
	rates := make(map[string]float64)
	for k, v := range values {
		if n, ok := old.values[k]; ok && v >= n {
			rates[k] = (v - n) / float64(f.At-old.at)
		}
	}
	return rates
}

func (s *Topom) captureHistory(now time.Time) {
	observed := s.otel.MetricsEnabled()
	complete := false
	if observed {
		started := time.Now()
		defer func() {
			s.observations.capture.Observe(time.Since(started))
			if !complete && !s.IsClosed() {
				s.observations.captureFailures.Add(1)
			}
		}()
	}
	h := &s.history
	h.mu.Lock()
	defer h.mu.Unlock()
	snap, e := s.readTopoSnapshot()
	if e != nil {
		return
	}
	stats := s.readStatsView()
	tokens := slices.Sorted(maps.Keys(snap.proxy))
	samples := collectDiagnostic(tokens, func(token string, budget time.Duration) *proxy.MonitorSnapshot {
		c := s.newProxyClient(snap.proxy[token])
		c.SetTimeout(budget)
		v, e := c.Monitor()
		if e != nil || v.Stats == nil {
			return nil
		}
		return v
	})
	if s.IsClosed() {
		return
	}
	f := h.frame(now)
	period := s.monitorPeriod()
	last := h.latest.Load()
	if prev := h.export.Load(); prev != nil {
		last = prev.frame
	}
	if last != nil && f.At-last.At > int64((2*period).Seconds()) {
		h.previous = nil
	}
	f.Topology = topologyDigest(snap)
	f.auditMetrics(clusterResource, s.audit.Status(), s.model.StartTime)
	f.proxyMetrics(snap, stats, samples, max(3*s.statsRefreshPeriod(), 10*time.Second))
	f.serverMetrics(snap, stats, max(3*s.statsRefreshPeriod(), 10*time.Second))
	if v := s.currentACLInspection(f.Topology, snap.acl.Revision, f.At); v != nil {
		for _, n := range v.Nodes {
			if n.Status == "ok" || n.Drift {
				value := 0.0
				if n.Drift {
					value = 1
				}
				f.Set("server/"+n.Address, "acl_managed_drift", value)
			}
		}
	}
	f.topologyMetrics(s, snap)
	local := s.config.HistoryEnabled || s.config.AlertsEnabled
	if local && len(f.diagnostics) > 0 {
		f.Diagnostics, _ = json.Marshal(f.diagnostics)
	}
	for id := range h.downAt {
		if _, ok := f.up[id]; !ok {
			delete(h.downAt, id)
		}
	}
	h.previous, h.up, h.state = f.counters, f.up, f.state
	if s.otel.MetricsEnabled() {
		for _, token := range tokens {
			if samples[token] == nil {
				s.observations.proxyProbeFailures.Add(1)
			}
		}
		h.export.Store(&exportFrame{f.Frame, period})
		complete = true
	}
	// OTLP 独立采集不得解锁管理接口，也不影响容量分析和告警。
	if !local {
		return
	}
	h.latest.Store(f.Frame)
	if a := s.alerts.Load(); a != nil {
		a.Observe(f.Frame)
	}
	if !s.config.HistoryEnabled {
		return
	}
	store := h.store.Load()
	if store == nil {
		store, e = monitor.Open(s.config.HistoryDirectory, s.config.ProductName, s.config.HistoryRetentionDays, s.config.HistoryMaxBytes.Int64(), now)
		if e == nil {
			h.store.Store(store)
		}
	}
	if e == nil {
		e = store.Append(f.Frame)
	}
	if h.degraded.Swap(e != nil) != (e != nil) {
		if e != nil {
			log.WarnErrorf(e, "monitor history unavailable")
		} else {
			log.Infof("monitor history recovered")
		}
	}
}

func (s *apiServer) History(w http.ResponseWriter, r *http.Request) {
	if e := s.verifyXAuth(r); e != nil {
		s.writeError(w, e)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	q, e := monitor.Parse(r.URL.Query(), time.Now())
	if e != nil {
		s.writeError(w, e)
		return
	}
	h := &s.topom.history
	store := h.store.Load()
	res := &monitor.Result{Enabled: s.topom.config.HistoryEnabled, Status: "starting"}
	if !res.Enabled {
		res.Status = "disabled"
	}
	if store != nil {
		res, e = store.Query(r.Context(), q)
		if e != nil {
			s.writeError(w, e)
			return
		}
	}
	if h.degraded.Load() {
		res.Status = "storage_error"
	}
	if r.URL.Query().Get("format") == "csv" {
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", "attachment; filename=kibikv-history.csv")
		if err := res.CSV(w); err != nil {
			log.WarnErrorf(err, "write history CSV")
		}
		return
	}
	s.writeJSON(w, res)
}

func (s *apiServer) HistorySnapshot(w http.ResponseWriter, r *http.Request) {
	if e := s.verifyXAuth(r); e != nil {
		s.writeError(w, e)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	store := s.topom.history.store.Load()
	if store == nil {
		s.writeError(w, fmt.Errorf("history unavailable"))
		return
	}
	var at int64
	if v := r.URL.Query().Get("at"); v != "" {
		n, e := strconv.ParseInt(v, 10, 64)
		if e != nil || n < 0 || n > time.Now().Unix()+60 {
			s.writeError(w, fmt.Errorf("invalid history timestamp"))
			return
		}
		at = n
	}
	f, e := store.Snapshot(at)
	if e != nil {
		s.writeError(w, fmt.Errorf("history snapshot unavailable"))
		return
	}
	s.writeJSON(w, f)
}

func (s *apiServer) MonitorMetrics(w http.ResponseWriter, r *http.Request) {
	if e := s.verifyXAuth(r); e != nil {
		s.writeError(w, e)
		return
	}
	f := s.topom.history.latest.Load()
	if f == nil {
		http.Error(w, "monitoring disabled or waiting for first sample", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	f.Prometheus(w, s.topom.config.ProductName)
}
