package proxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestInfluxSignedPauseFallback(t *testing.T) {
	writes := make(chan string, 12)
	unsigned := regexp.MustCompile(`runtime_gc_total_pausems=[0-9]+u`)
	signed := regexp.MustCompile(`runtime_gc_total_pausems=[0-9]+i`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || r.URL.Path != "/write" || r.URL.Query().Get("db") != "regression" {
			t.Errorf("bad request: %s, %v", r.URL, err)
		}
		writes <- strings.TrimSpace(string(body))
		if unsigned.Match(body) {
			http.Error(w, `{"error":"unable to parse 'codis_usage': invalid number"}`, http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	cfg := newProxyConfig()
	cfg.MetricsReportInfluxdbServer = srv.URL
	cfg.MetricsReportInfluxdbDatabase = "regression"
	cfg.MetricsReportInfluxdbPeriod.Set(time.Second)
	p, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	var first string
	for i, want := range []*regexp.Regexp{unsigned, signed, signed} {
		select {
		case got := <-writes:
			if !want.MatchString(got) {
				t.Fatalf("write %d: want %s, got %s", i, want, got)
			}
			if i == 0 {
				first = got
			}
			if i == 1 && unsigned.ReplaceAllString(first, "") != signed.ReplaceAllString(got, "") {
				t.Fatal("fallback changed tags, other fields or timestamp")
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("missing write %d", i)
		}
	}
}
