package topom

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

func TestTraceWindowSkewAcrossAllProxies(t *testing.T) {
	s := openTopom(t)
	defer s.Close()
	now := time.Now().UnixMilli()
	for token, delta := range map[string]int64{"a": 0, "b": -2000, "c": 2000} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_ = json.NewEncoder(w).Encode(proxy.TraceSnapshot{
				TrafficPolicy: proxy.TrafficPolicy{SampleEvery: 1, Seconds: 60},
				CaptureID:     "run", Active: true, StartedAt: now + delta,
			})
		}))
		defer server.Close()
		contextCreateProxy(t, s, &models.Proxy{Token: token, AdminAddr: strings.TrimPrefix(server.URL, "http://")})
	}
	snap, err := s.readTopoSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	s.trace.capture, s.trace.topology = "run", topologyDigest(snap)
	v, err := s.requestTrace(nil)
	if err != nil || v.Active != 3 || v.Comparable {
		t.Fatalf("trace with 4s skew: %+v, %v", v, err)
	}
}

func TestTraceAPI(t *testing.T) {
	s := openTopom(t)
	defer s.Close()
	p, c := openProxy(t)
	defer c.Shutdown()
	p2, c2 := openProxy(t)
	defer c2.Shutdown()
	contextCreateProxy(t, s, p)
	contextCreateProxy(t, s, p2)
	a := newApiClient(s)
	path := a.encodeURL("/api/topom/diagnostics/trace/%s", a.xauth)
	var v traceView
	if rpc.ApiGetJson(a.encodeURL("/api/topom/diagnostics/trace/invalid"), &v) == nil {
		t.Fatal("xauth")
	}
	for _, body := range []string{`{}`, `{"operation":"start","sample_every":1,"seconds":100,"match":{"key":"x","key":"y"}}`, `{"operation":"stop","token":"unknown"}`} {
		if rpc.ApiPutJson(path, json.RawMessage(body), &v) == nil {
			t.Fatal(body)
		}
	}
	req := traceTarget{TracePolicy: proxy.TracePolicy{Operation: "start", TrafficPolicy: proxy.TrafficPolicy{Seconds: 60, SampleEvery: 2}, Match: proxy.RequestMatch{Key: "private-only"}}}
	if err := rpc.ApiPutJson(path, req, &v); err != nil || !v.Comparable || v.Active != 2 || v.CaptureID == "" {
		t.Fatal(err, v)
	}
	raw, _ := json.Marshal(v)
	if strings.Contains(string(raw), "private-only") {
		t.Fatal("key disclosed")
	}
	req.Token = p.Token
	if err := rpc.ApiPutJson(path, req, &v); err != nil || v.Comparable || v.Active != 2 {
		t.Fatal(err, v)
	}
	if err := c2.Shutdown(); err != nil {
		t.Fatal(err)
	}
	var partial traceView
	if err := rpc.ApiGetJson(path, &partial); err != nil || partial.Responded != 1 || partial.Comparable {
		t.Fatal(err, partial)
	}
	stop := traceTarget{Token: p.Token, TracePolicy: proxy.TracePolicy{Operation: "stop", CaptureID: v.CaptureID}}
	if err := rpc.ApiPutJson(path, stop, &v); err != nil || v.Active != 0 {
		t.Fatal(err, v)
	}
}
