package proxy

import (
	"fmt"
	"math/bits"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

// 时间从 Proxy 收全请求帧开始，到包含该回复的缓冲区写回结束。阶段互斥。
// 当一个请求拆成多条分支时，保留最后完成的分支，不累加并行耗时。
type LatencyPolicy struct {
	SampleEvery int   `json:"sample_every"`
	SlowUS      int64 `json:"slow_us"`
	Seconds     int   `json:"seconds"`
}

func (p LatencyPolicy) Validate() error {
	if p.SampleEvery < 0 || p.SampleEvery > 1000000 {
		return fmt.Errorf("sample_every must be in [0,1000000]")
	}
	if p.SampleEvery == 0 && p.Seconds == 0 && p.SlowUS == 0 {
		return nil
	}
	if p.SampleEvery == 0 || p.SlowUS < 1 || p.SlowUS > 60000000 || p.Seconds < 10 || p.Seconds > 3600 {
		return fmt.Errorf("require slow_us in [1,60000000], seconds in [10,3600] or all zeros to stop")
	}
	return nil
}

// 每个 2 倍区间分成 8 桶。小于 16 微秒的观测按微秒精确计数，
// 最高一桶由实际最大值封顶，合并时按样本数逐桶相加。
type LatencyHistogram struct {
	Counts  []uint64 `json:"counts,omitempty"`
	Samples uint64   `json:"samples"`
	MaxUS   int64    `json:"max_us"`
}

const latencyBins = 224

func (h *LatencyHistogram) Observe(us int64) {
	us = max(us, 0)
	shift := max(0, bits.Len64(uint64(us))-4)
	i := min(latencyBins-1, (shift<<3)+int(us>>shift))
	if i >= len(h.Counts) {
		h.Counts = append(h.Counts, make([]uint64, i+1-len(h.Counts))...)
	}
	h.Counts[i]++
	h.Samples++
	h.MaxUS = max(h.MaxUS, us)
}

func (h *LatencyHistogram) Merge(other LatencyHistogram) {
	if len(other.Counts) > latencyBins {
		return
	}
	if n := len(other.Counts) - len(h.Counts); n > 0 {
		h.Counts = append(h.Counts, make([]uint64, n)...)
	}
	for i, n := range other.Counts {
		h.Counts[i] += n
	}
	h.Samples += other.Samples
	h.MaxUS = max(h.MaxUS, other.MaxUS)
}

func (h LatencyHistogram) percentile(permille uint64) int64 {
	rank := (h.Samples*permille + 999) / 1000
	for i, n := range h.Counts {
		if rank <= n {
			if i == latencyBins-1 {
				return h.MaxUS
			}
			shift := max(0, (i>>3)-1)
			return min(h.MaxUS, (int64(i-(shift<<3)+1)<<shift)-1)
		}
		rank -= n
	}
	return 0
}

type LatencyPercentiles struct {
	Samples uint64 `json:"samples"`
	P50     int64  `json:"p50_us"`
	P95     int64  `json:"p95_us"`
	P99     int64  `json:"p99_us"`
	P999    int64  `json:"p999_us"`
	Max     int64  `json:"max_us"`
}

func (h LatencyHistogram) Summary() LatencyPercentiles {
	return LatencyPercentiles{h.Samples, h.percentile(500), h.percentile(950), h.percentile(990), h.percentile(999), h.MaxUS}
}

type SlowRequest struct {
	ErrorCode   string `json:"error_code,omitempty"`
	At          int64  `json:"at_ms"`
	Command     string `json:"command"`
	DB          int32  `json:"db"`
	Slot        int    `json:"slot"`
	Backend     string `json:"backend,omitempty"`
	Outcome     string `json:"outcome"`
	Branches    int    `json:"branches"`
	Route       int64  `json:"route_us"`
	Queue       int64  `json:"queue_us"`
	RoundTrip   int64  `json:"roundtrip_us"`
	OrderedWait int64  `json:"ordered_wait_us"`
	Write       int64  `json:"write_us"`
	Total       int64  `json:"total_us"`
}

const (
	latencyPeriod     = 10
	latencyPeriods    = 6
	latencyMaxSeries  = 128
	latencyMaxSlow    = 128
	latencyMaxPending = 1024
)

type LatencyData struct {
	Errors   map[string]map[string]uint64 `json:"errors"`
	Stages   map[string]*LatencyHistogram `json:"stages"`
	Commands map[string]*LatencyHistogram `json:"commands"`
	Backends map[string]*LatencyHistogram `json:"backends"`
	Outcomes map[string]uint64            `json:"outcomes"`
}

func NewLatencyData() LatencyData {
	return LatencyData{Errors: make(map[string]map[string]uint64), Stages: make(map[string]*LatencyHistogram), Commands: make(map[string]*LatencyHistogram), Backends: make(map[string]*LatencyHistogram), Outcomes: make(map[string]uint64)}
}

func series(m map[string]*LatencyHistogram, key string) *LatencyHistogram {
	if h := m[key]; h != nil {
		return h
	}
	if len(m) >= latencyMaxSeries {
		key = "(other)"
	}
	if m[key] == nil {
		m[key] = new(LatencyHistogram)
	}
	return m[key]
}

func (d LatencyData) Merge(src LatencyData) {
	for name, h := range src.Stages {
		series(d.Stages, name).Merge(*h)
	}
	for name, h := range src.Commands {
		key := d.commandName(name)
		series(d.Commands, key).Merge(*h)
		for code, n := range src.Errors[name] {
			d.errorCount(key, code, n)
		}
	}
	for name, h := range src.Backends {
		series(d.Backends, name).Merge(*h)
	}
	for name, n := range src.Outcomes {
		d.Outcomes[name] += n
	}
}

func (d LatencyData) observe(r SlowRequest) {
	series(d.Stages, "total").Observe(r.Total)
	series(d.Stages, "route").Observe(r.Route)
	if r.Branches > 0 {
		series(d.Stages, "queue").Observe(r.Queue)
		series(d.Stages, "roundtrip").Observe(r.RoundTrip)
		series(d.Stages, "ordered_wait").Observe(r.OrderedWait)
		series(d.Backends, r.Backend).Observe(r.Total)
	}
	series(d.Stages, "write").Observe(r.Write)
	name := d.commandName(r.Command)
	series(d.Commands, name).Observe(r.Total)
	d.errorCount(name, r.ErrorCode, 1)
	d.Outcomes[r.Outcome]++
}

type LatencySnapshot struct {
	LatencyPolicy
	StartedAt   int64         `json:"started_at"`
	ExpiresAt   int64         `json:"expires_at"`
	WindowStart int64         `json:"window_start"`
	WindowEnd   int64         `json:"window_end"`
	Active      bool          `json:"active"`
	Dropped     uint64        `json:"dropped"`
	Data        LatencyData   `json:"data"`
	Slow        []SlowRequest `json:"slow"`
}

type latencyRun struct {
	policy  LatencyPolicy
	start   time.Time
	end     time.Time
	dropped atomic.Uint64
	expired atomic.Bool
}

type latencyWindow struct {
	epoch int64
	data  LatencyData
}

type latencyRecorder struct {
	export  *proxyTelemetry
	run     atomic.Pointer[latencyRun]
	mu      sync.Mutex
	windows [latencyPeriods]latencyWindow
	slow    [latencyMaxSlow]SlowRequest
	next    int
}

func (d *latencyRecorder) configure(p LatencyPolicy, now time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.windows = [latencyPeriods]latencyWindow{}
	d.slow = [latencyMaxSlow]SlowRequest{}
	d.next = 0
	if p.SampleEvery == 0 {
		d.run.Store(nil)
		return
	}
	run := &latencyRun{policy: p, start: now}
	if p.Seconds > 0 {
		run.end = now.Add(time.Duration(p.Seconds) * time.Second)
	}
	d.run.Store(run)
}

func (d *latencyRecorder) snapshot(now time.Time) LatencySnapshot {
	d.mu.Lock()
	defer d.mu.Unlock()
	var view LatencySnapshot
	run := d.run.Load()
	if run == nil {
		return view
	}
	view.LatencyPolicy = run.policy
	view.StartedAt = run.start.Unix()
	view.Active = true
	if !run.end.IsZero() {
		view.ExpiresAt = run.end.Unix()
		view.Active = now.Before(run.end)
		if !view.Active {
			now = run.end
		}
	}
	view.Dropped = run.dropped.Load()
	epoch := now.Unix() / latencyPeriod
	earliest := epoch - latencyPeriods + 1
	view.WindowStart = max(view.StartedAt, earliest*latencyPeriod)
	view.WindowEnd = now.Unix()
	view.Data = NewLatencyData()
	for i := range d.windows {
		w := &d.windows[i]
		if w.epoch >= earliest && w.epoch <= epoch {
			view.Data.Merge(w.data)
		}
	}
	for i := 0; i < latencyMaxSlow; i++ {
		r := d.slow[(d.next+latencyMaxSlow-1-i)%latencyMaxSlow]
		if r.At > 0 && r.At >= view.WindowStart*1000 {
			view.Slow = append(view.Slow, r)
		}
	}
	return view
}

func (d *latencyRecorder) add(run *latencyRun, r SlowRequest) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.run.Load() != run {
		return
	}
	if !run.end.IsZero() && r.At >= run.end.UnixMilli() {
		run.dropped.Add(1)
		return
	}
	epoch := r.At / (1000 * latencyPeriod)
	w := &d.windows[epoch%latencyPeriods]
	if w.epoch > epoch {
		run.dropped.Add(1)
		return
	}
	if w.epoch != epoch || w.data.Stages == nil {
		*w = latencyWindow{epoch, NewLatencyData()}
	}
	w.data.observe(r)
	if r.Total >= run.policy.SlowUS {
		d.slow[d.next] = r
		d.next = (d.next + 1) % latencyMaxSlow
	}
}

