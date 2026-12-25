package coreclient

import (
	"encoding/json"
	"github.com/google/uuid"
	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/models"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestUnknownOnlyQueriesReceipt(t *testing.T) {
	for _, mode := range []string{"lost", "truncated", "conflict", "not_found", "forward_unknown", "move_copy", "move_committed", "move_review"} {
		t.Run(mode, func(t *testing.T) {
			root := consoleauth.NewKey()
			verifier := consoleauth.Verifier{Root: root}
			sign := func(r *http.Request) error {
				return root.Derive(consoleauth.CLI).Sign(r, consoleauth.Identity{Role: consoleauth.CLI, User: consoleauth.CLI}, time.Now())
			}
			var writes, queries atomic.Int32
			var op atomic.Value
			path := "/clusters/orders/api/topom/group/create/auth/1"
			action, state := "group/create", "committed"
			if strings.HasPrefix(mode, "move_") {
				action = "slot-move"
				state = map[string]string{"move_copy": models.MoveCopy, "move_committed": models.MoveDone, "move_review": "review_restoring"}[mode]
				path = "/clusters/orders/api/topom/slot-move/auth"
			}
			first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if _, ok := verifier.Verify(r, time.Now()); !ok || r.Method != "PUT" || r.URL.Path != path || r.Header.Get(consoleauth.HopHeader) != "" {
					t.Error("invalid first request")
				}
				id := r.Header.Get(consoleauth.OperationHeader)
				if uuid.Validate(id) != nil {
					t.Error("missing operation id")
				}
				op.Store(id)
				writes.Add(1)
				if mode == "forward_unknown" {
					w.Header().Set("X-Kibikv-Outcome", "unknown")
					w.WriteHeader(503)
					return
				}
				if mode == "truncated" {
					w.Header().Set(consoleauth.OperationHeader, id)
					w.Header().Set("Content-Length", "200")
					io.WriteString(w, "{")
					return
				}
				conn, _, _ := w.(http.Hijacker).Hijack()
				conn.Close()
			}))
			defer first.Close()
			second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" {
					writes.Add(1)
					w.WriteHeader(400)
					return
				}
				id := op.Load().(string)
				if _, ok := verifier.Verify(r, time.Now()); !ok || r.URL.Path != "/clusters/orders/api/v1/operations/"+id || r.Header.Get(consoleauth.OperationHeader) != "" {
					t.Error("unsigned or wrong receipt")
				}
				queries.Add(1)
				if mode == "not_found" {
					w.WriteHeader(404)
					return
				}
				digest := consoleauth.OperationDigest("PUT", path, nil)
				if mode == "conflict" {
					digest = "different"
				}
				json.NewEncoder(w).Encode(models.OperationReceipt{ClusterIdentity: models.ClusterIdentity{Name: "orders"}, ID: id, Action: action, State: state, Revision: 27, Digest: digest})
			}))
			defer second.Close()
			tr, err := New(nil, first.Listener.Addr().String()+","+second.Listener.Addr().String(), sign)
			if err != nil {
				t.Fatal(err)
			}
			tr.next = 0
			r, _ := http.NewRequest("PUT", first.URL+path, nil)
			r.Header.Set(consoleauth.HopHeader, "untrusted")
			resp, err := tr.RoundTrip(r)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			want := 200
			if mode == "not_found" || mode == "conflict" {
				want = 503
			}
			if action == "slot-move" {
				var got models.OperationReceipt
				if err := json.NewDecoder(resp.Body).Decode(&got); err != nil || got.ID != op.Load() || got.State != state || got.Action != action {
					t.Fatal("lost slot move receipt", got, err)
				}
			}

			if writes.Load() != 1 || queries.Load() != 1 || resp.StatusCode != want || resp.Header.Get(consoleauth.OperationHeader) != op.Load() {
				t.Fatal(writes.Load(), queries.Load(), resp.StatusCode, resp.Header)
			}
		})
	}
}

func TestAddressPoolRevisionAndTLS(t *testing.T) {
	for _, bad := range []string{"", "a:0", "user@a:80", "https://a:80", "x:2,,a:3", "a:2/clusters/c"} {
		if _, err := Endpoints(bad); err == nil {
			t.Fatal("accepted", bad)
		}
	}
	var calls atomic.Int32
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i := calls.Add(1)
		if i == 1 {
			w.Header().Set("X-Kibikv-Revision", "91")
		}
		if i == 2 && r.Header.Get(consoleauth.RevisionHeader) != "91" {
			t.Error("lost read lower bound")
		}
		if i == 3 && r.Header.Get(consoleauth.RevisionHeader) != "" {
			t.Error("cross-cluster revision")
		}
		if r.Host != r.Header.Get("Signed-For") {
			t.Error("host signature stale")
		}
	})
	server := httptest.NewServer(handler)
	defer server.Close()
	dead := httptest.NewServer(handler)
	dead.Close()
	sign := func(r *http.Request) error { r.Header.Set("Signed-For", r.Host); return nil }
	pool, err := New(nil, dead.Listener.Addr().String()+","+server.Listener.Addr().String(), sign)
	if err != nil {
		t.Fatal(err)
	}
	pool.next = 0
	for _, name := range []string{"a", "a", "b"} {
		r, _ := http.NewRequest("GET", dead.URL+"/clusters/"+name+"/topom/model", nil)
		res, err := pool.RoundTrip(r)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
	}
	if calls.Load() != 3 || len(pool.Hosts) != 2 {
		t.Fatal("endpoint removed")
	}
	bad := httptest.NewTLSServer(handler)
	defer bad.Close()
	pool, err = New(nil, strings.Join([]string{bad.Listener.Addr().String(), server.Listener.Addr().String()}, ","), sign)
	if err != nil {
		t.Fatal(err)
	}
	pool.next = 0
	r, _ := http.NewRequest("GET", bad.URL+"/clusters/a/topom/model", nil)
	if _, err = pool.RoundTrip(r); err == nil || calls.Load() != 3 {
		t.Fatal("unverified certificate accepted")
	}
}
