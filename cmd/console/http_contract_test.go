// Copyright 2016 CodisLabs. All Rights Reserved.
// Licensed under the MIT (MIT-LICENSE.txt) license.

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// kibikv-console builds its martini HTTP stack inside main(), so the integration
// test below re-executes this test binary as a real kibikv-console process. The
// remaining tests exercise the production StaticLoader and ReverseProxy
// building blocks directly. No coordinator is required: --core-list is
// backed by a temp JSON file.

const (
	consoleContractHelperEnv     = "KIBIKV_CONSOLE_CONTRACT_HELPER"
	consoleContractCoreEnv       = "KIBIKV_CONSOLE_CONTRACT_CORE_LIST"
	consoleContractAssetsEnv     = "KIBIKV_CONSOLE_CONTRACT_ASSETS"
	consoleContractListenEnv     = "KIBIKV_CONSOLE_CONTRACT_LISTEN"
	consoleContractHelperProcess = "^TestKibiKVConsoleContractHelperProcess$"
)

// TestKibiKVConsoleContractHelperProcess is not a normal test: when the helper
// environment variable is set it rewrites os.Args and runs the real main().
func TestKibiKVConsoleContractHelperProcess(t *testing.T) {
	if os.Getenv(consoleContractHelperEnv) != "1" {
		t.Skip("kibikv-console contract helper process")
	}
	os.Args = []string{
		"kibikv-console",
		"--core-list=" + os.Getenv(consoleContractCoreEnv),
		"--assets-dir=" + os.Getenv(consoleContractAssetsEnv),
		"--listen=" + os.Getenv(consoleContractListenEnv),
		"--log-level=ERROR",
	}
	main()
}

func TestConsoleStaticLoaderReload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "core.json")
	content := `[
		{"name": "beta", "core": "127.0.0.1:18081"},
		{"name": "alpha", "core": "127.0.0.1:18080"}
	]`
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	loader := &StaticLoader{path: path}
	routes, err := loader.Reload()
	if err != nil {
		t.Fatalf("reload core list: %v", err)
	}
	if len(routes) != 2 {
		t.Fatalf("routes = %v", routes)
	}
	if routes["alpha"] != "127.0.0.1:18080" || routes["beta"] != "127.0.0.1:18081" {
		t.Fatalf("routes = %v", routes)
	}
}

func TestConsoleStaticLoaderRejectsMalformedList(t *testing.T) {
	path := filepath.Join(t.TempDir(), "core.json")
	if err := os.WriteFile(path, []byte(`{"not": "a list"}`), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := (&StaticLoader{path: path}).Reload(); err == nil {
		t.Fatal("expected malformed core list to fail")
	}
}

type contractTestLoader struct {
	routes map[string]string
	err    error
}

func (l contractTestLoader) Reload() (map[string]string, error) {
	return l.routes, l.err
}

func TestConsoleReverseProxyRoutesAndForwarding(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Fe-Backend", "1")
		fmt.Fprintf(w, "%s %s", r.Method, r.URL.RequestURI())
	}))
	defer backend.Close()

	host := strings.TrimPrefix(backend.URL, "http://")
	r := NewReverseProxy(contractTestLoader{routes: map[string]string{
		"alpha":  host,
		"empty":  "",
		"":       host,
		"broken": "not-a-host-port",
	}})
	t.Cleanup(func() { _ = r.Close() })

	consoleWaitFor(t, "the first published snapshot", func() bool { return r.GetProxy("alpha") != nil })

	names := r.GetNames()
	if len(names) != 2 || names[0] != "alpha" || names[1] != "broken" {
		t.Fatalf("names = %v, want [alpha broken]", names)
	}
	if p := r.GetProxy("missing"); p != nil {
		t.Fatal("unexpected proxy for missing route")
	}

	p := r.GetProxy("alpha")
	if p == nil {
		t.Fatal("missing proxy for alpha")
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/topom/model?forward=alpha", nil)
	p.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %q", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("X-Fe-Backend"); got != "1" {
		t.Fatalf("X-Fe-Backend = %q", got)
	}
	if got := rec.Body.String(); got != "POST /api/topom/model?forward=alpha" {
		t.Fatalf("backend body = %q", got)
	}
}