// 样本脱离 Request 池存在。只保留静态命令名、拓扑地址和数字，绝不持有请求参数。
type latencyTrace struct {
	export             *proxyTelemetry
	business           *auditProbe
	detail             *traceProbe
	recorder           *latencyRecorder
	run                *latencyRun
	start, last, ready time.Time
	mu                 sync.Mutex
	event              SlowRequest
	backendFailed      bool
	endOffset          uint64
}

type latencyProbe struct {
	trace        *latencyTrace
	queued, sent time.Time
	slot         int
}

func (d *latencyRecorder) sample() *latencyProbe {
	p := d.diagnosticSample()
	if x := d.export; x != nil && (x.every == 1 || rand.IntN(x.every) == 0) {
		if p == nil {
			p = &latencyProbe{trace: &latencyTrace{start: time.Now(), event: SlowRequest{Slot: -1}}, slot: -1}
		}
		p.trace.export = x
	}
	return p
}

func (d *latencyRecorder) diagnosticSample() *latencyProbe {
	run := d.run.Load()
	if run == nil || run.expired.Load() || (run.policy.SampleEvery > 1 && rand.IntN(run.policy.SampleEvery) != 0) {
		return nil
	}
	now := time.Now()
	if !run.end.IsZero() && !now.Before(run.end) {
		run.expired.Store(true)
		return nil
	}
	t := &latencyTrace{recorder: d, run: run, start: now}
	t.event.Slot = -1
	return &latencyProbe{trace: t, slot: -1}
}

