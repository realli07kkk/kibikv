package proxy

import (
	"encoding/hex"
	"fmt"
	"math/rand/v2"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	MaxTraceRecords = 256
	maxTracePending = 2048
)

type TracePolicy struct {
	TrafficPolicy
	Operation  string       `json:"operation"`
	Match      RequestMatch `json:"match"`
	ClientID   int64        `json:"client_id,omitempty"`
	MinInput   int64        `json:"min_input,omitempty"`
	MinOutput  int64        `json:"min_output,omitempty"`
	MinUS      int64        `json:"min_us,omitempty"`
	ErrorsOnly bool         `json:"errors_only,omitempty"`
	CaptureID  string       `json:"capture_id,omitempty"`
}

func (p TracePolicy) Validate() error {
	if p.Operation == "stop" {
		if p.SampleEvery != 0 || p.Seconds != 0 {
			return fmt.Errorf("stop cannot start a capture")
		}
		if p.CaptureID != "" {
			if b, e := hex.DecodeString(p.CaptureID); e != nil || len(b) != 16 {
				return fmt.Errorf("invalid capture_id")
			}
		}
		return nil
	}
	if p.Operation != "start" || p.CaptureID != "" || p.SampleEvery == 0 || p.TrafficPolicy.Validate() != nil || p.ClientID < 0 || p.MinInput < 0 || p.MinOutput < 0 || p.MinUS < 0 {
		return fmt.Errorf("invalid trace, require sample_every 1-1000000 and seconds 10-3600")
	}
	m, err := compileMatch(p.Match)
	if err != nil {
		return err
	}
	if m.Command == "ACL" || m.Command != "" && opTable[m.Command].Flag.IsNotAllowed() && conditionalCommands[m.Command] == nil {
		return fmt.Errorf("unsupported trace command")
	}
	if p.Match == (RequestMatch{}) && p.ClientID == 0 && p.MinUS == 0 && p.MinInput == 0 && p.MinOutput == 0 && !p.ErrorsOnly {
		return fmt.Errorf("at least one trace filter required")
	}
	return nil
}

type TraceCapture struct {
	TracePolicy
	Salt string `json:"salt,omitempty"`
}

type TraceRecord struct {
	SlowRequest
	Sequence uint64 `json:"sequence"`
	ClientID int64  `json:"client_id,string"`
	User     string `json:"user"`
	SourceID string `json:"source_id,omitempty"`
	KeyID    string `json:"key_id,omitempty"`
	KeyCount int    `json:"key_count"`
	KeySlot  int    `json:"key_slot"`
	Group    int    `json:"group"`
	Input    int64  `json:"input"`
	Output   int64  `json:"output"`
}

type TraceSnapshot struct {
	TrafficPolicy
	CaptureID       string        `json:"capture_id,omitempty"`
	StartedAt       int64         `json:"started_at"`
	ExpiresAt       int64         `json:"expires_at"`
	Active          bool          `json:"active"`
	TopologyChanged bool          `json:"topology_changed"`
	Selected        uint64        `json:"selected"`
	Accepted        uint64        `json:"accepted"`
	Dropped         uint64        `json:"dropped"`
	Overwritten     uint64        `json:"overwritten"`
	Records         []TraceRecord `json:"records,omitempty"`
}

// 包含匹配条件的对象只在采集期间存在，不被样本或历史引用。
type traceFilter struct {
	run                *traceRun
	matcher            requestMatcher
	salt               [32]byte
	clientID, minInput int64
}
type traceRun struct {
	id                string
	policy            TrafficPolicy
	start, end        time.Time
	topo              uint64
	selected, dropped atomic.Uint64
	minUS, minOutput  int64
	errorsOnly        bool
}
type traceRecorder struct {
	filter  atomic.Pointer[traceFilter]
	pending atomic.Int64
	mu      sync.Mutex
	timer   *time.Timer
	window  atomic.Pointer[traceWindow]
}

// 快照只读原子发布的不可变记录，不与客户端的写回路径争锁。
// 在途样本只引用 run。替换批次后无需等旧请求完成即可回收旧环。
type traceWindow struct {
	run     *traceRun
	writer  sync.Mutex
	count   atomic.Uint64
	records [MaxTraceRecords]atomic.Pointer[TraceRecord]
}
type traceProbe struct {
	start    time.Time
	recorder *traceRecorder
	run      *traceRun
	record   TraceRecord
}

