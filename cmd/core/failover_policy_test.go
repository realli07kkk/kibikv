package main

import (
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
)

func TestFailoverPolicy(t *testing.T) {
	var empty models.FailoverPolicy
	if empty.EffectiveMode() != models.FailoverOff {
		t.Fatal("legacy plan changed")
	}
	for _, v := range []struct {
		period string
		down   int
	}{{"", 50}, {"5", 50}, {"1s", 10}, {"500ms", 5}, {"50ms", 1}} {
		p, err := importHA(v.period, true)
		mustNode(t, err)
		p.Interval = "5s"
		x, err := p.Timings()
		mustNode(t, err)
		if x.DownSeconds != v.down || p.Mode != models.FailoverObserve || x.Probe > 200*time.Millisecond {
			t.Fatal(p, x)
		}
	}
	for _, p := range []models.FailoverPolicy{{Mode: "unrecognized"}, {Mode: "auto"}, {Mode: "auto", Fence: "server_fence", MaxDown: "10s", Drain: "2s"}, {Mode: "auto", Fence: "controlled_proxy", MaxDown: "10s", Drain: "2s"}, {Mode: "auto", Fence: models.ExternalFence, MaxDown: "1.2s", Drain: "5s"}, {Probe: "2s", Interval: "1s"}} {
		if _, err := p.Timings(); err == nil {
			t.Fatal("unsafe policy", p)
		}
	}
}
