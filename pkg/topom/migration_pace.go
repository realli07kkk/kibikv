package topom

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/utils/httpx"
)

const pacePolicy = "migration-pace"

type paceConfig struct {
	Mode        string `json:"mode"`
	Parallel    int    `json:"parallel"`
	StartMinute int    `json:"start_minute"`
	EndMinute   int    `json:"end_minute"`
	Offset      int    `json:"utc_offset_minutes"`
	MinUS       int    `json:"min_us"`
	MaxUS       int    `json:"max_us"`
	SlowUS      int64  `json:"slow_p99_us"`
	PauseUS     int64  `json:"pause_p99_us"`
	Errors      int    `json:"pause_error_percent"`
	MinSamples  int    `json:"min_samples"`
}

func defaultPace() paceConfig {
	return paceConfig{Mode: "off", Parallel: 2, MinUS: 1000, MaxUS: 100000, SlowUS: 5000, PauseUS: 20000, Errors: 3, MinSamples: 50, Offset: 480}
}
func (p paceConfig) validate() error {
	if !slices.Contains([]string{"off", "fixed", "adaptive", "observe"}, p.Mode) {
		return fmt.Errorf("invalid migration pacing mode")
	}
	if p.Mode == "off" {
		return nil
	}
	if p.StartMinute < 0 || p.StartMinute >= 1440 || p.EndMinute < 0 || p.EndMinute >= 1440 || p.Offset < -840 || p.Offset > 840 || p.Parallel < 1 || p.Parallel > MaxSlotNum || p.MinUS < 0 || p.MaxUS < p.MinUS || p.MaxUS > 1000000 {
		return fmt.Errorf("invalid execution window, parallelism or batch interval")
	}
	if p.Mode != "fixed" && (p.SlowUS < 1 || p.PauseUS <= p.SlowUS || p.PauseUS > 60000000 || p.Errors < 1 || p.Errors > 100 || p.MinSamples < 1 || p.MinSamples > 1000000 || p.MaxUS == 0) {
		return fmt.Errorf("invalid latency, error or sample threshold")
	}
	return nil
}
func (p paceConfig) inside(t time.Time) bool {
	if p.StartMinute == p.EndMinute {
		return true
	}
	n := (t.UTC().Hour()*60 + t.UTC().Minute() + p.Offset + 1440) % 1440
	if p.StartMinute < p.EndMinute {
		return n >= p.StartMinute && n < p.EndMinute
	}
	return n >= p.StartMinute || n < p.EndMinute
}

type paceSample struct {
	At           int64   `json:"at"`
	Coverage     int     `json:"coverage"`
	Proxies      int     `json:"proxies"`
	P99          int64   `json:"p99_us"`
	ErrorPercent float64 `json:"error_percent"`
	Issue        string  `json:"issue,omitempty"`
	drops        map[string]uint64
}
type paceState struct {
	book     *models.PolicyHistory
	Config   paceConfig `json:"config"`
	Sample   paceSample `json:"sample"`
	Delay    int        `json:"delay_us"`
	Parallel int        `json:"parallel"`
	Paused   bool       `json:"paused"`
	Reason   string     `json:"reason"`
	Clean    int        `json:"clean"`
}
type paceView struct {
	*paceState
	Revision          int64           `json:"revision"`
	History           []models.Policy `json:"history"`
	Manual            bool            `json:"manual"`
	EffectiveDelay    int             `json:"effective_delay_us"`
	EffectiveParallel int             `json:"effective_parallel"`
	EffectivePause    bool            `json:"effective_pause"`
	EffectiveReason   string          `json:"effective_reason"`
}

func paceInitial(book *models.PolicyHistory) (*paceState, error) {
	cfg := defaultPace()
	if book.Revision != 0 && httpx.DecodeStrictJSON(book.Rules, &cfg) != nil {
		return nil, fmt.Errorf("invalid migration pacing settings")
	}
	if e := cfg.validate(); e != nil {
		return nil, e
	}
	p := &paceState{book: book, Config: cfg, Reason: cfg.Mode, Parallel: cfg.Parallel, Delay: cfg.MinUS}
	if cfg.Mode == "adaptive" || cfg.Mode == "observe" {
		p.Paused = true
		p.Parallel = 1
		p.Reason = "warming"
		p.Delay = cfg.MaxUS
	}
	return p, nil
}

