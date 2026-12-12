package proxy

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

func TestRatePolicyValidation(t *testing.T) {
	bad := []string{"null", "{}", "[null]", "[{}]", `[{"id":"abc","mode":"observe","qps":0}]`}
	for _, field := range []string{`"id":"a"`, `"mode":"invalid"`, `"QPS":2`, `"qpps":2`, `"targets":["bad token"]`, `"burst":-1`, `"starts_at":5,"expires_at":4`, `"match":{"access":"x"}`, `"match":{"slot":1024}`, `"match":{"source":"1.2.3.4/24"}`, `"match":{"user":null}`, `"match":{"cmd":"GET"}`, `"match":{"key":"*a*","key_type":"glob"}`} {
		bad = append(bad, `[{"id":"a","qps":2,"mode":"observe",`+field+`}]`)
	}
	for _, x := range bad {
		if _, e := compileRatePolicy([]byte(x)); e == nil {
			t.Fatal("accepted", x)
		}
	}
}

func TestRatePolicyCombined(t *testing.T) {
	d := new(Router)
	k := "doc:{one}:id"
	slot := int(Hash([]byte(k)) % MaxSlotNum)
	d.slots[slot].state.Store(&slotState{backendID: 7})
	rules := fmt.Sprintf(`[
        {"id":"fallback","mode":"enforce","qps":100},
        {"id":"audit","mode":"observe","max_request":1,"priority":3},
        {"id":"guard","mode":"enforce","priority":2,"starts_at":10,"expires_at":12,"match":{"source":"192.0.2.0/24","db":3,"user":"writer","command":"mset","access":"write","key_type":"glob","key":"doc:*:id","slot":%d,"group":7},"qps":2,"burst":1}
    ]`, slot)
	p, e := compileRatePolicy([]byte(rules))
	if e != nil {
		t.Fatal(e)
	}
	f := requestFacts{router: d, ip: netip.MustParseAddr("192.0.2.4"), r: &Request{OpStr: "MSET", Database: 3, OpFlag: FlagWrite, ACLIdentity: &SessionACLIdentity{Username: "writer"}, Multi: redisMultiBulk("MSET", "else", "x", k, "z")}}
	for i, want := range []bool{true, true, false, true, true} {
		at := []int64{9000, 10000, 10000, 10500, 12000}[i]
		if p.admit(&f, time.UnixMilli(at)) != want {
			t.Fatal(i)
		}
	}
	v := p.counters()
	if v[0].WouldReject != 5 || v[0].Rejected != 0 || v[1].Rejected != 1 || v[1].Matched != 3 || v[2].Matched != 2 {
		t.Fatal(v)
	}
	f.r.Multi = redisMultiBulk("MSET", "doc:{x}:id", "other", "bad:{one}", k)
	f.parsed = false
	if p.rules[1].matcher.matches(&f) {
		t.Fatal("combined two keys or treated value as key")
	}
	f.r.Multi = redisMultiBulk("MSET", "foo", "1", k, "2")
	f.parsed = false
	f.r.ACLIdentity.Username = "reader"
	if p.rules[1].matcher.matches(&f) {
		t.Fatal("ACL bypass")
	}
	f.r.ACLIdentity.Username = "writer"
	f.ip = netip.MustParseAddr("192.0.3.1")
	if p.rules[1].matcher.matches(&f) {
		t.Fatal("IP bypass")
	}
}

func TestRatePolicyUpdates(t *testing.T) {
	d := new(Router)
	f := requestFacts{r: &Request{OpStr: "GET", rawRequest: true, RawKey: []byte{0, 1}}}
	p := models.Policy{Kind: RateLimitPolicy, Revision: 3, Rules: json.RawMessage(`[{"mode":"enforce","targets":["p"],"id":"a","qps":1,"match":{"key_base64":true,"key":"AAE="}}]`)}
	if e := d.applyPolicy("p", p); e != nil {
		t.Fatal(e)
	}
	now := time.Now()
	if !d.ratePolicy.Load().admit(&f, now) {
		t.Fatal("initial")
	}
	if e := d.applyPolicy("p", p); e != nil || d.ratePolicy.Load().admit(&f, now) {
		t.Fatal(e, "replayed quota")
	}
	p.Revision++
	p.Rules = json.RawMessage(strings.TrimSuffix(string(p.Rules), "]") + `,{"mode":"enforce","targets":["other"],"id":"b","qps":9}]`)
	if e := d.applyPolicy("p", p); e != nil || d.ratePolicy.Load().admit(&f, now) {
		t.Fatal(e, "unrelated edit")
	}
	if v := d.policyStatus(p.Kind); len(v.Counters) != 1 || v.Counters[0].Rejected != 2 {
		t.Fatal(v)
	}
	p.Rules = json.RawMessage("[]")
	if d.applyPolicy("p", p) == nil {
		t.Fatal("conflict")
	}
	p.Revision--
	if d.applyPolicy("p", p) == nil {
		t.Fatal("stale")
	}
	p.Revision += 2
	if e := d.applyPolicy("p", p); e != nil || d.ratePolicy.Load() != nil {
		t.Fatal(e)
	}
}

