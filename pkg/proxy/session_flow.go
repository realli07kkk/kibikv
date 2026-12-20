package proxy

import (
	"cmp"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

type connectionFlow struct {
	io       redis.SocketBytes
	finished atomic.Int64
	seconds  [2]atomic.Uint64

	// 只有有序读循环会等待。先初始化通道，再发布非零目标。
	// 普通共享请求不分配通道，写循环也不需要持锁或等待接收者。
	waiting atomic.Int64
	wake    chan struct{}
	timer   *time.Timer
}

func (f *connectionFlow) notify() {
	select {
	case f.wake <- struct{}{}:
	default:
	}
}

func (f *connectionFlow) finish() {
	if n := f.finished.Add(1); n == f.waiting.Load() {
		f.notify()
	}
}

func (s *Session) markBroken() {
	s.broken.Set(true)
	if s.flow.waiting.Load() != 0 {
		s.flow.notify()
	}
}

// 独享连接不能越过共享连接上的前序请求。仍以按序完成计数为准，
// 注册后复查覆盖提前完成的窗口。迟到或合并的通知只会使读循环再检查一次。
func (s *Session) waitForPrevious(deadline time.Time) bool {
	f, previous := &s.flow, s.Ops.Load()-1
	if f.finished.Load() >= previous {
		return !s.stopping()
	}
	if f.wake == nil {
		f.wake = make(chan struct{}, 1)
	}
	f.waiting.Store(previous)
	defer f.waiting.Store(0)
	if f.finished.Load() >= previous {
		return !s.stopping()
	}
	if f.timer == nil {
		f.timer = time.NewTimer(time.Until(deadline))
	} else {
		f.timer.Reset(time.Until(deadline))
	}
	defer f.timer.Stop()
	for !s.stopping() {
		select {
		case <-f.wake:
			if f.finished.Load() >= previous {
				return !s.stopping()
			}
		case <-s.reactorDone:
			return false
		case <-f.timer.C:
			return false
		}
	}
	return false
}

// 单写者按完整命令计数。秒号和计数一起发布，读取方不会把空闲连接的旧桶当作新流量。
func (f *connectionFlow) start(sec int64) {
	cell := &f.seconds[sec&1]
	stamp := uint64(sec) << 32
	x := cell.Load()
	if x>>32 != stamp>>32 {
		x = stamp
	}
	if uint32(x) != ^uint32(0) {
		cell.Store(x + 1)
	}
}
func (f *connectionFlow) qps(now int64) int64 {
	sec := now - 1
	x := f.seconds[sec&1].Load()
	if x>>32 != uint64(uint32(sec)) {
		return 0
	}
	return int64(uint32(x))
}

type SessionMetrics struct {
	QPS            int64 `json:"qps"`
	Input          int64 `json:"input"`
	Output         int64 `json:"output"`
	Pending        int64 `json:"pending"`
	ReceivingBytes int64 `json:"receiving_bytes,omitempty"`
	RequestBytes   int64 `json:"request_bytes,omitempty"`
	BackendBytes   int64 `json:"backend_bytes,omitempty"`
	ReplyBytes     int64 `json:"reply_bytes,omitempty"`
}

func (m *SessionMetrics) add(x SessionMetrics) {
	m.QPS += x.QPS
	m.Input += x.Input
	m.Output += x.Output
	m.Pending += x.Pending
	m.ReceivingBytes += x.ReceivingBytes
	m.RequestBytes += x.RequestBytes
	m.BackendBytes += x.BackendBytes
	m.ReplyBytes += x.ReplyBytes
}
func (s *Session) metrics(now int64, requests int64) SessionMetrics {
	input := s.pipeline.input.Load()
	return SessionMetrics{
		ReceivingBytes: s.pipeline.receiving.Load(), RequestBytes: input,
		BackendBytes: min(input, max(0, s.pipeline.backend.Load())), ReplyBytes: s.pipeline.output.Load(),
		QPS: s.flow.qps(now), Input: s.flow.io.In.Load(), Output: s.flow.io.Out.Load(),
		Pending: max(0, requests-s.flow.finished.Load()),
	}
}
func (m SessionMetrics) by(sort string) int64 {
	switch sort {
	case "qps":
		return m.QPS
	case "bytes":
		return m.Input + m.Output
	case "pending":
		return m.Pending
	}
	return 0
}

type admissionSecond struct {
	time  int64
	total int
	ips   map[string]int
}
type admissionWindow struct {
	mu      sync.Mutex
	buckets [11]admissionSecond
}

func (w *admissionWindow) accepted(addr string, sec int64) {
	ip := sessionIP(addr)
	w.mu.Lock()
	defer w.mu.Unlock()
	b := &w.buckets[sec%11]
	if b.time != sec || b.ips == nil {
		*b = admissionSecond{time: sec, ips: make(map[string]int)}
	}
	b.total++
	if len(b.ips) >= 1024 && b.ips[ip] == 0 {
		ip = "(other)"
	}
	b.ips[ip]++
}

type SessionSource struct {
	IP    string `json:"ip"`
	Count int    `json:"count"`
}

// 最近十个完整秒，包含在采集前已经关闭的连接。
func (w *admissionWindow) snapshot(now int64) (int, []SessionSource) {
	counts := make(map[string]int)
	total := 0
	w.mu.Lock()
	for _, b := range w.buckets {
		if b.time >= now || b.time < now-10 {
			continue
		}
		total += b.total
		for ip, n := range b.ips {
			counts[ip] += n
		}
	}
	w.mu.Unlock()
	var ranks []SessionSource
	for ip, n := range counts {
		ranks = append(ranks, SessionSource{ip, n})
	}
	slices.SortFunc(ranks, func(a, b SessionSource) int { return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.IP, b.IP)) })
	return total, ranks[:min(len(ranks), 20)]
}
