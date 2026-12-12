package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

func TestLatencyBucketsAndWindow(t *testing.T) {
	var h LatencyHistogram
	for us := int64(0); us < 10000000; us = us + 1 + us/11 {
		var single LatencyHistogram
		single.Observe(us)
		h.Merge(single)
		got := h.Summary().Max
		if got != us || h.percentile(1000) != us {
			t.Fatal(us, got)
		}
	}
	h = LatencyHistogram{}
	for i := range 1000 {
		h.Observe(int64(i))
	}
	q := h.Summary()
	if q.Samples != 1000 || q.P50 < 499 || q.P50 > 560 || q.P95 < 949 || q.P99 < 989 || q.P999 < 998 {
		t.Fatal(q)
	}
	var d latencyRecorder
	if d.sample() != nil {
		t.Fatal("enabled by default")
	}
	start := time.Unix(1200, 0)
	p := LatencyPolicy{SampleEvery: 1, SlowUS: 5, Seconds: 120}
	d.configure(p, start)
	run := d.run.Load()
	for i := range 300 {
		d.add(run, SlowRequest{At: start.UnixMilli() + int64(i), Command: fmt.Sprint(i), Total: 10})
	}
	v := d.snapshot(start.Add(time.Second))
	if len(v.Data.Commands) > latencyMaxSeries+1 || len(v.Slow) != latencyMaxSlow || v.Slow[0].Command != "299" || v.Data.Stages["total"].Samples != 300 {
		t.Fatal(len(v.Data.Commands), len(v.Slow))
	}
	v.Data.Stages["total"].Counts[10] = 0
	if d.summary(start).P50 != 10 {
		t.Fatal("snapshot mutated recorder")
	}
	if v := d.snapshot(start.Add(time.Minute)); len(v.Slow) > 0 || len(v.Data.Commands) > 0 {
		t.Fatal("stale data")
	}
	d.add(run, SlowRequest{At: start.Add(119 * time.Second).UnixMilli(), Total: 7})
	if v := d.snapshot(start.Add(5 * time.Minute)); v.Active || len(v.Slow) != 1 || d.summary(start.Add(150*time.Second)) != nil {
		t.Fatal("expiry")
	}
	d.configure(p, start.Add(200*time.Second))
	d.add(run, SlowRequest{At: start.Add(time.Second * 201).UnixMilli(), Total: 8})
	if len(d.snapshot(start.Add(202*time.Second)).Slow) > 0 {
		t.Fatal("previous generation leaked")
	}
	d.configure(LatencyPolicy{}, start)
	if d.summary(start) != nil {
		t.Fatal("clear")
	}
	for _, p := range []LatencyPolicy{{1, 0, 60}, {0, 100, 10}, {-1, 1, 10}, {1, 1, 3601}, {1000001, 1, 30}, {1, 100000000, 60}} {
		if p.Validate() == nil {
			t.Fatal(p)
		}
	}
}

func TestLatencyClientOutputAndConcurrentBranches(t *testing.T) {
	var d latencyRecorder
	d.configure(LatencyPolicy{1, 1, 60}, time.Now())
	r := &Request{latency: d.sample(), OpStr: "secret-command"}
	sub := r.MakeSubRequest(8)
	var wg sync.WaitGroup
	for i := range sub {
		wg.Go(func() {
			p := sub[i].latency
			p.enqueue()
			p.send()
			p.reply("node", nil)
		})
	}
	wg.Wait()
	r.latency.ready(r, redis.TypeBulkBytes)
	var q latencyPending
	q.push(r.latency, 100)
	q.flush(99, false)
	if d.summary(time.Now()).Samples != 0 {
		t.Fatal("counted partial write")
	}
	q.flush(1, false)
	v := d.snapshot(time.Now())
	if len(v.Slow) != 1 || v.Slow[0].Branches != 8 || v.Slow[0].Command != "(other)" || v.Data.Stages["total"].Samples != 1 {
		t.Fatal(v.Slow)
	}
	for range latencyMaxPending + 1 {
		r.latency = d.sample()
		r.latency.ready(r, redis.TypeString)
		q.push(r.latency, 100)
	}
	q.flush(0, true)
	if v := d.snapshot(time.Now()); v.Dropped != 1 || v.Data.Outcomes["output_error"] != latencyMaxPending {
		t.Fatal(v.Dropped, v.Data.Outcomes)
	}
}

func TestLatencyPipeline(t *testing.T) {
	for _, reactor := range []bool{false, true} {
		for _, raw := range []bool{false, true} {
			t.Run(fmt.Sprintf("reactor=%t/raw=%t", reactor, raw), func(t *testing.T) {
				a, b := newReactorGateServer(t), newReactorGateServer(t)
				for _, s := range []*reactorGateServer{a, b} {
					s.set(func(args []string) *redis.Resp {
						if args[0] == "MGET" {
							return redis.NewArray([]*redis.Resp{redis.NewBulkBytes([]byte("value"))})
						}
						return redis.NewBulkBytes([]byte("value"))
					}, nil)
				}
				var router *Router
				var addr string
				config := func(c *Config) { c.DiagnosticsSampleEvery = 1; c.DiagnosticsSlowUS = 1; c.ProxyRawPassthrough = raw }
				if reactor {
					router = newReactorTestRouter(t, a.Addr(), config)
					_, addr = startReactorEngine(t, router, reactorOptions{})
				} else {
					cfg := newProxyConfig()
					config(cfg)
					s, proxyAddr := openStartedProxy(t, cfg)
					defer s.Close()
					router, addr = s.router, proxyAddr
				}
				keys := []string{"private-key-A", "private-key-B"}
				fillReactorSlot(t, router, a.Addr(), keys[0])
				fillReactorSlot(t, router, b.Addr(), keys[1])
				c := dialReactorTest(t, addr)
				cmd := append(rawRespCommand("GET", keys[0]), rawRespCommand("MGET", keys[0], keys[1])...)
				cmd = append(cmd, rawRespCommand("SELECT", "0")...)
				c.sendRaw(cmd)
				for range 3 {
					if resp := c.reply(); resp.IsError() {
						t.Fatalf("%s", resp.Value)
					}
				}
				deadline := time.Now().Add(time.Second)
				for router.latency.summary(time.Now()).Samples < 3 && time.Now().Before(deadline) {
					time.Sleep(time.Millisecond)
				}
				v := router.latency.snapshot(time.Now())
				if len(v.Slow) != 3 || v.Data.Stages["queue"].Samples != 2 || v.Data.Stages["write"].Samples != 3 || v.Slow[1].Branches != 2 || v.Slow[2].Backend != a.Addr() || v.Slow[2].Slot != int(Hash([]byte(keys[0]))%MaxSlotNum) {
					t.Fatalf("%+v", v.Slow)
				}
				payload, err := json.Marshal(v)
				if err != nil || bytes.Contains(payload, []byte("private-key")) {
					t.Fatal("unredacted arguments", err)
				}
			})
		}
	}
}

func BenchmarkLatencySampler(b *testing.B) {
	for _, n := range []int{0, 100, 1} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			var d latencyRecorder
			d.configure(LatencyPolicy{n, 5000, 0}, time.Now())
			r := &Request{OpStr: "GET"}
			b.ReportAllocs()
			for b.Loop() {
				if p := d.sample(); p != nil {
					p.enqueue()
					p.send()
					p.reply("backend", nil)
					p.ready(r, redis.TypeBulkBytes)
					p.trace.finish(time.Now(), false)
				}
			}
		})
	}
}
