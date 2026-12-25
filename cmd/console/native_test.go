package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/models"
)

func TestNativeDirectoryAndScopedRouting(t *testing.T) {
	dir, users := testConsoleUsers(t)
	c := models.ClusterIdentity{Name: "orders", Generation: 8, ID: uuid.NewString()}
	other := models.ClusterIdentity{Name: "private", Generation: 1, ID: uuid.NewString()}
	rev := users.list().Revision
	err := users.apply("admin", accountUpdate{Op: "save", Expected: &rev, Account: consoleAccount{Name: "bob", Grants: map[string]string{"cluster:" + c.ID: consoleauth.Reader}}, Password: "strong-example-2"})
	if err != nil {
		t.Fatal(err)
	}
	v := consoleauth.Verifier{Root: users.root.ForCluster(c.ID, c.Generation), Product: c.ID}
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/clusters" {
			if !users.root.CheckDirectory(r, time.Now()) {
				t.Error("bad directory proof")
			}
			json.NewEncoder(w).Encode([]models.ClusterIdentity{c, other})
			return
		}
		id, ok := v.Verify(r, time.Now())
		if !ok || id.User != "bob" || id.Role != consoleauth.Reader || r.URL.RequestURI() != "/clusters/orders/api/topom/model" || r.Header.Get(consoleauth.HopHeader) != "" || r.Header.Get(consoleauth.DirectoryHeader) != "" || r.Header.Get("Cookie") != "" {
			t.Errorf("invalid outbound request %s %+v %v", r.URL.RequestURI(), id, ok)
		}
		json.NewEncoder(w).Encode("served")
	}))
	defer target.Close()
	dead := httptest.NewServer(http.NotFoundHandler())
	dead.Close()
	raw := dead.Listener.Addr().String() + "," + target.Listener.Addr().String()
	args := []string{"--listen=127.0.0.1:0", "--core-endpoints=" + raw}
	if _, _, err := parseConsoleArgs(args); err == nil {
		t.Fatal("unprotected native directory")
	}
	args = append(args, "--console-auth-dir="+dir)
	if _, _, err := parseConsoleArgs(args); err != nil {
		t.Fatal(err)
	}
	if _, _, err := parseConsoleArgs(append(args, "--core-list=x")); err == nil {
		t.Fatal("mixed route sources")
	}
	loader, err := newNativeLoader(raw, users.root, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer loader.transport.CloseIdleConnections()
	routes, err := loader.Reload()
	if err != nil {
		t.Fatal(err)
	}
	router := &ReverseProxy{loader: loader}
	router.publish(routes)
	handler := newManagedConsole(&assetCache{}, router, users)
	token, code := users.login("bob", "strong-example-2", "127.0.0.1", time.Now())
	if code != 200 {
		t.Fatal(code)
	}
	for path, want := range map[string]string{"/list": `["orders"]`, "/api/topom/model?forward=orders": `"served"`} {
		r := httptest.NewRequest("GET", path, nil)
		r.AddCookie(&http.Cookie{Name: consoleCookie, Value: token})
		r.Header.Set(consoleauth.HopHeader, "spoof")
		r.Header.Set(consoleauth.DirectoryHeader, "spoof")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != 200 || strings.TrimSpace(w.Body.String()) != want {
			t.Fatal(w.Code, w.Body.String())
		}
	}
}

func TestNativeDirectoryPublication(t *testing.T) {
	root := consoleauth.NewKey()
	id := models.ClusterIdentity{ID: uuid.NewString(), Name: "orders", Generation: 1}
	for _, tc := range []struct {
		scope  string
		rev    int64
		target int
		tamper bool
	}{
		{"legacy", 0, 1, false}, {"scope", 9, 1, false}, {"scope", 10, 1, false}, {"other", 11, 1, false},
		{"scope", 11, 1, true}, {"scope", 11, 0, false},
	} {
		t.Run(fmt.Sprintf("%s-%d-%v", tc.scope, tc.rev, tc.tamper), func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !root.CheckDirectory(r, time.Now()) {
					t.Error("unsigned request")
					w.WriteHeader(403)
					return
				}
				list := []models.ClusterIdentity{}
				scope, rev := tc.scope, tc.rev
				if calls.Add(1) == 1 {
					list = append(list, id)
					scope, rev = "scope", 10
				}
				body, _ := json.Marshal(list)
				if rev != 0 {
					proof := root.DirectoryProof(r.Header.Get(consoleauth.DirectoryNonceHeader), scope, rev, body)
					if tc.tamper && calls.Load() > 1 {
						proof += "x"
					}
					w.Header().Set(consoleauth.DirectoryProofHeader, proof)
				}
				w.Write(body)
			}))
			defer server.Close()
			loader, err := newNativeLoader(server.Listener.Addr().String(), root, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer loader.transport.CloseIdleConnections()
			proxy := &ReverseProxy{loader: loader}
			proxy.refresh()
			if first := proxy.table.Load(); first == nil || len(first.names) != 1 {
				t.Fatal("initial directory")
			}
			proxy.refresh()
			if got := len(proxy.table.Load().names); got != tc.target {
				t.Fatalf("routes %d want %d", got, tc.target)
			}
		})
	}
}

