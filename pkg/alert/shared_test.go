package alert

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestSharedNotificationNoReplay(t *testing.T) {
	var sent, other atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/elsewhere" {
			other.Add(1)
			return
		}
		sent.Add(1)
		var body map[string]any
		if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&body) != nil || len(body) != 6 || body["scheduled_at"] != float64(99) {
			t.Error("unexpected task notification")
		}
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
			return
		}
		if r.URL.Path == "/reject" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	for _, path := range []string{"/redirect", "/reject", "/ok"} {
		c := Channel{Type: "webhook", URL: srv.URL + path}
		if c.SendTask(t.Context(), "id", 1, "health-01", "health", "succeeded", 99) != (path == "/ok") {
			t.Fatal(path)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if c.SendTask(ctx, "id", 1, "health-01", "health", "succeeded", 99) {
			t.Fatal("canceled delivery")
		}
	}
	if sent.Load() != 3 || other.Load() != 0 {
		t.Fatal(sent.Load(), other.Load())
	}
}
