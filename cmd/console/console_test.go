package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/models/modelstest"
	"github.com/realli07kkk/kibikv/pkg/topom"
)

func testConsoleUsers(t *testing.T) (string, *consoleUsers) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "auth")
	if err := initConsole(dir, strings.NewReader("strong-example-1\n")); err != nil {
		t.Fatal(err)
	}
	c, err := loadConsoleUsers(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.log.Close)
	return dir, c
}

func TestConsoleInitializationAndLifetime(t *testing.T) {
	dir, c := testConsoleUsers(t)
	if e := initConsole(dir, strings.NewReader("no-double-init")); e == nil {
		t.Fatal("overwrite")
	}
	if _, _, err := parseConsoleArgs([]string{"--init-console=x", "--listen=:1"}); err == nil {
		t.Fatal("mixed init")
	}
	if _, _, err := parseConsoleArgs([]string{"--init-console=x"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := parseConsoleArgs([]string{"--console-auth-dir=x", "--listen=:1", "--core-list=foo"}); err != nil {
		t.Fatal(err)
	}
	if e := checkPrivateAssets(filepath.Dir(dir), dir); e == nil {
		t.Fatal("serving credentials")
	}
	assets := t.TempDir()
	if e := os.Symlink(filepath.Join(dir, "gateway.key"), filepath.Join(assets, "private.js")); e != nil {
		t.Fatal(e)
	}
	if e := checkPrivateAssets(assets, dir); e == nil {
		t.Fatal("link served credentials")
	}
	v := c.list()
	data, _ := json.Marshal(v)
	if bytes.Contains(data, []byte("strong-example")) || bytes.Contains(data, []byte("hash")) {
		t.Fatal("public credential")
	}
	for _, op := range []string{"delete", "save"} {
		if e := c.apply("admin", accountUpdate{Expected: &v.Revision, Op: op, Account: consoleAccount{Name: "admin", Grants: map[string]string{"*": "reader"}}}); e == nil {
			t.Fatal("removed final admin")
		}
	}
	now := time.Now()
	token, code := c.login("admin", "strong-example-1", "127.0.0.1", now)
	if code != 200 {
		t.Fatal(code)
	}
	if _, ok := c.authenticate(token, now.Add(sessionValidity)); ok {
		t.Fatal("session never expired")
	}
	c.mu.Lock()
	c.failures["127.0.0.1"] = loginAttempt{10, now.Add(time.Minute)}
	c.mu.Unlock()
	if _, code = c.login("admin", "strong-example-1", "127.0.0.1", now); code != 429 {
		t.Fatal(code)
	}
}
func TestConsoleManagedConsoleWithCore(t *testing.T) {
	dir, users := testConsoleUsers(t)
	cfg := topom.NewDefaultConfig()
	cfg.AdminAddr = "127.0.0.1:0"
	cfg.ProductName = "alpha"
	cfg.ConsoleGatewayKeyFile = filepath.Join(dir, "gateway.key")
	cfg.AuditEnabled = true
	cfg.AuditDirectory = t.TempDir()
	cfg.DataMigrationEnabled = false
	d, e := topom.New(modelstest.NewState().NewClient(), cfg)
	if e != nil {
		t.Fatal(e)
	}
	defer d.Close()
	if e = d.Start(false); e != nil {
		t.Fatal(e)
	}
	routes := map[string]string{"alpha": d.Model().AdminAddr, "beta": d.Model().AdminAddr}
	router := NewReverseProxy(contractTestLoader{routes: routes})
	defer router.Close()
	router.publish(routes)
	assets := t.TempDir()
	os.WriteFile(filepath.Join(assets, "index.html"), []byte("private ui<!--CONSOLE_ACCOUNT-->"), 0600)
	cache, e := loadAssets(assets)
	if e != nil {
		t.Fatal(e)
	}
	console := httptest.NewTLSServer(newManagedConsole(cache, router, users))
	defer console.Close()
	path := "/api/topom/proxy/qps-limit/" + d.XAuth()
	direct, err := http.Get("http://" + d.Model().AdminAddr + path)
	if err != nil {
		t.Fatal(err)
	}
	direct.Body.Close()
	if direct.StatusCode != 403 {
		t.Fatal("unsigned Core access")
	}
	req := func(cookie *http.Cookie, method, path, body string, want int) (*http.Cookie, string) {
		t.Helper()
		r, e := http.NewRequest(method, console.URL+path, strings.NewReader(body))
		if e != nil {
			t.Fatal(e)
		}
		if cookie != nil {
			r.AddCookie(cookie)
		}
		r.Header.Set("X-Codis-Console", "1")
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set(consoleauth.Header, "forged")
		rsp, e := console.Client().Do(r)
		if e != nil {
			t.Fatal(e)
		}
		defer rsp.Body.Close()
		data, e := io.ReadAll(rsp.Body)
		if e != nil || rsp.StatusCode != want {
			t.Fatalf("%s %s status=%d want=%d error=%v body=%.256s", method, path, rsp.StatusCode, want, e, data)
		}
		var out *http.Cookie
		if cookies := rsp.Cookies(); len(cookies) > 0 {
			out = cookies[0]
		}
		return out, string(data)
	}
	if _, body := req(nil, "GET", "/", "", 200); !strings.Contains(body, "登录运维控制台") || !strings.Contains(body, "KibiKV Console") || !strings.Contains(body, loginLogo) {
		t.Fatal(body)
	}
	if _, body := req(nil, "GET", "/favicon.ico", "", 200); body != string(loginFavicon) || !strings.HasPrefix(body, "\x00\x00\x01\x00\x03\x00") {
		t.Fatal("login favicon")
	}
	req(nil, "GET", "/brand/wordmark.svg", "", 401)
	req(nil, "GET", "/shell.js", "", 401)
	req(nil, "GET", "/favicon.ico/other", "", 401)
	req(nil, "GET", "/list", "", 401)
	r, _ := http.NewRequest("POST", console.URL+"/console/login", nil)
	r.Header.Set("Origin", "https://different.invalid")
	r.Header.Set("X-Codis-Console", "1")
	rsp, err := console.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	rsp.Body.Close()
	if rsp.StatusCode != 403 {
		t.Fatal("cross-origin login accepted")
	}
	login := func(name, password string) *http.Cookie {
		c, _ := req(nil, "POST", "/console/login", fmt.Sprintf(`{"name":%q,"password":%q}`, name, password), 200)
		if c == nil || c.Name != consoleCookie || !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode {
			t.Fatal("insecure session")
		}
		return c
	}
	admin := login("admin", "strong-example-1")
	if _, body := req(admin, "GET", "/", "", 200); !strings.Contains(body, `"name":"admin"`) || strings.Contains(body, "strong-example") {
		t.Fatal(body)
	}
	save := `{"operation":"save","expected_revision":1,"account":{"name":"alice","grants":{"alpha":"reader"}},"password":"second-example-2"}`
	_, data := req(admin, "PUT", "/console/accounts", save, 200)
	if strings.Contains(data, "example") || strings.Contains(data, "hash") {
		t.Fatal("leak")
	}
	req(admin, "PUT", "/console/accounts", save, 409)
	alice := login("alice", "second-example-2")
	if _, data := req(alice, "GET", "/list", "", 200); strings.TrimSpace(data) != `["alpha"]` {
		t.Fatal(data)
	}
	req(alice, "GET", "/topom?forward=alpha", "", 200)
	req(alice, "GET", "/topom?forward=beta", "", 403)
	req(alice, "GET", "/topom?forward=alpha&forward=beta", "", 400)
	req(alice, "GET", "/console/accounts", "", 403)
	req(alice, "PUT", path+"?forward=alpha", `{"limit":2}`, 403)
	req(admin, "GET", "/topom?forward=beta", "", 403)
	req(admin, "PUT", "/console/accounts", `{"operation":"save","expected_revision":2,"account":{"name":"alice","grants":{"alpha":"operator"}}}`, 200)
	req(alice, "GET", "/list", "", 401)
	alice = login("alice", "second-example-2")
	req(alice, "PUT", path+"?forward=alpha", `{"limit":7}`, 200)
	v, e := d.GetProxyQPSLimit()
	if e != nil || v.Limit != 7 {
		t.Fatal(v, e)
	}
	auditPath := "/api/topom/audit/" + d.XAuth() + "?forward=alpha"
	req(alice, "GET", auditPath, "", 403)
	for end := time.Now().Add(3 * time.Second); ; {
		_, body := req(admin, "GET", auditPath, "", 200)
		if strings.Contains(body, `"user":"alice"`) {
			break
		}
		if time.Now().After(end) {
			t.Fatal("missing actor", body)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, body := req(admin, "GET", "/console/audit", "", 200); strings.Contains(body, "second-example") || !strings.Contains(body, "save alice") {
		t.Fatal("unsafe account log")
	}
	req(alice, "POST", "/console/logout", "", 200)
	req(alice, "GET", "/list", "", 401)
	users.log.Close()
	restored, e := loadConsoleUsers(dir)
	if e != nil {
		t.Fatal(e)
	}
	defer restored.log.Close()
	if restored.list().Revision != 3 {
		t.Fatal("lost accounts")
	}
	if _, ok := restored.authenticate(admin.Value, time.Now()); ok {
		t.Fatal("retained session across restart")
	}
}
