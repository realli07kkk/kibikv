// Copyright 2016 CodisLabs. All Rights Reserved.
// Licensed under the MIT (MIT-LICENSE.txt) license.

package main

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// consoleWriteAsset writes one file below root, creating its parent directories.
func consoleWriteAsset(t *testing.T, root, name, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

// consoleTestAssets builds a small assets tree and returns its directory plus the
// exact bytes of every file, so the served content can be compared byte for
// byte with what is on disk.
func consoleTestAssets(t *testing.T) (string, map[string]string) {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"/index.html":     "<html><body>console-index</body></html>",
		"/app.js":         "console.log(" + strings.Repeat(`"0123456789"`, 200) + ");\n",
		"/css/main.css":   "body {" + strings.Repeat(" color: #333;", 100) + " }\n",
		"/sub/index.html": "<html><body>sub-index</body></html>",
		"/favicon.ico":    "\x00\x01\x02\x03binary-icon-bytes",
		"/tiny.js":        "var a=1;",
		"/sub/notes.txt":  strings.Repeat("note line\n", 100),
	}
	for name, content := range files {
		consoleWriteAsset(t, dir, strings.TrimPrefix(name, "/"), content)
	}
	return dir, files
}

func consoleLoadTestAssets(t *testing.T) (*assetCache, map[string]string) {
	t.Helper()
	dir, files := consoleTestAssets(t)
	cache, err := loadAssets(dir)
	if err != nil {
		t.Fatalf("loadAssets() failed: %v", err)
	}
	return cache, files
}

// consoleDo runs req through the cache and returns the recorded response.
func consoleDo(cache *assetCache, req *http.Request) (bool, *httptest.ResponseRecorder) {
	rec := httptest.NewRecorder()
	served := cache.serve(rec, req)
	return served, rec
}

// TestConsoleAssetCacheServesIdenticalBytes pins that the in-memory cache answers
// with exactly the on-disk bytes, keeps the previous content types and
// statuses, and adds the ETag / Cache-Control headers.
func TestConsoleAssetCacheServesIdenticalBytes(t *testing.T) {
	cache, files := consoleLoadTestAssets(t)

	served, rec := consoleDo(cache, httptest.NewRequest("GET", "/app.js", nil))
	if !served || rec.Code != http.StatusOK {
		t.Fatalf("GET /app.js: served=%v status=%d", served, rec.Code)
	}
	if got := rec.Body.String(); got != files["/app.js"] {
		t.Fatalf("GET /app.js body differs from disk (%d vs %d bytes)", len(got), len(files["/app.js"]))
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "javascript") {
		t.Fatalf("Content-Type = %q", ct)
	}
	if etag := rec.Header().Get("ETag"); len(etag) < 3 || !strings.HasPrefix(etag, `"`) {
		t.Fatalf("ETag = %q", etag)
	}
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "must-revalidate") {
		t.Fatalf("Cache-Control = %q", cc)
	}
	if cc := rec.Header().Get("Content-Encoding"); cc != "" {
		t.Fatalf("Content-Encoding = %q without an Accept-Encoding", cc)
	}

	// The root request resolves to index.html, as before.
	served, rec = consoleDo(cache, httptest.NewRequest("GET", "/", nil))
	if !served || rec.Code != http.StatusOK || rec.Body.String() != files["/index.html"] {
		t.Fatalf("GET /: served=%v status=%d body=%q", served, rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("GET / Content-Type = %q", ct)
	}

	// A binary asset keeps its bytes and is never gzipped.
	served, rec = consoleDo(cache, httptest.NewRequest("GET", "/favicon.ico", nil))
	if !served || rec.Body.String() != files["/favicon.ico"] {
		t.Fatalf("GET /favicon.ico body differs")
	}
	if enc := rec.Header().Get("Content-Encoding"); enc != "" {
		t.Fatalf("GET /favicon.ico Content-Encoding = %q", enc)
	}

	// Range requests keep working through http.ServeContent.
	req := httptest.NewRequest("GET", "/app.js", nil)
	req.Header.Set("Range", "bytes=0-6")
	served, rec = consoleDo(cache, req)
	if !served || rec.Code != http.StatusPartialContent {
		t.Fatalf("range GET /app.js: served=%v status=%d", served, rec.Code)
	}
	if got := rec.Body.String(); got != files["/app.js"][:7] {
		t.Fatalf("range body = %q", got)
	}
}