func (s *Topom) loadPace() error {
	book, e := s.store.LoadPolicy(pacePolicy)
	if e != nil {
		return e
	}
	p, e := paceInitial(book)
	if e != nil {
		return e
	}
	s.pace.Store(p)
	return nil
}
func (s *Topom) updatePace(expected int64, cfg *paceConfig, rollback *int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.IsOnline() {
		return ErrNotOnline
	}
	curr := s.pace.Load()
	if curr != nil && curr.Reason == "unconfirmed" {
		if e := s.loadPace(); e != nil {
			return e
		}
		return fmt.Errorf("pacing configuration reloaded, check latest revision")
	}
	if curr == nil || curr.book.Revision != expected || expected >= 1<<53-1 {
		return fmt.Errorf("pacing settings changed, refresh first")
	}
	if (rollback == nil) == (cfg == nil) {
		return fmt.Errorf("choose settings or rollback")
	}
	if rollback != nil {
		for _, h := range curr.book.History {
			if h.Revision != *rollback || h.Kind != pacePolicy {
				continue
			}
			c := defaultPace()
			if h.Revision != 0 && httpx.DecodeStrictJSON(h.Rules, &c) != nil {
				return fmt.Errorf("invalid pacing revision")
			}
			cfg = &c
			break
		}
		if cfg == nil {
			return fmt.Errorf("unknown pacing revision")
		}
	}
	if e := cfg.validate(); e != nil {
		return e
	}
	body, e := json.Marshal(cfg)
	if e != nil {
		return e
	}
	next, e := paceInitial(curr.book.Next(body, time.Now().Unix()))
	if e != nil {
		return e
	}
	data, e := s.store.SavePolicy(next.book)
	if e != nil {
		if data == nil {
			return e
		}
		if err := s.confirmTarget(s.store.PolicyPath(pacePolicy), data, e); err != nil {
			if !models.IsRejected(e) {
				p := *curr
				p.Paused = true
				p.Reason = "unconfirmed"
				s.pace.Store(&p)
			}
			return err
		}
	}
	s.pace.Store(next)
	return nil
}

func (a paceSample) stale(now int64) bool {
	return now-a.At > 15 || a.At > now+1
}

// 调速只会收紧已有上限。控制链路不清除人工暂停，也不重写手工间隔。
func (s *Topom) paceDecision(p *paceState, now time.Time) (delay, parallel int, paused bool, reason string) {
	delay = s.GetSlotActionInterval()
	parallel = max(1, s.migrationParameters().parallel)
	if s.GetSlotActionDisabled() {
		return delay, parallel, true, "manual"
	}
	if p == nil {
		return delay, parallel, false, "off"
	}
	if p.Reason == "unconfirmed" {
		return delay, parallel, true, p.Reason
	}
	if p.Config.Mode == "observe" || p.Config.Mode == "off" {
		return delay, parallel, false, p.Config.Mode
	}
	delay = max(delay, p.Delay)
	parallel = min(parallel, p.Parallel)
	if !p.Config.inside(now) {
		return delay, parallel, true, "window"
	}
	if p.Config.Mode == "adaptive" && !p.Paused && p.Sample.stale(now.Unix()) {
		return delay, parallel, true, "stale"
	}
	return delay, parallel, p.Paused, p.Reason
}

func (s *Topom) autoPaused() bool {
	p := s.pace.Load()
	if p == nil || p.Reason != "unconfirmed" && (p.Config.Mode == "off" || p.Config.Mode == "observe") {
		return false
	}
	_, _, stop, _ := s.paceDecision(p, time.Now())
	return stop
}
func (s *Topom) paceInterval() int {
	p := s.pace.Load()
	if p == nil || p.Config.Mode == "off" || p.Config.Mode == "observe" {
		return s.GetSlotActionInterval()
	}
	return max(s.GetSlotActionInterval(), p.Delay)
}
func (s *Topom) currentPace() paceView {
	p := s.pace.Load()
	if p == nil {
		p, _ = paceInitial(&models.PolicyHistory{})
	}
	delay, parallel, paused, reason := s.paceDecision(p, time.Now())
	return paceView{paceState: p, Revision: p.book.Revision, History: p.book.History, Manual: s.GetSlotActionDisabled(), EffectiveDelay: delay, EffectiveParallel: parallel, EffectivePause: paused, EffectiveReason: reason}
}

