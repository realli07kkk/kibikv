package topom

import (
	"strings"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

func TestTrafficAggregate(t *testing.T) {
	snap := &topoSnapshot{proxy: map[string]*models.Proxy{"a": {ProxyAddr: "one"}, "b": {ProxyAddr: "two"}}, slots: []*models.SlotMapping{{Id: 0, GroupId: 2}}}
	now := time.Now().UnixMilli()
	source := func() *proxy.TrafficSnapshot {
		count := proxy.TrafficCount{Reads: 90, StringReads: 90, MaxReply: 250}
		window := proxy.TrafficPeriod{Requests: 90, TrafficCount: count, Start: now / 1000}
		v := &proxy.TrafficSnapshot{TrafficPolicy: proxy.TrafficPolicy{SampleEvery: 1}, CaptureID: "one", Active: true, StartMS: now - 40000, EndMS: now,
			Slots:  []proxy.TrafficSlot{{Group: 2, TrafficCount: count}},
			Keys:   []proxy.TrafficKey{{ID: "abc", TrafficCount: count}},
			Totals: window, Series: []proxy.TrafficPeriod{window},
		}
		v.Slots[0].Latency.Observe(500)
		return v
	}
	views := map[string]*proxy.TrafficSnapshot{"a": source(), "b": source()}
	v := mergeTraffic(snap, views, 60, "one")
	if !v.Comparable || v.Active != 2 || v.Totals.Requests != 180 || len(v.Slots) != 1024 || v.Slots[0].P99US != 500 || v.Slots[0].Samples != 2 ||
		len(v.Keys) != 1 || v.Keys[0].Suggestion != "cache_candidate" || v.Keys[0].Group != 2 || v.Series[0].Reads != 180 {
		t.Fatal(v.Comparable, v.Totals, v.Keys)
	}
	views["a"].CaptureID = "previous"
	if v = mergeTraffic(snap, views, 60, "one"); v.Comparable || v.Totals.Reads != 90 {
		t.Fatal("mixed runs")
	}
	views["a"] = nil
	if v = mergeTraffic(snap, views, 60, "one"); v.Comparable || v.Responded != 1 {
		t.Fatal("partial")
	}
	views["a"] = source()
	views["a"].Slots[0].Group = 42
	if v = mergeTraffic(snap, views, 60, "one"); !v.TopologyChanged || v.Comparable {
		t.Fatal("changed group")
	}
	if topologyDigest(snap) == topologyDigest(&topoSnapshot{slots: snap.slots}) {
		t.Fatal("digest ignored proxies")
	}
}

func TestTrafficSuggestions(t *testing.T) {
	for _, tt := range []struct {
		count proxy.TrafficCount
		want  string
	}{
		{proxy.TrafficCount{Reads: 20, NilReads: 13}, "negative"},
		{proxy.TrafficCount{Reads: 1, MaxReply: 1 << 20}, "large_reply"},
		{proxy.TrafficCount{Writes: 53}, "split_writes"},
		{proxy.TrafficCount{Reads: 100, Hits: 99}, "cached"},
		{proxy.TrafficCount{Reads: 100, Errors: 99}, "errors"},
	} {
		if got := trafficSuggestion(proxy.TrafficKey{TrafficCount: tt.count}); got != tt.want {
			t.Fatal(got, tt.want)
		}
	}
}

func TestTrafficAPI(t *testing.T) {
	s := openTopom(t)
	defer s.Close()
	p, client := openProxy(t)
	defer client.Shutdown()
	contextCreateProxy(t, s, p)
	c := newApiClient(s)
	url := c.encodeURL("/api/topom/diagnostics/traffic/%s", c.xauth)
	var view TrafficView
	if err := rpc.ApiGetJson(url+"?window=31", &view); err == nil {
		t.Fatal("invalid window")
	}
	if err := rpc.ApiPutJson(url, map[string]int{"sample_every": 0}, &view); err == nil {
		t.Fatal("partial policy")
	}
	policy := proxy.TrafficPolicy{SampleEvery: 50, Seconds: 60}
	if err := rpc.ApiPutJson(url, policy, &view); err != nil || view.Active != 1 || view.SampleEvery != 50 || len(view.Slots) != 1024 {
		t.Fatal(err, view.Active, len(view.Slots))
	}
	if err := rpc.ApiGetJson(url+"?window=10", &view); err != nil || view.Window != 10 || !view.Comparable {
		t.Fatal(err, view.Proxies)
	}
	key := []byte("name\x00")
	id := proxy.TrafficFingerprint(s.traffic.salt, key)
	if s.checkTrafficKey(id, key) != nil || s.checkTrafficKey(id, []byte("other")) == nil {
		t.Fatal("mismatch")
	}
	if _, err := client.Traffic(&proxy.TrafficCapture{TrafficPolicy: policy, Salt: strings.Repeat("x", 64)}, 60); err == nil {
		t.Fatal("malformed salt")
	}
	if err := rpc.ApiPutJson(url, proxy.TrafficPolicy{}, &view); err != nil || view.Active != 0 || s.checkTrafficKey(id, key) == nil {
		t.Fatal(err, view.Active)
	}
}