func (p *latencyProbe) child() *latencyProbe {
	if p == nil {
		return nil
	}
	return &latencyProbe{trace: p.trace, slot: p.slot}
}

func (p *latencyProbe) enqueue() {
	if p != nil {
		p.queued = time.Now()
	}
}

func (p *latencyProbe) send() {
	if p != nil {
		p.sent = time.Now()
	}
}

func (p *latencyProbe) reply(addr string, err error) {
	if p == nil {
		return
	}
	t, now := p.trace, time.Now()
	if p.queued.IsZero() {
		p.queued = now
	}
	if p.sent.IsZero() {
		p.sent = now
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	r := &t.event
	r.Branches++
	t.backendFailed = t.backendFailed || err != nil
	if now.Before(t.last) {
		return
	}
	t.last = now
	r.Slot = p.slot
	r.Backend = addr
	r.Route = p.queued.Sub(t.start).Microseconds()
	r.Queue = p.sent.Sub(p.queued).Microseconds()
	r.RoundTrip = now.Sub(p.sent).Microseconds()
}

// 调用方已等完 Batch，之后只有客户端输出路径还会访问该样本。
func (p *latencyProbe) ready(r *Request, typ redis.RespType) {
	if p == nil {
		return
	}
	t := p.trace
	t.ready = time.Now()
	event := &t.event
	event.DB = r.Database
	if op, ok := opTable[r.OpStr]; ok {
		event.Command = op.Name
	} else {
		event.Command = "(other)"
	}
	if t.last.IsZero() {
		event.Route = t.ready.Sub(t.start).Microseconds()
	} else {
		event.OrderedWait = t.ready.Sub(t.last).Microseconds()
	}
	switch {
	case r.commandBlocked:
		event.Outcome = "policy_denied"
	case r.SkipRedisErrorStats:
		event.Outcome = "rate_limited"
	case t.backendFailed:
		event.Outcome = "backend_io"
	case (typ == redis.TypeError || typ == redis.TypeBlobError) && event.Branches > 0:
		event.Outcome = "backend_error"
	case typ == redis.TypeError || typ == redis.TypeBlobError:
		event.Outcome = "local_error"
	case event.Branches == 0:
		event.Outcome = "local_ok"
	default:
		event.Outcome = "ok"
	}
}

func (t *latencyTrace) drop() {
	if t.export != nil {
		t.export.dropped.Add(1)
	}
	if t.business != nil {
		t.business.drop()
	}
	if t.run != nil {
		t.run.dropped.Add(1)
	}
	if t.detail != nil {
		t.detail.drop()
	}
}

func (t *latencyTrace) finish(now time.Time, failed bool) {
	if t.ready.IsZero() {
		t.drop()
		return
	}
	event := t.event
	if failed && !t.backendFailed {
		event.Outcome = "output_error"
		event.ErrorCode = "OUTPUT_IO"
	}
	event.At = now.UnixMilli()
	event.Write = now.Sub(t.ready).Microseconds()
	event.Total = now.Sub(t.start).Microseconds()
	if t.export != nil {
		t.export.submit(t.start, now, event)
	}
	if t.run != nil {
		t.recorder.add(t.run, event)
	}
	if t.detail != nil {
		t.detail.finish(event, t.start)
	}
	if t.business != nil {
		t.business.finish(event, now)
	}
}

// 经典模式在 Flush 后批量结算，Reactor 按 socket 已写出的字节数结算。
// 堆积时丢诊断样本并计数，不增加业务请求的等待或持有回复数据。
type latencyPending struct {
	bytes  uint64
	traces []*latencyTrace
}

func (q *latencyPending) push(p *latencyProbe, pending int) {
	if p == nil {
		return
	}
	if len(q.traces) >= latencyMaxPending {
		p.trace.drop()
		return
	}
	p.trace.endOffset = q.bytes + uint64(pending)
	q.traces = append(q.traces, p.trace)
}

func (q *latencyPending) flush(n int, failed bool) {
	if len(q.traces) == 0 {
		return
	}
	q.bytes += uint64(n)
	now := time.Now()
	i := 0
	for i < len(q.traces) && (failed || q.traces[i].endOffset <= q.bytes) {
		q.traces[i].finish(now, failed)
		q.traces[i] = nil
		i++
	}
	if i == len(q.traces) {
		q.traces = q.traces[:0]
		q.bytes = 0
	} else {
		q.traces = q.traces[i:]
	}
}

// 常规 Stats 只提供当前总延迟指标，不携带慢请求和明细。过期后立即撤下。
func (d *latencyRecorder) summary(now time.Time) *LatencyPercentiles {
	run := d.run.Load()
	if run == nil || !run.end.IsZero() && !now.Before(run.end) {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if run != d.run.Load() {
		return nil
	}
	epoch := now.Unix() / latencyPeriod
	var h LatencyHistogram
	for i := range d.windows {
		w := &d.windows[i]
		if w.epoch > epoch-latencyPeriods && w.epoch <= epoch {
			if total := w.data.Stages["total"]; total != nil {
				h.Merge(*total)
			}
		}
	}
	v := h.Summary()
	return &v
}