func TestConsoleHTTPErrorNegotiation(t *testing.T) {
	const cause = `{"Cause":"key does not match this capture"}`
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/denied" {
			w.WriteHeader(http.StatusForbidden)
		} else {
			w.WriteHeader(800)
		}
		io.WriteString(w, cause)
	}))
	defer backend.Close()
	router := NewReverseProxy(contractTestLoader{routes: map[string]string{"alpha": strings.TrimPrefix(backend.URL, "http://")}})
	t.Cleanup(func() { router.Close() })
	consoleWaitFor(t, "console route", func() bool { return router.GetProxy("alpha") != nil })
	for _, tc := range []struct {
		path, optIn string
		want        int
	}{
		{"/api/topom/proxy/cache-rules", "", 800},
		{"/api/topom/proxy/cache-rules", "1", http.StatusUnprocessableEntity},
		{"/denied", "1", http.StatusForbidden},
	} {
		req := httptest.NewRequest(http.MethodPut, tc.path, nil)
		if tc.optIn != "" {
			req.Header.Set("X-KibiKV-HTTP-Errors", tc.optIn)
		}
		rec := httptest.NewRecorder()
		router.GetProxy("alpha").ServeHTTP(rec, req)
		if rec.Code != tc.want || rec.Body.String() != cause || rec.Header().Get("Content-Type") != "application/json" {
			t.Fatalf("%+v: status=%d body=%q", tc, rec.Code, rec.Body.String())
		}
	}
}

type contractSafeBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *contractSafeBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *contractSafeBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func contractFreeTCPAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve listen address: %v", err)
	}
	addr := l.Addr().String()
	l.Close()
	return addr
}