func TestRatePolicyBuckets(t *testing.T) {
	now := time.Now()
	p, e := compileRatePolicy([]byte(`[{"id":"r","mode":"enforce","qps":3,"input_bps":100,"max_request":60,"output_bps":100}]`))
	if e != nil {
		t.Fatal(e)
	}
	r := p.rules[0]
	if r.allow(now, 61) || !r.allow(now, 55) || r.allow(now, 46) || !r.allow(now, 44) || !r.allow(now, 1) || r.allow(now, 1) {
		t.Fatal(r.stats)
	}
	if r.delay(now, 100) != 0 || r.delay(now, 10) != 100*time.Millisecond || r.delay(now, 100) > maxOutputWait || r.stats.Capped != 1 {
		t.Fatal(r.stats)
	}
	if r.delay(now.Add(time.Second), 1) != 0 {
		t.Fatal("did not recover")
	}
	var n atomic.Int64
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			if r.allow(now.Add(time.Second), 2) {
				n.Add(1)
			}
		})
	}
	wg.Wait()
	if n.Load() != 3 {
		t.Fatal(n.Load())
	}
}

func policyTestRouter(t *testing.T, reactor, raw bool, backend string) (*Router, string) {
	t.Helper()
	configure := func(c *Config) { c.ProxyRawPassthrough = raw; c.BackendNumberDatabases = 1 }
	if reactor {
		d := newReactorTestRouter(t, backend, configure)
		_, addr := startReactorEngine(t, d, reactorOptions{})
		return d, addr
	}
	cfg := newProxyConfig()
	configure(cfg)
	cfg.ProxyAddr = "127.0.0.1:0"
	s, addr := openStartedProxy(t, cfg)
	t.Cleanup(func() { s.Close() })
	for i := range MaxSlotNum {
		if e := s.router.FillSlot(&models.Slot{Id: i, BackendAddr: backend, ForwardMethod: models.ForwardSync}); e != nil {
			t.Fatal(e)
		}
	}
	return s.router, addr
}

func TestRatePolicyEngines(t *testing.T) {
	for _, reactor := range []bool{false, true} {
		for _, raw := range []bool{false, true} {
			t.Run(fmt.Sprintf("reactor=%v/raw=%v", reactor, raw), func(t *testing.T) {
				be := newReactorGateServer(t)
				be.set(func(a []string) *redis.Resp {
					if a[0] == "GET" {
						return redis.NewBulkBytes([]byte(a[1]))
					}
					return RespOK
				}, nil)
				d, addr := policyTestRouter(t, reactor, raw, be.Addr())
				p := models.Policy{Kind: RateLimitPolicy, Revision: 1, Rules: json.RawMessage(`[
                    {"id":"deny","mode":"enforce","match":{"source":"127.0.0.1","key":"secret:","key_type":"prefix"},"max_request":1},
                    {"id":"delay","mode":"enforce","match":{"command":"SET"},"output_bps":1}
                ]`)}
				if e := d.applyPolicy("p", p); e != nil {
					t.Fatal(e)
				}
				a := dialReactorTest(t, addr)
				start := time.Now()
				a.send("SET", "ok", "value")
				a.send("GET", "secret:a")
				a.send("MSET", "safe", "v", "secret:b", "x")
				a.send("GET", "safe")
				for i, want := range []string{"OK", "ERR proxy rate limit exceeded", "ERR proxy rate limit exceeded", "safe"} {
					if got := a.replyValue(); got != want {
						t.Fatal(i, got, want)
					}
				}
				if time.Since(start) < 180*time.Millisecond {
					t.Fatal("reply not delayed")
				}
				for _, a := range be.commands() {
					if a[0] == "MSET" || len(a) > 1 && strings.HasPrefix(a[1], "secret:") {
						t.Fatal("backend received rejected key", a)
					}
				}
				v := d.policyStatus(p.Kind)
				if v.Counters[0].Rejected != 2 || v.Counters[1].Delayed != 1 {
					t.Fatal(v)
				}
			})
		}
	}
}

func BenchmarkRatePolicy(b *testing.B) {
	for _, on := range []bool{false, true} {
		b.Run(fmt.Sprint(on), func(b *testing.B) {
			d := new(Router)
			if on {
				p, err := compileRatePolicy([]byte(`[{"id":"sample","mode":"observe","match":{"key":"k","key_type":"prefix"},"qps":10000}]`))
				if err != nil {
					b.Fatal(err)
				}
				p.install(d, "a")
			}
			r := &Request{OpStr: "GET", Multi: redisMultiBulk("GET", "key")}
			b.ReportAllocs()
			for b.Loop() {
				d.allowRequest(nil, r)
			}
		})
	}
}