// TestConsoleAssetCacheGzipVariant pins the pre-compressed representation: a gzip
// client gets gzip bytes that decode to the on-disk content, a distinct ETag,
// and a correct Vary header; an explicit refusal keeps identity.
func TestConsoleAssetCacheGzipVariant(t *testing.T) {
	cache, files := consoleLoadTestAssets(t)
	want := files["/app.js"]

	req := httptest.NewRequest("GET", "/app.js", nil)
	req.Header.Set("Accept-Encoding", "gzip, deflate")
	served, rec := consoleDo(cache, req)
	if !served || rec.Code != http.StatusOK {
		t.Fatalf("gzip GET /app.js: served=%v status=%d", served, rec.Code)
	}
	if enc := rec.Header().Get("Content-Encoding"); enc != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip", enc)
	}
	if vary := rec.Header().Values("Vary"); len(vary) == 0 || !strings.Contains(strings.Join(vary, ","), "Accept-Encoding") {
		t.Fatalf("Vary = %v", vary)
	}
	gzBody := rec.Body.Bytes()
	if !bytes.HasPrefix(gzBody, []byte{0x1f, 0x8b}) {
		t.Fatalf("body does not look like a gzip stream")
	}
	if len(gzBody) >= len(want) {
		t.Fatalf("gzip body (%d) not smaller than identity (%d)", len(gzBody), len(want))
	}
	zr, err := gzip.NewReader(bytes.NewReader(gzBody))
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	plain, err := io.ReadAll(zr)
	if err != nil {
		t.Fatalf("read gzip body: %v", err)
	}
	if string(plain) != want {
		t.Fatalf("gzip body decodes to %d bytes, want the %d on-disk bytes", len(plain), len(want))
	}
	gzipETag := rec.Header().Get("ETag")

	// The identity representation must carry a different entity tag.
	_, idRec := consoleDo(cache, httptest.NewRequest("GET", "/app.js", nil))
	if idRec.Header().Get("ETag") == gzipETag {
		t.Fatalf("gzip and identity share the ETag %q", gzipETag)
	}

	// A conditional gzip request is revalidated against the gzip tag.
	req = httptest.NewRequest("GET", "/app.js", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	req.Header.Set("If-None-Match", gzipETag)
	_, rec = consoleDo(cache, req)
	if rec.Code != http.StatusNotModified {
		t.Fatalf("conditional gzip GET = %d, want 304", rec.Code)
	}
	if body := rec.Body.String(); body != "" {
		t.Fatalf("304 body = %q", body)
	}

	// "gzip;q=0" is an explicit refusal.
	req = httptest.NewRequest("GET", "/app.js", nil)
	req.Header.Set("Accept-Encoding", "gzip;q=0")
	_, rec = consoleDo(cache, req)
	if enc := rec.Header().Get("Content-Encoding"); enc != "" {
		t.Fatalf("Content-Encoding = %q for gzip;q=0", enc)
	}
	if rec.Body.String() != want {
		t.Fatalf("gzip;q=0 body differs from disk")
	}

	// A small asset is not pre-compressed and is served identity.
	req = httptest.NewRequest("GET", "/tiny.js", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	_, rec = consoleDo(cache, req)
	if enc := rec.Header().Get("Content-Encoding"); enc != "" {
		t.Fatalf("tiny.js Content-Encoding = %q", enc)
	}
	if rec.Body.String() != files["/tiny.js"] {
		t.Fatalf("tiny.js body = %q", rec.Body.String())
	}
}

// TestConsoleAssetCacheDirectoriesAndMisses pins the previous http.Dir contract:
// 302 to the slash form, index.html inside a directory, and a miss reported to
// the caller.
func TestConsoleAssetCacheDirectoriesAndMisses(t *testing.T) {
	cache, files := consoleLoadTestAssets(t)

	req := httptest.NewRequest("GET", "/sub?x=1", nil)
	rec := httptest.NewRecorder()
	if !cache.serve(rec, req) || rec.Code != http.StatusFound {
		t.Fatalf("/sub: status = %d", rec.Code)
	}
	if loc := rec.Header().Get("Location"); loc != "/sub/?x=1" {
		t.Fatalf("Location = %q", loc)
	}

	served, rec := consoleDo(cache, httptest.NewRequest("GET", "/sub/", nil))
	if !served || rec.Code != http.StatusOK || rec.Body.String() != files["/sub/index.html"] {
		t.Fatalf("/sub/: served=%v status=%d body=%q", served, rec.Code, rec.Body.String())
	}

	for _, name := range []string{"/missing.js", "/list", "/api/topom/model", "/sub/deeper/"} {
		if served, _ := consoleDo(cache, httptest.NewRequest("GET", name, nil)); served {
			t.Fatalf("%s was served from the asset cache", name)
		}
	}

	// Only GET and HEAD are considered, exactly as before.
	for _, method := range []string{"POST", "PUT", "DELETE"} {
		if served, _ := consoleDo(cache, httptest.NewRequest(method, "/app.js", nil)); served {
			t.Fatalf("%s /app.js was served", method)
		}
	}

	// A path that tries to escape the tree is normalized and misses.
	esc, _ := url.Parse("http://console.local/../../etc/passwd")
	req = httptest.NewRequest("GET", esc.String(), nil)
	if served, _ := consoleDo(cache, req); served {
		t.Fatal("a traversal path was served")
	}

	// HEAD keeps the identity Content-Length and writes no body.
	rec = httptest.NewRecorder()
	if !cache.serve(rec, httptest.NewRequest("HEAD", "/app.js", nil)) {
		t.Fatal("HEAD /app.js was not served")
	}
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("HEAD /app.js: status=%d bodyLen=%d", rec.Code, rec.Body.Len())
	}
	if cl := rec.Header().Get("Content-Length"); cl != fmt.Sprint(len(files["/app.js"])) {
		t.Fatalf("HEAD Content-Length = %q", cl)
	}
}