func contractStartKibiKVConsole(t *testing.T, assets, coreList string) string {
	t.Helper()

	addr := contractFreeTCPAddr(t)
	output := &contractSafeBuffer{}
	cmd := exec.Command(os.Args[0], "-test.run="+consoleContractHelperProcess, "-test.count=1")
	cmd.Env = append(os.Environ(),
		consoleContractHelperEnv+"=1",
		consoleContractCoreEnv+"="+coreList,
		consoleContractAssetsEnv+"="+assets,
		consoleContractListenEnv+"="+addr,
	)
	cmd.Stdout = output
	cmd.Stderr = output

	if err := cmd.Start(); err != nil {
		t.Fatalf("start kibikv-console helper: %v", err)
	}

	var waitErr error
	var waitMu sync.Mutex
	exited := make(chan struct{})
	go func() {
		err := cmd.Wait()
		waitMu.Lock()
		waitErr = err
		waitMu.Unlock()
		close(exited)
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		select {
		case <-exited:
		case <-time.After(5 * time.Second):
		}
	})

	base := "http://" + addr
	client := &http.Client{
		Timeout:       500 * time.Millisecond,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	deadline := time.Now().Add(15 * time.Second)
	for {
		select {
		case <-exited:
			waitMu.Lock()
			err := waitErr
			waitMu.Unlock()
			t.Fatalf("kibikv-console helper exited before serving: %v\n%s", err, output.String())
		default:
		}

		resp, err := client.Get(base + "/index.html")
		if err == nil {
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return base
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("kibikv-console did not start: %v\n%s", err, output.String())
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func TestKibiKVConsoleStaticAndProxyHTTPContract(t *testing.T) {
	assets := t.TempDir()
	contractWriteFile(t, filepath.Join(assets, "index.html"), "<html><body>kibikv-console-index</body></html>")
	contractWriteFile(t, filepath.Join(assets, "app.js"), `console.log("console-asset");`)
	contractWriteFile(t, filepath.Join(assets, "sub", "index.html"), "<html><body>sub-index</body></html>")

	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Fe-Backend", "1")
		fmt.Fprintf(w, "%s %s", r.Method, r.URL.RequestURI())
	}))
	defer backend.Close()

	coreList := filepath.Join(t.TempDir(), "core.json")
	coreJSON, err := json.Marshal([]map[string]string{{
		"name": "console-test",
		"core": strings.TrimPrefix(backend.URL, "http://"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	contractWriteFile(t, coreList, string(coreJSON))

	base := contractStartKibiKVConsole(t, assets, coreList)
	client := &http.Client{
		Timeout:       5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	request := func(t *testing.T, method, path string) (int, http.Header, string) {
		t.Helper()
		req, err := http.NewRequest(method, base+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read %s %s: %v", method, path, err)
		}
		return resp.StatusCode, resp.Header, string(b)
	}

	// Discovery runs in a background goroutine now (O1), so the core is
	// routable without any priming request. Poll the forward route until the
	// first background snapshot is published: the old implementation only
	// populated the route table from inside /list, which is exactly the
	// request-path coupling this milestone removes.
	deadline := time.Now().Add(15 * time.Second)
	for {
		status, _, body := request(t, "GET", "/api/topom/model?forward=console-test")
		if status == http.StatusOK {
			if !strings.Contains(body, "GET /api/topom/model?forward=console-test") {
				t.Fatalf("forwarded body = %q", body)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("background discovery never published the route: status = %d, body = %q", status, body)
		}
		time.Sleep(10 * time.Millisecond)
	}

	t.Run("static index at root", func(t *testing.T) {
		status, header, body := request(t, "GET", "/")
		if status != http.StatusOK {
			t.Fatalf("status = %d, body = %q", status, body)
		}
		if !strings.Contains(body, "kibikv-console-index") {
			t.Fatalf("body = %q", body)
		}
		if ct := header.Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
			t.Fatalf("Content-Type = %q", ct)
		}
	})

	t.Run("static explicit index", func(t *testing.T) {
		status, _, body := request(t, "GET", "/index.html")
		if status != http.StatusOK || !strings.Contains(body, "kibikv-console-index") {
			t.Fatalf("status = %d, body = %q", status, body)
		}
	})

	t.Run("static javascript asset", func(t *testing.T) {
		status, header, body := request(t, "GET", "/app.js")
		if status != http.StatusOK || !strings.Contains(body, "console-asset") {
			t.Fatalf("status = %d, body = %q", status, body)
		}
		if ct := header.Get("Content-Type"); !strings.Contains(ct, "javascript") {
			t.Fatalf("Content-Type = %q", ct)
		}
	})

	t.Run("static directory redirect", func(t *testing.T) {
		status, header, body := request(t, "GET", "/sub")
		if status != http.StatusFound {
			t.Fatalf("status = %d, body = %q", status, body)
		}
		if loc := header.Get("Location"); loc != "/sub/" {
			t.Fatalf("Location = %q, want /sub/", loc)
		}
		// Static redirects happen before any JSON middleware, so the default
		// http.Redirect HTML body is present.
		if !strings.Contains(body, `href="/sub/"`) {
			t.Fatalf("redirect body = %q", body)
		}
	})

	t.Run("static directory index", func(t *testing.T) {
		status, _, body := request(t, "GET", "/sub/")
		if status != http.StatusOK || !strings.Contains(body, "sub-index") {
			t.Fatalf("status = %d, body = %q", status, body)
		}
	})

	t.Run("missing static asset falls through to catch all", func(t *testing.T) {
		status, _, body := request(t, "GET", "/missing.js")
		if status != http.StatusForbidden {
			t.Fatalf("status = %d, body = %q", status, body)
		}
	})

	t.Run("list returns core names", func(t *testing.T) {
		status, _, body := request(t, "GET", "/list")
		if status != http.StatusOK {
			t.Fatalf("status = %d, body = %q", status, body)
		}
		var names []string
		if err := json.Unmarshal([]byte(body), &names); err != nil {
			t.Fatalf("decode /list %q: %v", body, err)
		}
		if len(names) != 1 || names[0] != "console-test" {
			t.Fatalf("names = %v", names)
		}

		// /list is registered as GET; martini's optional trailing slash
		// makes /list/ match as well.
		status, _, body = request(t, "GET", "/list/")
		if status != http.StatusOK {
			t.Fatalf("GET /list/ status = %d, body = %q", status, body)
		}
	})

	t.Run("reverse proxy forwards GET", func(t *testing.T) {
		status, header, body := request(t, "GET", "/api/topom/model?forward=console-test")
		if status != http.StatusOK {
			t.Fatalf("status = %d, body = %q", status, body)
		}
		if got := header.Get("X-Fe-Backend"); got != "1" {
			t.Fatalf("X-Fe-Backend = %q", got)
		}
		if !strings.Contains(body, "GET /api/topom/model?forward=console-test") {
			t.Fatalf("backend body = %q", body)
		}
	})

	t.Run("reverse proxy catch all accepts any method", func(t *testing.T) {
		status, _, body := request(t, "POST", "/api/topom/model?forward=console-test")
		if status != http.StatusOK {
			t.Fatalf("status = %d, body = %q", status, body)
		}
		if !strings.Contains(body, "POST /api/topom/model?forward=console-test") {
			t.Fatalf("backend body = %q", body)
		}
	})

	t.Run("unknown forward name is forbidden", func(t *testing.T) {
		status, _, body := request(t, "GET", "/api/topom/model?forward=missing")
		if status != http.StatusForbidden {
			t.Fatalf("status = %d, body = %q", status, body)
		}
	})

	t.Run("missing forward parameter is forbidden", func(t *testing.T) {
		status, _, body := request(t, "GET", "/api/topom/model")
		if status != http.StatusForbidden {
			t.Fatalf("status = %d, body = %q", status, body)
		}
	})

	t.Run("post is not accepted by list route", func(t *testing.T) {
		status, _, body := request(t, "POST", "/list")
		if status != http.StatusForbidden {
			t.Fatalf("status = %d, body = %q", status, body)
		}
	})
}

func contractWriteFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

func TestConsoleCoreListCompatibility(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cores.json")
	loader := StaticLoader{path: path}
	for _, flag := range []string{"--core-list", "--dashboard-list", "-d"} {
		cfg := parseConsoleUsage(t, flag, path, "--listen=:8080")
		if cfg.CoreList.Value != path {
			t.Fatal(flag, cfg.CoreList)
		}
	}
	if parseConsoleUsageError(t, "--core-list=a", "--dashboard-list=b", "--listen=:8080") == nil {
		t.Fatal("接受了两份清单")
	}
	for _, list := range []string{`[{"name":"demo","core":"localhost:18080"}]`, `[{"name":"demo","dashboard":"localhost:18080"}]`} {
		if err := os.WriteFile(path, []byte(list), 0600); err != nil {
			t.Fatal(err)
		}
		m, err := loader.Reload()
		if err != nil || m["demo"] != "localhost:18080" {
			t.Fatal(m, err)
		}
	}
	if err := os.WriteFile(path, []byte(`[{"name":"demo","dashboard":"a","core":"b"}]`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := loader.Reload(); err == nil {
		t.Fatal("接受了冲突的 Core 地址")
	}
}

func TestConsoleAssetAndUpstreamUnavailable(t *testing.T) {
	assets, _ := consoleLoadTestAssets(t)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Kibikv-Asset", "hit")
		http.Error(w, "unavailable", 503)
	}))
	defer backend.Close()
	router := NewReverseProxy(contractTestLoader{routes: map[string]string{"alpha": strings.TrimPrefix(backend.URL, "http://")}})
	defer router.Close()
	consoleWaitFor(t, "route", func() bool { return router.GetProxy("alpha") != nil })
	srv := &consoleServer{assets: assets, router: router}
	for _, path := range []string{"/", "/missing.js?forward=alpha", "/"} {
		req := httptest.NewRequest("GET", path, nil)
		res := httptest.NewRecorder()
		srv.ServeHTTP(res, req)
		hit := res.Header().Get("X-Kibikv-Asset") == "hit"
		if (path == "/") != hit || hit != (req.Pattern == "/{asset...}") || hit && res.Code != 200 || !hit && res.Code != 503 {
			t.Fatalf("status %d hit=%t pattern=%s", res.Code, hit, req.Pattern)
		}
	}
}
