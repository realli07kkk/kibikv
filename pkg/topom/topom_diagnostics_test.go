package topom

import (
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

func TestLatencyMergeWeightsAndPartial(t *testing.T) {
	snap := &topoSnapshot{proxy: map[string]*models.Proxy{"a": {ProxyAddr: "one"}, "b": {ProxyAddr: "two"}}}
	makeSample := func(n int, us int64) *proxy.LatencySnapshot {
		d := proxy.NewLatencyData()
		h := new(proxy.LatencyHistogram)
		for range n {
			h.Observe(us)
		}
		d.Stages["total"] = h
		return &proxy.LatencySnapshot{LatencyPolicy: proxy.LatencyPolicy{SampleEvery: 1}, Data: d, Active: true}
	}
	samples := map[string]*proxy.LatencySnapshot{"a": makeSample(1000, 100), "b": makeSample(1, 50000)}
	v := clusterLatency(snap, samples, nil)
	if !v.Comparable || v.Stages["total"].P99 > 112 || v.Stages["total"].Samples != 1001 {
		t.Fatal(v)
	}
	samples["b"].SampleEvery = 100
	if clusterLatency(snap, samples, nil).Comparable {
		t.Fatal("unequal sample rate")
	}
	samples["b"] = nil
	v = clusterLatency(snap, samples, nil)
	if v.Comparable || v.Active != 1 || v.Responded != 1 || v.Proxies[1].Status != "unavailable" {
		t.Fatal(v)
	}
}

func TestLatencyAPILifecycle(t *testing.T) {
	s := openTopom(t)
	defer s.Close()
	p, client := openProxy(t)
	defer client.Shutdown()
	contextCreateProxy(t, s, p)
	c := newApiClient(s)
	url := c.encodeURL("/api/topom/diagnostics/latency/%s", c.xauth)
	var v LatencyView
	if err := rpc.ApiGetJson(c.encodeURL("/api/topom/diagnostics/latency/bad"), &v); err == nil {
		t.Fatal("xauth")
	}
	for _, body := range []any{map[string]int{"sample_every": 0}, proxy.LatencyPolicy{SampleEvery: 1, SlowUS: 3, Seconds: 3601}} {
		if err := rpc.ApiPutJson(url, body, &v); err == nil {
			t.Fatal("accepted malformed policy")
		}
	}
	policy := proxy.LatencyPolicy{SampleEvery: 1, SlowUS: 3, Seconds: 60}
	if err := rpc.ApiPutJson(url, policy, &v); err != nil || v.Active != 1 || len(v.Proxies) != 1 || v.Proxies[0].ExpiresAt < time.Now().Unix()+55 {
		t.Fatal(err, v)
	}
	if err := rpc.ApiGetJson(url, &v); err != nil || v.Active != 1 {
		t.Fatal(err, v)
	}
	if err := rpc.ApiPutJson(url, proxy.LatencyPolicy{}, &v); err != nil || v.Active != 0 {
		t.Fatal(err, v)
	}
	if _, err := proxy.NewApiClient(p.AdminAddr).Latency(nil); err == nil {
		t.Fatal("unprotected proxy endpoint")
	}
	if _, err := client.Latency(&proxy.LatencyPolicy{SampleEvery: 10}); err == nil {
		t.Fatal("unbounded run")
	}
	if snap, err := client.Latency(nil); err != nil || snap.Active {
		t.Fatal(err, snap)
	}
}

func TestLatencyErrorMerge(t *testing.T) {
	snap := &topoSnapshot{proxy: map[string]*models.Proxy{"a": {ProxyAddr: "one"}, "b": {ProxyAddr: "two"}, "old": {ProxyAddr: "legacy"}}}
	samples := make(map[string]*proxy.LatencySnapshot)
	for token := range snap.proxy {
		d := proxy.NewLatencyData()
		d.Commands["GET"] = &proxy.LatencyHistogram{Samples: 10}
		d.Errors["GET"] = map[string]uint64{"WRONGTYPE": 3}
		if token == "old" {
			d.Errors = nil
		}
		samples[token] = &proxy.LatencySnapshot{Active: true, Data: d}
	}
	v := clusterLatency(snap, samples, nil)
	if len(v.Errors) != 1 || v.ErrorSources != 2 || v.ErrorCounts["WRONGTYPE"] != 6 || v.Errors[0].Count != 6 || v.Errors[0].Samples != 20 ||
		v.Commands["GET"].Samples != 30 || v.Proxies[0].ErrorCounts["WRONGTYPE"] != 3 {
		t.Fatal(v)
	}
}
