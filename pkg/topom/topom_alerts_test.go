package topom

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/alert"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

func TestAlertsAPI(t *testing.T) {
	cfg := *config
	cfg.AlertDirectory = t.TempDir()
	cfg.AlertsEnabled = true
	cfg.AlertChannels = []alert.Channel{{Name: "hooks", Type: "webhook", URL: "https://example.invalid/secret-token"}}
	if strings.Contains(cfg.String(), "secret-token") {
		t.Fatal("config leak")
	}
	s, err := New(newDiskClient(t), &cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.Start(false); err != nil {
		t.Fatal(err)
	}
	c := newApiClient(s)
	endpoint := c.encodeURL("/api/topom/alerts/%s", c.xauth)
	var v alert.View
	if rpc.ApiGetJson(c.encodeURL("/api/topom/alerts/bad"), &v) == nil {
		t.Fatal("xauth")
	}
	if err = rpc.ApiGetJson(endpoint, &v); err != nil || v.Status != "ready" || len(v.Templates) < 1 {
		t.Fatal(v, err)
	}
	for _, x := range []string{`{"op":"save","rule":{"id":"x","url":"http://example.org"}}`, `{"expected_revision":0,"op":"delete","id":"a","id":"b"}`} {
		if rpc.ApiPutJson(endpoint, json.RawMessage(x), &v) == nil {
			t.Fatal("bad input")
		}
	}
	rev := v.Revision
	req := alert.Change{Expected: &rev, Op: "save", Rule: &alert.Rule{ID: "disconnect", Severity: "info", Event: "disconnect"}}
	if err = rpc.ApiPutJson(endpoint, req, &v); err != nil {
		t.Fatal(err)
	}
	if rpc.ApiPutJson(endpoint, req, &v) == nil {
		t.Fatal("duplicate rev")
	}
	s.recordEvent("disconnect", "cluster/total", "test")
	s.captureHistory(time.Now())
	if err = rpc.ApiGetJson(endpoint, &v); err != nil || len(v.History) == 0 || v.History[0].Action != "event" || s.history.store.Load() != nil {
		t.Fatal(v, err)
	}
	b, _ := json.Marshal(v)
	if strings.Contains(string(b), "secret-token") {
		t.Fatal("secret leaked")
	}
}
