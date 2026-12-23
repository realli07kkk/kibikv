package consoleauth

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func request(method, path, body string) *http.Request {
	r, err := http.NewRequest(method, "http://node"+path, strings.NewReader(body))
	if err != nil {
		panic(err)
	}
	return r
}

func TestConsoleRoleMatrix(t *testing.T) {
	for _, x := range []struct {
		method, path string
		granted      []string
	}{
		{"GET", "/topom", []string{Admin, DBA, Reader, Auditor, Operator, CLI}},
		{"GET", "/api/topom/diagnostics/valkey/test", []string{Admin, Operator, DBA, Reader, CLI}},
		{"GET", "/api/topom/diagnostics/latency/test", []string{Admin, Operator, DBA, Reader, CLI}},
		{"GET", "/api/topom/audit/key", []string{Admin, Auditor, CLI}},
		{"GET", "/api/topom/acl/key", []string{Admin, CLI}},
		{"PUT", "/api/topom/slots/inspect/key", []string{Admin, DBA, CLI}},
		{"PUT", "/api/topom/slots/async/key", []string{Admin, DBA, CLI}},
		{"GET", "/api/topom/acl/inspect/key", []string{Admin, CLI}},
		{"GET", "/api/topom/acl/log/key", []string{Admin, CLI}},
		{"PUT", "/api/topom/acl/repair/key", []string{Admin, CLI}},
		{"GET", "/api/topom/parameters/key", []string{Admin, DBA, Operator, CLI}},
		{"PUT", "/api/topom/parameters/key", []string{Admin, CLI}},
		{"GET", "/api/topom/parameters/valkey/key", []string{Admin, DBA, Operator, CLI}},
		{"PUT", "/api/topom/parameters/valkey/key", []string{Admin, CLI}},
		{"GET", "/api/topom/parameters/tls/key", []string{Admin, DBA, Operator, CLI}},
		{"PUT", "/api/topom/parameters/tls/key", []string{Admin, CLI}},
		{"GET", "/api/topom/parameters/functions/key", []string{Admin, DBA, Operator, CLI}},
		{"PUT", "/api/topom/parameters/functions/key", []string{Admin, CLI}},
		{"GET", "/api/topom/tasks/key", []string{Admin, DBA, Operator, CLI}},
		{"PUT", "/api/topom/tasks/key", []string{Admin, CLI}},
		{"GET", "/api/topom/monitor/balance/key", []string{Admin, Reader, Operator, DBA, CLI}},
		{"PUT", "/api/topom/slots/smart-balance/key", []string{Admin, DBA, CLI}},
		{"GET", "/api/topom/health/key", []string{Admin, Operator, Reader, Auditor, DBA, CLI, HA}},
		{"PUT", "/api/topom/group/promote/key/1/node", []string{Admin, DBA, CLI, HA}},
		{"PUT", "/api/topom/group/failover/key", []string{Admin, DBA, CLI}},
		{"GET", "/api/topom/group/capabilities/key", []string{Admin, DBA, CLI}},
		{"PUT", "/api/topom/proxy/online/key/node", []string{Admin, DBA, CLI, Proxy}},
		{"PUT", "/api/topom/proxy/stopped/key", []string{Proxy}},
		{"PUT", "/api/topom/hot-key-cache/invalidate/key", []string{CLI, Proxy}},
		{"PUT", "/api/topom/diagnostics/sessions/close/key", []string{Admin, CLI, Operator}},
		{"PUT", "/api/topom/slots/rebalance/key/1", []string{Admin, CLI, DBA}},
		{"PUT", "/api/topom/acl/key", []string{Admin, CLI}},
		{"PUT", "/api/topom/shutdown/key", []string{Admin, CLI}},
		{"POST", "/api/topom/rdb-analysis/upload/key", []string{Admin, DBA, CLI}},
		{"GET", "/api/topom/stats/../../debug/pprof", nil},
		{"GET", "/api/topom/stats%2Fother", nil},
		{"GET", "/debug/pprof/", nil},
		{"PUT", "/api/topom/model", nil},
	} {
		for _, role := range []string{Reader, Operator, DBA, Auditor, Admin, HA, CLI, Proxy, "", "root"} {
			want := false
			for _, val := range x.granted {
				if val == role {
					want = true
				}
			}
			if got := Allowed(role, request(x.method, x.path, "")); got != want {
				t.Fatalf("%s %s %s got %t", role, x.method, x.path, got)
			}
		}
	}
}

func TestConsoleProofIntegrityAndReplay(t *testing.T) {
	now := time.Now()
	root := NewKey()
	actor := Identity{Role: Operator, User: "ops", Product: "orders"}
	path := "/api/topom/policies/auth/rate-limit?forward=orders"
	sign := func() *http.Request {
		r := request("PUT", path, `{"limit":1}`)
		if err := root.Derive(actor.Role).Sign(r, actor, now); err != nil {
			t.Fatal(err)
		}
		return r
	}
	v := &Verifier{Root: root, Product: "orders"}
	r := sign()
	if id, ok := v.Verify(r, now); !ok || id != actor {
		t.Fatal(id, ok)
	}
	if _, ok := v.Verify(r, now); ok {
		t.Fatal("replayed request")
	}
	data, _ := io.ReadAll(r.Body)
	if string(data) != `{"limit":1}` {
		t.Fatal("body consumed")
	}
	for _, edit := range []func(*http.Request){
		func(r *http.Request) { r.Method = "GET" },
		func(r *http.Request) { r.Body = io.NopCloser(bytes.NewBufferString(`{"limit":2}`)) },
		func(r *http.Request) { r.URL.RawQuery = "forward=other" },
		func(r *http.Request) { r.URL.Path = "/api/topom/alerts/key" },
		func(r *http.Request) { r.Host = "elsewhere" },
		func(r *http.Request) { r.Header.Add(Header, "spoof") },
	} {
		r := sign()
		edit(r)
		if _, ok := v.Verify(r, now); ok {
			t.Fatal("modified request authorized")
		}
	}
	if _, ok := v.Verify(sign(), now.Add(time.Minute)); ok {
		t.Fatal("expired")
	}
	if _, ok := (&Verifier{Root: root, Product: "other"}).Verify(sign(), now); ok {
		t.Fatal("wrong product")
	}
	for _, role := range []string{CLI, HA, Proxy} {
		svc := Identity{User: role, Role: role}
		r := request("GET", "/api/topom/model", "")
		if err := root.Derive(role).Sign(r, svc, now); err != nil {
			t.Fatal(err)
		}
		if id, ok := v.Verify(r, now); !ok || id != svc {
			t.Fatal("service", role)
		}
	}
	r = request("PUT", "/api/topom/shutdown/auth", "")
	if err := root.Derive(Proxy).Sign(r, Identity{User: CLI, Role: CLI}, now); err != nil {
		t.Fatal(err)
	}
	if _, ok := v.Verify(r, now); ok {
		t.Fatal("service role escalation")
	}
}

func TestConsoleKeyFiles(t *testing.T) {
	f := filepath.Join(t.TempDir(), "secret")
	k := NewKey()
	if e := k.Save(f); e != nil {
		t.Fatal(e)
	}
	if e := k.Save(f); e == nil {
		t.Fatal("replaced existing key")
	}
	if x, e := LoadKey(f); e != nil || x != k {
		t.Fatal(e)
	}
	if e := os.Chmod(f, 0644); e != nil {
		t.Fatal(e)
	}
	if _, e := LoadKey(f); e == nil {
		t.Fatal("not private")
	}
}
