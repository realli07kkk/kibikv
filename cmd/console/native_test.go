package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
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
