package alert

import (
	"encoding/json"
	"github.com/realli07kkk/kibikv/pkg/monitor"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestTemplateGuides(t *testing.T) {
	l := Links{Console: "https://control.example/sub/", Docs: "https://docs.example/v1", Grafana: "https://charts.example/ui/"}
	if err := l.Validate(); err != nil {
		t.Fatal(err)
	}
	used := map[string]bool{}
	for _, r := range templates() {
		a := Incident{ID: 1, RuleID: "changed", Resource: r.Scope + "/node:9&b=x", Metric: r.Metric, Since: 1000}
		key := r.Scope + "." + r.Metric
		if r.Event != "" {
			a.ID = 0
			a.Metric = r.Event
			key = "event." + r.Event
		}
		g := l.guide("a+b", a, 1100, &r)
		if guides[key].Title == "" || g == nil || g.Advice == "" || !strings.HasPrefix(g.Docs, l.Docs+"/docs/troubleshooting/") || !strings.HasPrefix(g.Console, l.Console+"#/a+b/") {
			t.Fatal(key, g)
		}
		used[key] = true
		if r.Event != "" {
			if g.Grafana != "" || g.Condition != "" {
				t.Fatal(key, g)
			}
			continue
		}
		u, err := url.Parse(g.Grafana)
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		if !strings.HasPrefix(u.Path, "/ui/d/kibikv-") || q.Get("viewPanel") == "" || q.Get("from") != "700000" || q.Get("to") != "1160000" || q.Get("var-product") != "a+b" || q.Has("b") || g.Condition == "" {
			t.Fatal(key, g)
		}
		if r.Scope != "cluster" && q.Get("var-"+r.Scope) != "node:9&b=x" {
			t.Fatal(g)
		}
	}
	if len(used) != len(guides) {
		t.Fatalf("unexpected orphan guide: %d for %d templates", len(guides), len(used))
	}
}

func TestAlertGuidesHistoryAndDelivery(t *testing.T) {
	dir := t.TempDir()
	channels := []Channel{{Name: "test", Type: "webhook", URL: "https://localhost/hook"}}
	e, err := OpenWithLinks(dir, "orders", time.Second, channels, Links{Grafana: "https://local/monitor"})
	if err != nil {
		t.Fatal(err)
	}
	r := templates()[0]
	r.For = 0
	r.Channels = []string{"test"}
	apply(t, e, Change{Op: "save", Rule: &r})
	f := monitor.NewFrame(700)
	f.Set("group/2", "memory_percent", 90)
	e.Observe(f)
	msg := (<-e.queue).record.Guide
	if !strings.Contains(msg.message(), "memory_percent ≥ 85") || msg.Page != "groups/2" || !strings.Contains(msg.Grafana, "var-group=2") {
		t.Fatal(msg)
	}
	v := e.View()
	if len(v.Active) != 1 || v.History[0].Guide.Condition != "" {
		t.Fatal(v)
	}
	data, _ := json.Marshal(e.state)
	if strings.Contains(string(data), "guide") || strings.Contains(string(data), "https://") {
		t.Fatal("derived links persisted")
	}
	next, err := Open(dir, "orders", time.Second, channels)
	if err != nil {
		t.Fatal(err)
	}
	if g := next.View().History[0].Guide; g.Grafana != "" || g.Docs != "" || g.Advice == "" {
		t.Fatal(g)
	}
	r.Metric = "custom_metric"
	apply(t, next, Change{Op: "save", Rule: &r})
	if g := next.View().History[1].Guide; g.Title != msg.Title || g.Condition != "" {
		t.Fatal(g)
	}
	f = monitor.NewFrame(800)
	f.Set("group/2", "custom_metric", 90)
	next.Observe(f)
	if g := next.View().History[0].Guide; g.Title != "自定义告警" {
		t.Fatal(g)
	}
}

func TestAlertLinkValidation(t *testing.T) {
	for _, raw := range []string{"https://a:pass@b", "//example.com", "javascript:payload", "https://a/?x=key", "https://a/#token", "http://localhost/%2e%2e/b", "https://a/%0ab", "https://a/\\b"} {
		if (Links{Docs: raw}).Validate() == nil {
			t.Fatal(raw)
		}
	}
}
