package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/realli07kkk/kibikv/internal/oteltest"
	"github.com/realli07kkk/kibikv/pkg/telemetry"
)

func TestOTelConsoleRoutes(t *testing.T) {
	recv := oteltest.Start(t)
	p, err := telemetry.Open("console", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	h := observeConsole(p, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Traceparent") == "" {
			t.Error("missing traceparent")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	for _, path := range []string{"/list/", "/api/topom/model/private-auth?forward=private-route", "/console/private-action", "/private-file"} {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", path, nil))
	}
	p.Close()
	recv.Close()
	if recv.Contains("private-") {
		t.Fatal("leaked path")
	}
	for _, route := range []string{"/list", "/api/{path...}", "/console/{action}", "/"} {
		if recv.Spans["GET "+route] == nil {
			t.Error("missing route", route)
		}
	}
}