func (d *traceRecorder) reset() {
	d.filter.Store(nil)
	if d.timer != nil {
		d.timer.Stop()
		d.timer = nil
	}
	d.window.Store(nil)
}
func (d *traceRecorder) clear() { d.mu.Lock(); d.reset(); d.mu.Unlock() }
func (d *Router) configureTrace(p TraceCapture, now time.Time) error {
	if err := p.Validate(); err != nil {
		return err
	}
	rec := &d.trace
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if p.Operation == "stop" {
		if w := rec.window.Load(); p.CaptureID != "" && w != nil && p.CaptureID != w.run.id {
			return fmt.Errorf("trace has changed")
		}
		rec.reset()
		return nil
	}
	if len(p.Salt) != 64 {
		return fmt.Errorf("invalid trace salt")
	}
	var salt [32]byte
	if _, err := hex.Decode(salt[:], []byte(p.Salt)); err != nil {
		return fmt.Errorf("invalid trace salt")
	}
	matcher, err := compileMatch(p.Match)
	if err != nil {
		return err
	}
	rec.reset()
	period := time.Duration(p.Seconds) * time.Second
	run := &traceRun{id: TrafficFingerprint(salt, nil), policy: p.TrafficPolicy, start: now, end: now.Add(period), topo: d.topoVersion.Load(),
		minUS: p.MinUS, minOutput: p.MinOutput, errorsOnly: p.ErrorsOnly}
	rec.window.Store(&traceWindow{run: run})
	filter := &traceFilter{run: run, matcher: matcher, salt: salt, clientID: p.ClientID, minInput: p.MinInput}
	rec.filter.Store(filter)
	rec.timer = time.AfterFunc(period, func() {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		if w := rec.window.Load(); w != nil && w.run == run {
			rec.filter.Store(nil)
			rec.timer = nil
		}
	})
	return nil
}
func (d *Router) traceSnapshot(now time.Time) TraceSnapshot {
	w := d.trace.window.Load()
	if w == nil {
		return TraceSnapshot{}
	}
	run := w.run
	count := w.count.Load()
	n := min(uint64(MaxTraceRecords), count)
	v := TraceSnapshot{TrafficPolicy: run.policy, CaptureID: run.id, StartedAt: run.start.UnixMilli(), ExpiresAt: run.end.UnixMilli(),
		Active: now.Before(run.end), TopologyChanged: run.topo != d.topoVersion.Load(), Selected: run.selected.Load(), Accepted: count, Dropped: run.dropped.Load(), Overwritten: count - n}
	v.Records = make([]TraceRecord, 0, n)
	for i := range n {
		seq := count - i
		if p := w.records[(seq-1)%MaxTraceRecords].Load(); p != nil && p.Sequence == seq {
			v.Records = append(v.Records, *p)
		} else {
			// 读取期间越过环尾，被较新的写入覆盖。不得返回两个相同序号。
			v.Overwritten++
		}
	}
	return v
}

func (t *traceFilter) start(f *requestFacts) {
	r := f.r
	if r.OpStr == "HELLO" || r.OpStr == "AUTH" || r.OpStr == "ACL" || r.OpStr == "QUIT" || t.clientID != 0 && t.clientID != r.SessionID {
		return
	}
	run := t.run
	if n := run.policy.SampleEvery; n > 1 && rand.IntN(n) != 0 {
		return
	}
	now := time.Now()
	if !now.Before(run.end) {
		return
	}
	index := 0
	if !t.matcher.match(f, &index) {
		return
	}
	input := r.inputSize()
	if input < t.minInput {
		return
	}
	d := &f.router.trace
	run.selected.Add(1)
	if d.pending.Add(1) > maxTracePending {
		d.pending.Add(-1)
		run.dropped.Add(1)
		return
	}
	if r.latency == nil {
		r.latency = &latencyProbe{trace: &latencyTrace{start: now, event: SlowRequest{Slot: -1}}, slot: -1}
	}
	p := &traceProbe{recorder: d, run: run, start: now}
	r.latency.trace.detail = p
	v := &p.record
	v.ClientID = r.SessionID
	user := r.trafficUser()
	if len(user) > 256 {
		user = "(other)"
	}
	v.User = strings.Clone(user)
	if ip := f.sourceIP(); ip.IsValid() {
		v.SourceID = TrafficFingerprint(t.salt, append([]byte("ip:"), ip.AsSlice()...))
	}
	v.Input = input
	v.KeySlot = -1
	if !f.parsed {
		f.keys = r.keysForPolicy()
		f.parsed = true
	}
	if v.KeyCount = f.keys.n; v.KeyCount > 0 {
		key := f.keys.at(index)
		v.KeyID = TrafficFingerprint(t.salt, key)
		v.KeySlot = int(Hash(key) % MaxSlotNum)
		if st := f.router.slots[v.KeySlot].state.Load(); st != nil {
			v.Group = st.backendID
		}
	}
}

func (p *traceProbe) drop() {
	p.recorder.pending.Add(-1)
	p.run.dropped.Add(1)
}
func (p *traceProbe) finish(event SlowRequest, start time.Time) {
	// 不论普通延迟采样是否开启，条件追踪均从进入准入检查时计时。
	offset := max(int64(0), p.start.Sub(start).Microseconds())
	event.Total = max(0, event.Total-offset)
	event.Route = max(0, event.Route-offset)
	d, run := p.recorder, p.run
	d.pending.Add(-1)
	if event.At >= run.end.UnixMilli() {
		run.dropped.Add(1)
		return
	}
	if event.Total < run.minUS || p.record.Output < run.minOutput || run.errorsOnly && event.ErrorCode == "" {
		return
	}
	w := d.window.Load()
	if w == nil || w.run != run {
		return
	}
	if !w.writer.TryLock() {
		run.dropped.Add(1)
		return
	}
	defer w.writer.Unlock()
	p.record.SlowRequest = event
	seq := w.count.Load() + 1
	p.record.Sequence = seq
	w.records[(seq-1)%MaxTraceRecords].Store(&p.record)
	w.count.Store(seq)
}
