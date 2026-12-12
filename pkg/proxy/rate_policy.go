package proxy

import (
	"cmp"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
	"github.com/realli07kkk/kibikv/pkg/utils/httpx"
)

type RateRule struct {
	RuleScope
	Match      RequestMatch `json:"match"`
	QPS        int64        `json:"qps,omitempty"`
	Burst      int64        `json:"burst,omitempty"`
	InputBPS   int64        `json:"input_bps,omitempty"`
	OutputBPS  int64        `json:"output_bps,omitempty"`
	MaxRequest int64        `json:"max_request,omitempty"`
}

const maxPolicyRules = 128
const maxOutputWait = 250 * time.Millisecond

type ratePolicy struct{ rules []*rateRule }

type rateRule struct {
	RateRule
	matcher                   requestMatcher
	mu                        sync.Mutex
	stats                     RuleCounters
	requests, ingress, egress policyBucket
}

// 复合条件先在同一把规则锁内检查再扣款。被尺寸或字节限制拒绝时不扣 QPS。
type policyBucket struct {
	rate, burst, available float64
	last                   time.Time
}

func newPolicyBucket(rate, burst int64) policyBucket {
	if burst == 0 {
		burst = rate
	}
	return policyBucket{float64(rate), float64(burst), float64(burst), time.Time{}}
}
func (b *policyBucket) refill(now time.Time) {
	if b.last.IsZero() {
		b.last = now
		return
	}
	if now.After(b.last) {
		b.available = min(b.burst, b.available+now.Sub(b.last).Seconds()*b.rate)
		b.last = now
	}
}

func compileRatePolicy(rules []byte) (*ratePolicy, error) {
	var specs []RateRule
	if err := httpx.DecodeStrictJSON(rules, &specs); err != nil {
		return nil, err
	}
	if len(specs) > maxPolicyRules {
		return nil, fmt.Errorf("too many rate rules")
	}
	seen := make(map[string]bool)
	p := &ratePolicy{}
	for i, s := range specs {
		if err := s.validate(seen); err != nil {
			return nil, fmt.Errorf("rule %d: %w", i+1, err)
		}
		matcher, err := compileMatch(s.Match)
		if err != nil {
			return nil, fmt.Errorf("rule %d: %w", i+1, err)
		}
		if s.QPS == 0 && s.Burst != 0 || s.QPS == 0 && s.InputBPS == 0 && s.OutputBPS == 0 && s.MaxRequest == 0 {
			return nil, fmt.Errorf("rule %d: missing limit or QPS", i+1)
		}
		for _, n := range []int64{s.QPS, s.Burst, s.InputBPS, s.OutputBPS, s.MaxRequest} {
			if n < 0 || n > 1<<40 {
				return nil, fmt.Errorf("rule %d: invalid limit", i+1)
			}
		}
		p.rules = append(p.rules, &rateRule{RateRule: s, matcher: matcher, stats: RuleCounters{ID: s.ID},
			requests: newPolicyBucket(s.QPS, s.Burst), ingress: newPolicyBucket(s.InputBPS, 0), egress: newPolicyBucket(s.OutputBPS, 0)})
	}
	slices.SortStableFunc(p.rules, func(a, b *rateRule) int { return cmp.Compare(b.Priority, a.Priority) })
	return p, nil
}

func (p *ratePolicy) install(d *Router, token string) {
	// 只为本节点安装目标规则。编辑其它规则不重置已有额度或统计。
	old := make(map[string]*rateRule)
	if prev := d.ratePolicy.Load(); prev != nil {
		for _, r := range prev.rules {
			old[r.ID] = r
		}
	}
	active := p.rules[:0]
	for _, r := range p.rules {
		if !r.applies(token) {
			continue
		}
		if prev := old[r.ID]; prev != nil && reflect.DeepEqual(prev.RateRule, r.RateRule) {
			r = prev
		}
		active = append(active, r)
	}
	p.rules = active
	if len(active) == 0 {
		d.ratePolicy.Store(nil)
	} else {
		d.ratePolicy.Store(p)
	}
}

func (p *ratePolicy) counters() []RuleCounters {
	out := make([]RuleCounters, 0, len(p.rules))
	for _, r := range p.rules {
		r.mu.Lock()
		x := r.stats
		if r.QPS > 0 {
			b := r.requests
			b.refill(time.Now())
			x.Remaining = &b.available
		}
		out = append(out, x)
		r.mu.Unlock()
	}
	return out
}