func (p *paceState) advance(a paceSample) *paceState {
	n := *p
	cfg := p.Config
	// 过期时调度器已暂停，但没有新采样写入状态。恢复采集时必须从最低速
	// 重新累计正常轮次，不能沿用间断前的并发和连续计数。
	if p.Sample.At != 0 && p.Sample.stale(a.At) {
		n.Paused, n.Parallel, n.Delay, n.Clean = true, 1, cfg.MaxUS, 0
	}
	n.Sample = a
	clean := n.Clean
	n.Clean = 0
	switch {
	case a.Issue != "" || a.P99 >= cfg.PauseUS || a.ErrorPercent >= float64(cfg.Errors):
		n.Parallel = 1
		n.Paused = true
		n.Delay = cfg.MaxUS
		n.Reason = a.Issue
		if n.Reason == "" {
			n.Reason = "latency"
			if a.ErrorPercent >= float64(cfg.Errors) {
				n.Reason = "errors"
			}
		}
	case a.P99 >= cfg.SlowUS:
		n.Parallel = max(1, n.Parallel/2)
		n.Delay = min(cfg.MaxUS, max(1000, 2*n.Delay))
		n.Reason = "slow"
	default:
		n.Clean = min(3, clean+1)
		if n.Clean >= 3 {
			n.Paused = false
			n.Parallel = min(cfg.Parallel, n.Parallel+1)
			n.Delay = max(cfg.MinUS, n.Delay/2)
			if n.Delay == 1 && cfg.MinUS == 0 {
				n.Delay = 0
			}
			n.Reason = "normal"
			n.Clean = 0
		} else if n.Paused {
			n.Reason = "recovering"
		}
	}
	return &n
}

func measurePace(now int64, p *paceState, rows map[string]*proxy.LatencySnapshot) paceSample {
	a := paceSample{At: now, Proxies: len(rows), drops: map[string]uint64{}}
	if len(rows) == 0 {
		a.Issue = "coverage"
	}
	for _, id := range slices.Sorted(maps.Keys(rows)) {
		v := rows[id]
		if v == nil || !v.Active || v.SampleEvery <= 0 || v.WindowEnd > now+1 || now-v.WindowEnd > 10 || v.WindowStart > v.WindowEnd {
			a.Issue = "coverage"
			continue
		}
		a.drops[id] = v.Dropped
		if v.Dropped > p.Sample.drops[id] {
			a.Issue = "dropped"
		}
		hist := v.Data.Stages["total"]
		if hist == nil || hist.Samples < uint64(p.Config.MinSamples) {
			a.Issue = "samples"
			continue
		}
		a.Coverage++
		a.P99 = max(a.P99, hist.Summary().P99)
		errors := float64(v.Data.Outcomes["backend_io"]) + float64(v.Data.Outcomes["backend_error"])
		a.ErrorPercent = max(a.ErrorPercent, 100*errors/float64(hist.Samples))
	}
	return a
}

func (s *Topom) refreshPace() {
	p := s.pace.Load()
	if p == nil || p.Config.Mode == "off" || p.Config.Mode == "fixed" || p.Reason == "unconfirmed" {
		return
	}
	snap := s.topo.Load()
	if snap == nil {
		return
	}
	rows := collectDiagnostic(slices.Sorted(maps.Keys(snap.proxy)), func(id string, budget time.Duration) *proxy.LatencySnapshot {
		c := s.newProxyClient(snap.proxy[id])
		c.SetTimeout(budget)
		v, e := c.Latency(nil)
		if e != nil {
			return nil
		}
		return v
	})
	a := measurePace(time.Now().Unix(), p, rows)
	current := s.topo.Load()
	if current == nil || !maps.EqualFunc(snap.proxy, current.proxy, func(x, y *models.Proxy) bool {
		return x.Token == y.Token && x.StartTime == y.StartTime && x.AdminAddr == y.AdminAddr
	}) {
		a.Issue = "coverage"
	}
	n := p.advance(a)
	if s.pace.CompareAndSwap(p, n) && p.Reason != n.Reason {
		s.recordEvent("migration_pace", clusterResource, n.Reason)
	}
}
func (a *apiServer) MigrationPace(w http.ResponseWriter, r *http.Request) {
	if e := a.verifyXAuth(r); e != nil {
		a.writeError(w, e)
		return
	}
	if r.Method == http.MethodPut {
		var u struct {
			Expected *int64      `json:"expected_revision"`
			Config   *paceConfig `json:"config,omitempty"`
			Rollback *int64      `json:"rollback,omitempty"`
		}
		b, e := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
		if e != nil || httpx.DecodeStrictJSON(b, &u) != nil || u.Expected == nil {
			a.writeError(w, fmt.Errorf("invalid pacing request"))
			return
		}
		if e = a.topom.updatePace(*u.Expected, u.Config, u.Rollback); e != nil {
			a.writeError(w, e)
			return
		}
		a.topom.recordEvent("migration_pace", clusterResource, "policy")
	}
	w.Header().Set("Cache-Control", "no-store")
	a.writeJSON(w, a.topom.currentPace())
}