// TestConsoleServeHTTPNeverProbesDiskForListAndForward pins the O1 disk-probe
// elimination.
//
// Method: the in-memory cache is built and then the whole asset directory is
// deleted. Any os.Open()/os.Stat() on the request path (the old static-first
// probe included) would now fail, so serving /list and ?forward= successfully
// proves the request path never touches the disk. Static files keep being
// served, which proves they come from memory.
func TestConsoleServeHTTPNeverProbesDiskForListAndForward(t *testing.T) {
	dir, files := consoleTestAssets(t)
	cache, err := loadAssets(dir)
	if err != nil {
		t.Fatalf("loadAssets() failed: %v", err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("asset directory still exists after RemoveAll: %v", err)
	}

	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Fe-Backend", "1")
		fmt.Fprintf(w, "%s %s", r.Method, r.URL.RequestURI())
	}))
	defer backend.Close()
	host := strings.TrimPrefix(backend.URL, "http://")

	loader := newFeGateLoader(map[string]string{"alpha": host})
	router := NewReverseProxy(loader)
	t.Cleanup(func() { _ = router.Close() })
	consoleWaitFor(t, "the alpha route", func() bool { return router.GetProxy("alpha") != nil })

	console := httptest.NewServer(newConsoleServer(cache, router))
	defer console.Close()

	get := func(path string) (int, string) {
		t.Helper()
		resp, err := console.Client().Get(console.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read GET %s: %v", path, err)
		}
		return resp.StatusCode, string(body)
	}

	status, body := get("/list")
	if status != http.StatusOK {
		t.Fatalf("GET /list with a missing asset directory = %d, body = %q", status, body)
	}
	if body != `["alpha"]` {
		t.Fatalf("GET /list = %q, want [\"alpha\"]", body)
	}

	status, body = get("/api/topom/model?forward=alpha")
	if status != http.StatusOK || body != "GET /api/topom/model?forward=alpha" {
		t.Fatalf("forwarded request = %d %q", status, body)
	}

	if status, body = get("/api/topom/model?forward=missing"); status != http.StatusForbidden {
		t.Fatalf("unknown forward = %d %q, want 403", status, body)
	}
	if status, body = get("/api/topom/model"); status != http.StatusForbidden {
		t.Fatalf("missing forward = %d %q, want 403", status, body)
	}

	// Static assets are still served byte-identically from memory.
	if status, body = get("/app.js"); status != http.StatusOK || body != files["/app.js"] {
		t.Fatalf("static /app.js = %d (%d bytes), want 200 (%d bytes)", status, len(body), len(files["/app.js"]))
	}
	if status, body = get("/sub/"); status != http.StatusOK || body != files["/sub/index.html"] {
		t.Fatalf("static /sub/ = %d %q", status, body)
	}
	if status, _ = get("/missing.js"); status != http.StatusForbidden {
		t.Fatalf("missing asset = %d, want 403", status)
	}
}