func TestNativeLegacyDirectoryLag(t *testing.T) {
	root := consoleauth.NewKey()
	id := models.ClusterIdentity{ID: uuid.NewString(), Name: "orders", Generation: 1}
	serve := func(ids ...models.ClusterIdentity) string {
		h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !root.CheckDirectory(r, time.Now()) {
				t.Error("bad proof")
				w.WriteHeader(403)
				return
			}
			json.NewEncoder(w).Encode(append([]models.ClusterIdentity{}, ids...))
		}))
		t.Cleanup(h.Close)
		return h.Listener.Addr().String()
	}
	loader, err := newNativeLoader(serve(id)+","+serve(), root, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer loader.transport.CloseIdleConnections()
	router := &ReverseProxy{loader: loader}
	seen := false
	for i := 0; i < 6; i++ {
		router.refresh()
		table := router.table.Load()
		if table == nil || seen && len(table.names) == 0 {
			t.Fatal("legacy directory regressed")
		}
		seen = len(table.names) == 1
	}
	if !seen {
		t.Fatal("no routes")
	}
}

func TestNativeGrantMigrationAndRevoke(t *testing.T) {
	dir, users := testConsoleUsers(t)
	id := uuid.NewString()
	route, err := coreRoute("orders", "127.0.0.1:1234/clusters/orders", id, 1)
	if err != nil {
		t.Fatal(err)
	}
	proxy := &ReverseProxy{}
	proxy.publish(map[string]string{"orders": route})
	view := proxy.table.Load()
	grant := func(grants map[string]string, password string) {
		rev := users.list().Revision
		if err := users.apply("admin", accountUpdate{Op: "save", Expected: &rev, Account: consoleAccount{Name: "alice", Grants: grants}, Password: password}); err != nil {
			t.Fatal(err)
		}
	}
	login := func() string {
		token, code := users.login("alice", "strong-example-2", "127.0.0.1", time.Now())
		if code != 200 {
			t.Fatal(code)
		}
		return token
	}
	check := func(token, role string, ok bool) {
		t.Helper()
		account, valid := users.authenticate(token, time.Now())
		if valid != ok || valid && view.role(account, "orders") != role {
			t.Fatal("unexpected authorization", valid)
		}
	}
	grant(map[string]string{"*": consoleauth.Reader, "orders": consoleauth.Admin}, "strong-example-2")
	legacy := login()
	check(legacy, "", true)
	grant(map[string]string{"cluster:" + id: consoleauth.Reader}, "")
	check(legacy, "", false)
	scoped := login()
	check(scoped, consoleauth.Reader, true)
	grant(map[string]string{"orders": consoleauth.Reader}, "")
	check(scoped, "", false)
	users, err = loadConsoleUsers(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(users.log.Close)
	check(scoped, "", false)
	check(login(), "", true)
}

// 分批迁入时，尚未登记 UUID 的旧授权不得自动生效，也不能撤销其他账号的会话。
func TestNativeGrantBatchIsolation(t *testing.T) {
	dir, users := testConsoleUsers(t)
	orders, payments := uuid.NewString(), uuid.NewString()
	route := func(name, id string) string {
		t.Helper()
		r, err := coreRoute(name, "127.0.0.1:1234/clusters/"+name, id, 1)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	router := &ReverseProxy{}
	router.publish(map[string]string{"orders": route("orders", orders), "payments": route("payments", payments)})
	view := router.table.Load()
	cases := []struct {
		name             string
		legacy, grants   map[string]string
		orders, payments string
	}{
		{"buyer", map[string]string{"orders": consoleauth.Admin}, map[string]string{"cluster:" + orders: consoleauth.Reader}, consoleauth.Reader, ""},
		{"auditor", map[string]string{"*": consoleauth.Reader}, map[string]string{"cluster:" + payments: consoleauth.Auditor}, "", consoleauth.Auditor},
		{"support", map[string]string{"orders": consoleauth.Operator, "*": consoleauth.Reader}, map[string]string{"cluster:" + orders: consoleauth.Operator, "cluster:" + payments: consoleauth.Reader}, consoleauth.Operator, consoleauth.Reader},
	}
	const password = "strong-example-2"
	update := func(name string, grants map[string]string, password string) {
		t.Helper()
		rev := users.list().Revision
		if err := users.apply("admin", accountUpdate{Op: "save", Expected: &rev, Account: consoleAccount{Name: name, Grants: grants}, Password: password}); err != nil {
			t.Fatal(err)
		}
	}
	login := func(name string) string {
		t.Helper()
		token, status := users.login(name, password, "127.0.0.1", time.Now())
		if status != 200 {
			t.Fatalf("login %s: %d", name, status)
		}
		return token
	}
	old := make([]string, len(cases))
	for i, test := range cases {
		update(test.name, test.legacy, password)
		old[i] = login(test.name)
	}
	for i, test := range cases {
		account, ok := users.authenticate(old[i], time.Now())
		if !ok || view.role(account, "orders") != "" || view.role(account, "payments") != "" {
			t.Fatal("unexpected legacy access or session loss", test.name)
		}
		update(test.name, test.grants, "")
		if _, ok = users.authenticate(old[i], time.Now()); ok {
			t.Fatal("old session survived grant change", test.name)
		}
	}
	restored, err := loadConsoleUsers(dir)
	if err != nil {
		t.Fatal(err)
	}
	users = restored
	t.Cleanup(restored.log.Close)
	router.publish(map[string]string{"orders": route("orders", uuid.NewString()), "payments": route("payments", payments)})
	replaced := router.table.Load()
	for _, test := range cases {
		a, ok := users.authenticate(login(test.name), time.Now())
		if !ok || view.role(a, "orders") != test.orders || view.role(a, "payments") != test.payments || replaced.role(a, "orders") != "" || replaced.role(a, "payments") != test.payments {
			t.Fatal("wrong grant after reload or identity change", test.name)
		}
	}
}
