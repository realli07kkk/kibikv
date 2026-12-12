package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

func TestDiagnosticErrorCodes(t *testing.T) {
	for msg, want := range map[string]string{"-WRONGTYPE unsafe\r\n": "WRONGTYPE", "-NOAUTH\r\n": "NOAUTH", "-ERR\r\n": "ERR", "-sensitive-secret\r\n": "OTHER", "-MOVED 123 secret\r\n": "MOVED", "-OOMX": "OTHER"} {
		if x := diagnosticErrorCode(nil, []byte(msg)); x != want {
			t.Fatal(x, want)
		}
	}
	data := NewLatencyData()
	for i := range 300 {
		data.observe(SlowRequest{Command: fmt.Sprint(i), ErrorCode: "ERR"})
	}
	copy := NewLatencyData()
	copy.Merge(data)
	var total uint64
	for cmd, m := range copy.Errors {
		if copy.Commands[cmd].Samples != m["ERR"] {
			t.Fatal(cmd, m)
		}
		total += m["ERR"]
	}
	if len(copy.Errors) > latencyMaxSeries+1 || total != 300 {
		t.Fatal(total)
	}
}

func TestDiagnosticErrorEngines(t *testing.T) {
	for _, reactor := range []bool{false, true} {
		for _, raw := range []bool{false, true} {
			t.Run(fmt.Sprintf("reactor=%v/raw=%v", reactor, raw), func(t *testing.T) {
				be := newReactorGateServer(t)
				be.set(func(a []string) *redis.Resp {
					if a[0] == "GET" {
						if a[1] == "secret-one" {
							return redis.NewErrorf("WRONGTYPE secret-one")
						}
						return redis.NewErrorf("secret-custom details")
					}
					return RespOK
				}, nil)
				d, addr := policyTestRouter(t, reactor, raw, be.Addr())
				d.latency.configure(LatencyPolicy{1, 1, 60}, time.Now())
				if e := d.applyPolicy("p", models.Policy{Kind: RateLimitPolicy, Revision: 1, Rules: json.RawMessage(`[{"id":"r","match":{"command":"SET"},"mode":"enforce","max_request":1}]`)}); e != nil {
					t.Fatal(e)
				}
				c := dialReactorTest(t, addr)
				c.send("GET", "secret-one")
				c.send("GET", "secret-two")
				c.send("SET", "secret", "data")
				c.send("SELECT", "100000")
				for range 4 {
					if !c.reply().IsError() {
						t.Fatal("expected error")
					}
				}
				for end := time.Now().Add(time.Second); d.latency.summary(time.Now()).Samples < 4 && time.Now().Before(end); {
					time.Sleep(time.Millisecond)
				}
				v := d.latency.snapshot(time.Now())
				x := v.Data.Errors
				if x["GET"]["WRONGTYPE"] != 1 || x["GET"]["OTHER"] != 1 || x["SET"]["RATE_LIMIT"] != 1 || x["SELECT"]["ERR"] != 1 {
					t.Fatal(x)
				}
				b, _ := json.Marshal(v)
				if bytes.Contains(b, []byte("secret")) {
					t.Fatal("raw error leaked")
				}
				d.latency.configure(LatencyPolicy{}, time.Now())
				if len(d.latency.snapshot(time.Now()).Data.Errors) != 0 {
					t.Fatal("did not reset")
				}
			})
		}
	}
}