func (r *rateRule) allow(now time.Time, size int64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stats.Matched++
	r.stats.Input += uint64(size)
	if r.QPS > 0 {
		r.requests.refill(now)
	}
	if r.InputBPS > 0 {
		r.ingress.refill(now)
	}
	reject := r.MaxRequest > 0 && size > r.MaxRequest || r.QPS > 0 && r.requests.available < 1 || r.InputBPS > 0 && r.ingress.available < float64(size)
	if reject {
		if r.Mode == "observe" {
			r.stats.WouldReject++
			return true
		}
		r.stats.Rejected++
		return false
	}
	if r.QPS > 0 {
		r.requests.available--
	}
	if r.InputBPS > 0 {
		r.ingress.available -= float64(size)
	}
	return true
}

// 观察队列和执行队列分别按优先级首条命中。观察不会遮蔽任何执行规则。
func (p *ratePolicy) admit(f *requestFacts, now time.Time) bool {
	var observe, enforce *rateRule
	for _, rule := range p.rules {
		match := &enforce
		if rule.Mode == "observe" {
			match = &observe
		}
		if *match == nil && rule.active(now.Unix()) && rule.matcher.matches(f) {
			*match = rule
			if observe != nil && enforce != nil {
				break
			}
		}
	}
	if observe == nil && enforce == nil {
		return true
	}
	r := f.r
	n := r.inputSize()
	if observe != nil {
		observe.allow(now, n)
	}
	if enforce != nil && !enforce.allow(now, n) {
		return false
	}
	if observe != nil && observe.OutputBPS > 0 {
		r.observeOutput = observe
	}
	if enforce != nil && enforce.OutputBPS > 0 {
		r.limitOutput = enforce
	}
	return true
}

func (d *Router) allowRequest(s *Session, r *Request) bool {
	f := requestFacts{router: d, session: s, r: r}
	if d.audit.log != nil {
		d.audit.start(&f)
	}
	if t := d.trace.filter.Load(); t != nil {
		t.start(&f)
	}
	if p := d.commands.Load(); p != nil && !p.allow(&f, time.Now().Unix()) {
		r.commandBlocked = true
		r.Resp = redis.NewErrorf(commandDenied)
	} else if !d.qpsLimiter.Allow(redis.Now()) {
		r.Resp = redis.NewErrorf(qpsLimitExceededMessage)
	} else if p := d.ratePolicy.Load(); p != nil && !p.admit(&f, time.Now()) {
		r.Resp = redis.NewErrorf("ERR proxy rate limit exceeded")
	} else {
		if p := d.readPolicy.Load(); p != nil {
			p.selectRule(&f)
		}
		return true
	}
	r.SkipRedisErrorStats = true
	s.incrOpFails(r, nil)
	return false
}

// 不丢弃已执行请求的回复。输出为软上限，限制单次延迟和累计欠账，避免无限等待。
func (r *rateRule) delay(now time.Time, size int64) time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stats.Output += uint64(size)
	if !r.active(now.Unix()) {
		return 0
	}
	b := &r.egress
	b.refill(now)
	b.available -= float64(size)
	if b.available >= 0 {
		return 0
	}
	wait := -b.available / b.rate
	if wait > maxOutputWait.Seconds() {
		r.stats.Capped++
		wait = maxOutputWait.Seconds()
		b.available = -b.rate * wait
	}
	if r.Mode == "observe" {
		r.stats.WouldDelay++
		return 0
	}
	r.stats.Delayed++
	return time.Duration(wait * float64(time.Second))
}

func (r *Request) outputWait(size int64) time.Duration {
	now := time.Now()
	observe, limit := r.observeOutput, r.limitOutput
	r.observeOutput, r.limitOutput = nil, nil
	if observe != nil {
		observe.delay(now, size)
	}
	if limit != nil {
		return limit.delay(now, size)
	}
	return 0
}

func (r *Request) paceOutput(resp *redis.Resp, size int64) {
	if r.limitOutput == nil && r.observeOutput == nil {
		return
	}
	if resp != nil {
		size = mirrorRespSize(resp)
	}
	if delay := r.outputWait(size); delay > 0 {
		time.Sleep(delay)
	}
}

// 每条连接最多挂一个定时器。回调只投递唤醒，所有 ring 修改仍在 reactor 线程执行。
func (rt *reactor) paceOutput(c *reactorClient, s *pendingSlot) bool {
	if c.rateTimer != nil {
		return true
	}
	r := s.req
	if r == nil || r.limitOutput == nil && r.observeOutput == nil {
		return false
	}
	delay := r.outputWait(int64(len(s.out)))
	if delay <= 0 {
		return false
	}
	c.rateTimer = time.AfterFunc(delay, func() {
		if rt.stopFlag.Load() {
			return
		}
		rt.postCall(func() {
			if c.closed {
				return
			}
			c.rateTimer = nil
			rt.flushReady(c)
			rt.processClientInput(c)
		})
	})
	return true
}
