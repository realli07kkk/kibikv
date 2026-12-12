package proxy

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

func tracePolicy(m RequestMatch) TraceCapture {
	return TraceCapture{TracePolicy: TracePolicy{Operation: "start", TrafficPolicy: TrafficPolicy{1, 30}, Match: m}, Salt: strings.Repeat("ed", 32)}
}
func TestTracePipeline(t *testing.T) {
	for _, reactor := range []bool{false, true} {
		for _, raw := range []bool{false, true} {
			t.Run(fmt.Sprintf("reactor=%t/raw=%t", reactor, raw), func(t *testing.T) {
				a, b := newReactorGateServer(t), newReactorGateServer(t)
				for _, s := range []*reactorGateServer{a, b} {
					s.set(func(args []string) *redis.Resp {
						if args[0] == "MGET" {
							return redis.NewArray([]*redis.Resp{redis.NewBulkBytes([]byte("hidden-value"))})
						}
						return redis.NewBulkBytes([]byte("hidden-value"))
					}, nil)
				}
				var router *Router
				var addr string
				config := func(c *Config) {
					c.ProxyRawPassthrough = raw
					if raw {
						c.DiagnosticsSampleEvery = 1
						c.DiagnosticsSlowUS = 1
					}
				}
				if reactor {
					router = newReactorTestRouter(t, a.Addr(), config)
					_, addr = startReactorEngine(t, router, reactorOptions{})
				} else {
					cfg := newProxyConfig()
					config(cfg)
					s, x := openStartedProxy(t, cfg)
					defer s.Close()
					router, addr = s.router, x
				}
				one, two := "a-private", "b-private"
				fillReactorSlot(t, router, a.Addr(), one)
				fillReactorSlot(t, router, b.Addr(), two)
				pol := tracePolicy(RequestMatch{Key: two})
				if err := router.configureTrace(pol, time.Now()); err != nil {
					t.Fatal(err)
				}
				c := dialReactorTest(t, addr)
				batch := append(rawRespCommand("GET", one), rawRespCommand("GET", two)...)
				batch = append(batch, rawRespCommand("MGET", one, two)...)
				c.sendRaw(batch)
				for range 3 {
					if resp := c.reply(); resp.IsError() {
						t.Fatal(string(resp.Value))
					}
				}
				end := time.Now().Add(time.Second)
				for router.traceSnapshot(time.Now()).Accepted < 2 && time.Now().Before(end) {
					time.Sleep(time.Millisecond)
				}
				v := router.traceSnapshot(time.Now())
				if len(v.Records) != 2 || v.Selected != 2 || v.Dropped != 0 {
					t.Fatal(v)
				}
				m, g := v.Records[0], v.Records[1]
				if g.Command != "GET" || g.KeySlot != int(Hash([]byte(two))%MaxSlotNum) || g.KeyID == "" || m.KeyID != g.KeyID || m.Branches != 2 || m.KeyCount != 2 || m.Input <= g.Input || g.Output < 12 || g.SourceID == "" || m.ClientID != g.ClientID {
					t.Fatal(v)
				}
				bts, _ := json.Marshal(v)
				for _, x := range []string{"private", pol.Salt, "hidden-value", "127.0.0.1/32"} {
					if strings.Contains(string(bts), x) {
						t.Fatal("trace contains secret", x)
					}
				}
				if raw {
					if l := router.latency.summary(time.Now()); l == nil || l.Samples != 3 {
						t.Fatal("latency disrupted", l)
					}
				} else if router.latency.summary(time.Now()) != nil {
					t.Fatal("trace started latency")
				}
			})
		}
	}
}
func TestTraceFiltersExpiry(t *testing.T) {
	d := NewRouter(newProxyConfig())
	defer d.Close()
	s := &Session{Id: 7, peerIP: netip.MustParseAddr("192.0.2.99")}
	db := int32(2)
	p := tracePolicy(RequestMatch{Source: "192.0.2.0/24", User: "user", Command: "mget", DB: &db, KeyType: "glob", Key: "v*1", Access: "read"})
	p.ClientID = 7
	p.MinInput = 10
	p.MinOutput = 5
	p.ErrorsOnly = true
	now := time.Now()
	if err := d.configureTrace(p, now); err != nil {
		t.Fatal(err)
	}
	start := func(key string) *Request {
		r := &Request{OpStr: "MGET", Database: 2, SessionID: 7, Multi: redisMultiBulk("MGET", "first", key), ACLIdentity: &SessionACLIdentity{Username: "user", Password: []byte("secret")}}
		d.allowRequest(s, r)
		return r
	}
	finish := func(r *Request, at time.Time) {
		r.latency.readyResponse(r, redis.TypeError, nil, []byte("-WRONGTYPE secret\r\n"))
		r.latency.trace.finish(at, false)
	}
	if x := start("v-2"); x.latency != nil {
		t.Fatal("wrong match")
	}
	ok := start("v-1")
	ok.latency.readyResponse(ok, redis.TypeString, RespOK, nil)
	ok.latency.trace.finish(now.Add(time.Second), false)
	for i := range MaxTraceRecords + 1 {
		finish(start("v-1"), now.Add(time.Duration(i+1)*time.Millisecond))
	}
	finish(start("v-1"), now.Add(time.Minute))
	old := start("v-1")
	v := d.traceSnapshot(now.Add(time.Minute))
	if v.Active || v.Overwritten != 1 || v.Accepted != MaxTraceRecords+1 || v.Dropped != 1 || v.Records[0].ErrorCode != "WRONGTYPE" || v.Records[0].Sequence != MaxTraceRecords+1 {
		t.Fatal("ring, filtering, expiry")
	}
	if err := d.configureTrace(p, now); err != nil {
		t.Fatal(err)
	}
	finish(old, now.Add(time.Second))
	if n := d.traceSnapshot(now); n.Selected != 0 || n.Accepted != 0 || d.trace.pending.Load() != 0 {
		t.Fatal(n)
	}
	if d.configureTrace(TraceCapture{TracePolicy: TracePolicy{Operation: "stop", CaptureID: strings.Repeat("1", 32)}}, now) == nil {
		t.Fatal("stale stop")
	}
	if err := d.configureTrace(TraceCapture{TracePolicy: TracePolicy{Operation: "stop"}}, now); err != nil || d.trace.filter.Load() != nil || start("v-1").latency != nil {
		t.Fatal(err)
	}
	for _, m := range []RequestMatch{{}, {Command: "AUTH"}, {Command: "acl"}, {KeyType: "prefix"}, {Source: "*"}} {
		if err := tracePolicy(m).Validate(); err == nil {
			t.Fatal(m)
		}
	}
}
func TestTracePendingAndDrops(t *testing.T) {
	d := NewRouter(newProxyConfig())
	defer d.Close()
	p := tracePolicy(RequestMatch{Command: "GET"})
	if err := d.configureTrace(p, time.Now()); err != nil {
		t.Fatal(err)
	}
	sel := func() *Request {
		r := &Request{OpStr: "GET", Multi: redisMultiBulk("GET", "hidden")}
		d.allowRequest(&Session{}, r)
		return r
	}
	d.trace.pending.Store(maxTracePending)
	if r := sel(); r.latency != nil {
		t.Fatal("pending limit")
	}
	d.trace.pending.Store(0)
	r := sel()
	r.latency.trace.finish(time.Now(), false)
	if v := d.traceSnapshot(time.Now()); v.Dropped != 2 || d.trace.pending.Load() != 0 {
		t.Fatal(v)
	}
}
func BenchmarkTraceAdmission(b *testing.B) {
	d := NewRouter(newProxyConfig())
	defer d.Close()
	s := &Session{}
	r := &Request{OpStr: "GET", Multi: redisMultiBulk("GET", "a")}
	for _, mode := range []string{"disabled", "miss", "matched"} {
		b.Run(mode, func(b *testing.B) {
			if mode != "disabled" {
				p := tracePolicy(RequestMatch{Command: "SET"})
				if mode == "matched" {
					p.Match.Command = "GET"
				}
				if err := d.configureTrace(p, time.Now()); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportAllocs()
			for b.Loop() {
				d.allowRequest(s, r)
				if r.latency != nil {
					r.latency.readyResponse(r, redis.TypeString, RespOK, nil)
					r.latency.trace.finish(time.Now(), false)
					r.latency = nil
				}
			}
		})
	}
}

func TestTraceSnapshotDoesNotDropSamples(t *testing.T) {
	d := NewRouter(newProxyConfig())
	defer d.Close()
	if err := d.configureTrace(tracePolicy(RequestMatch{Command: "GET"}), time.Now()); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 4096 {
			r := &Request{OpStr: "GET", Multi: redisMultiBulk("GET", "key")}
			d.allowRequest(&Session{}, r)
			r.latency.readyResponse(r, redis.TypeString, RespOK, nil)
			r.latency.trace.finish(time.Now(), false)
		}
	}()
	for {
		v := d.traceSnapshot(time.Now())
		if v.Dropped != 0 {
			t.Errorf("snapshot caused drops %d", v.Dropped)
			<-done
			return
		}
		for i, x := range v.Records {
			if x.Sequence > v.Accepted || i > 0 && x.Sequence >= v.Records[i-1].Sequence {
				t.Error("unordered snapshot")
				<-done
				return
			}
		}
		select {
		case <-done:
			v = d.traceSnapshot(time.Now())
			if v.Accepted != 4096 || v.Overwritten != 4096-MaxTraceRecords || v.Dropped != 0 {
				t.Fatal(v.Accepted, v.Overwritten, v.Dropped)
			}
			return
		default:
			time.Sleep(10 * time.Microsecond)
		}
	}
}