// 使用实际发布目录和已登录会话，分别核对直连与压缩响应，避免仅检查 HTML 成功。
func TestManagedConsoleBundledAssets(t *testing.T) {
	cache, err := loadAssets("assets")
	if err != nil {
		t.Fatal(err)
	}
	_, users := testConsoleUsers(t)
	session, code := users.login("admin", "strong-example-1", "127.0.0.1", time.Now())
	if code != 200 {
		t.Fatal(code)
	}
	router := &ReverseProxy{}
	router.publish(map[string]string{})
	server := httptest.NewServer(newManagedConsole(cache, router, users))
	defer server.Close()
	get := func(path, encoding string) []byte {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), "GET", server.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.AddCookie(&http.Cookie{Name: consoleCookie, Value: session})
		req.Header.Set("Accept-Encoding", encoding)
		res, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		// 登录首页按账户动态渲染，不能复用静态标识或缓存。
		if path == "/" && (res.Header.Get("Cache-Control") != "no-store" || res.Header.Get("X-Kibikv-Asset") != "") {
			t.Fatal("account page exposed as shared asset")
		}
		if res.StatusCode != http.StatusOK || path != "/" && (res.Header.Get("X-Kibikv-Asset") != "hit" || res.Header.Get("ETag") == "") {
			t.Fatalf("%s returned HTTP %d without a verified cache hit", path, res.StatusCode)
		}
		var reader io.Reader = res.Body
		if res.Header.Get("Content-Encoding") == "gzip" {
			z, err := gzip.NewReader(res.Body)
			if err != nil {
				t.Fatal(err)
			}
			defer z.Close()
			reader = z
		}
		body, err := io.ReadAll(reader)
		if err != nil || len(body) == 0 {
			t.Fatalf("empty or invalid asset %s: %v", path, err)
		}
		return body
	}
	page := get("/", "identity")
	matches := regexp.MustCompile(`<(?:script|link)\b[^>]*?\b(?:src|href)="([^"]+)"`).FindAllSubmatch(page, -1)
	if len(matches) == 0 {
		t.Fatal("no bundled assets")
	}
	for _, match := range matches {
		ref, err := url.Parse(string(match[1]))
		if err != nil || ref.IsAbs() || ref.Host != "" || !filepath.IsLocal(ref.Path) {
			t.Fatalf("unexpected URL %s", match[1])
		}
		source, err := os.ReadFile(filepath.Join("assets", ref.Path))
		if err != nil {
			t.Fatal(err)
		}
		for _, encoding := range []string{"identity", "gzip"} {
			if !bytes.Equal(get("/"+ref.RequestURI(), encoding), source) {
				t.Fatalf("%s returned a different %s body", ref.Path, encoding)
			}
		}
	}
	t.Logf("verified %d resources with both encodings", len(matches))
}
