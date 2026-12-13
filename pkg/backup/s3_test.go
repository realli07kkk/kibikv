package backup

import (
	"bytes"
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

type s3Fixture struct {
	t                                 *testing.T
	mu                                sync.Mutex
	objects                           map[string][]byte
	parts                             map[string][][]byte
	puts, reads, aborted              int
	badRead, failPart, failOnce, deny bool
	onRead                            func(string)
	config                            string
}

func newS3Fixture(t *testing.T) *s3Fixture {
	x := &s3Fixture{t: t, objects: map[string][]byte{}, parts: map[string][][]byte{}}
	server := httptest.NewTLSServer(x)
	t.Cleanup(server.Close)
	dir := t.TempDir()
	ca := filepath.Join(dir, "ca.crt")
	if e := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0600); e != nil {
		t.Fatal(e)
	}
	x.config = filepath.Join(dir, "credentials.json")
	cfg := s3Config{Endpoint: server.URL, Region: "test-region", Bucket: "codis-test", Prefix: "backup folder/归档", CAFile: ca, PathStyle: true, PartMiB: 5, Timeout: 30, AccessKey: "example", SecretKey: "fixture-secret", Token: "temporary"}
	b, _ := json.Marshal(cfg)
	if e := os.WriteFile(x.config, b, 0600); e != nil {
		t.Fatal(e)
	}
	return x
}

const testPrefix = "/codis-test/backup folder/归档/"

func (f *s3Fixture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := r.URL.Path
	q := r.URL.Query()
	auth := r.Header.Get("Authorization")
	if !strings.HasPrefix(key, testPrefix) || !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential=example/") || !strings.Contains(auth, "/test-region/s3/aws4_request") || !strings.Contains(auth, "Signature=") || r.Header.Get("X-Amz-Security-Token") != "temporary" || r.TLS == nil {
		f.t.Error("missing signature, wrong target or missing TLS", r.Method, key)
		w.WriteHeader(403)
		return
	}
	data, e := io.ReadAll(r.Body)
	if e != nil {
		f.t.Error(e)
		w.WriteHeader(400)
		return
	}
	if f.deny {
		w.WriteHeader(403)
		fmt.Fprint(w, "<Error><Message>fixture-secret</Message></Error>")
		return
	}
	switch {
	case r.Method == "PUT":
		f.puts++
		d := md5.Sum(data)
		if r.ContentLength != int64(len(data)) || r.Header.Get("Content-MD5") != base64.StdEncoding.EncodeToString(d[:]) {
			f.t.Error("invalid MD5 or length", r.ContentLength, len(data))
			w.WriteHeader(400)
			return
		}
		if f.failOnce {
			f.failOnce = false
			w.WriteHeader(503)
			return
		}
		if id := q.Get("uploadId"); id != "" {
			if f.failPart {
				w.WriteHeader(403)
				return
			}
			if id != "part-id" || q.Get("partNumber") != fmt.Sprint(len(f.parts[key])+1) {
				f.t.Error("wrong part")
				w.WriteHeader(400)
				return
			}
			f.parts[key] = append(f.parts[key], data)
		} else {
			if r.Header.Get("If-None-Match") != "*" || r.Header.Get("X-Amz-Meta-Codis-Sha256") != fmt.Sprintf("%x", sha256.Sum256(data)) {
				f.t.Error("missing metadata or condition", key)
			}
			if _, ok := f.objects[key]; ok {
				w.WriteHeader(412)
				return
			}
			f.objects[key] = data
		}
		w.Header().Set("ETag", fmt.Sprintf("\"part-%x\"", d))
	case r.Method == "GET":
		if f.onRead != nil {
			f.onRead(key)
		}
		f.reads++
		v, ok := f.objects[key]
		if !ok {
			w.WriteHeader(404)
			return
		}
		if f.badRead {
			v = bytes.Repeat([]byte{0}, len(v))
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(v)))
		w.Write(v)
	case r.Method == "POST" && q.Has("uploads"):
		if r.Header.Get("X-Amz-Meta-Codis-Sha256") == "" {
			f.t.Error("no multipart digest")
		}
		f.parts[key] = nil
		fmt.Fprint(w, "<InitiateMultipartUploadResult><UploadId>part-id</UploadId></InitiateMultipartUploadResult>")
	case r.Method == "POST" && q.Get("uploadId") == "part-id":
		if r.Header.Get("If-None-Match") != "*" || bytes.Count(data, []byte("<PartNumber>")) != len(f.parts[key]) {
			f.t.Error("missing completion parts or condition")
		}
		if _, ok := f.objects[key]; ok {
			w.WriteHeader(412)
			return
		}
		f.objects[key] = bytes.Join(f.parts[key], nil)
		delete(f.parts, key)
		fmt.Fprint(w, "<CompleteMultipartUploadResult><ETag>ok</ETag></CompleteMultipartUploadResult>")
	case r.Method == "DELETE" && q.Get("uploadId") == "part-id":
		delete(f.parts, key)
		f.aborted++
		w.WriteHeader(204)
	default:
		f.t.Error("unexpected S3 request", r.Method, key)
		w.WriteHeader(400)
	}
}

func TestS3SignedUploadReadbackAndMultipart(t *testing.T) {
	f := newS3Fixture(t)
	s, e := loadStore(f.config)
	if e != nil {
		t.Fatal(e)
	}
	defer s.close()
	put := func(key string, b []byte) error {
		return s.put(t.Context(), key, bytes.NewReader(b), int64(len(b)), fmt.Sprintf("%x", sha256.Sum256(b)))
	}
	small := []byte("sample RDB")
	f.failOnce = true
	if e = put("demo/small", small); e != nil {
		t.Fatal(e)
	}
	if f.puts < 2 || f.reads != 1 {
		t.Fatal("expected retry and readback")
	}
	if e = put("demo/small", small); e != nil {
		t.Fatal("lost response retry", e)
	}
	if e = put("demo/small", []byte("other")); e == nil {
		t.Fatal("overwrote object")
	}
	large := bytes.Repeat([]byte("abcdefg"), 1<<20)
	if e = put("demo/multi", large); e != nil || !bytes.Equal(large, f.objects[testPrefix+"demo/multi"]) {
		t.Fatal(e)
	}
	f.failPart = true
	if e = put("demo/broken", large); e == nil || f.aborted != 1 || len(f.parts) != 0 {
		t.Fatal(e, f.aborted)
	}
	f.badRead = true
	if e = put("demo/bad", small); e != errVerify {
		t.Fatal(e)
	}
	f.deny = true
	if e = put("demo/fail", small); e != errUpload {
		t.Fatal(e)
	}
}

func TestS3ConfigAndRedirect(t *testing.T) {
	f := newS3Fixture(t)
	if e := os.Chmod(f.config, 0644); e != nil {
		t.Fatal(e)
	}
	if _, e := loadStore(f.config); e != errS3Config {
		t.Fatal("accepted shared credentials")
	}
	dest := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("followed redirect") }))
	defer dest.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, dest.URL, 307) }))
	defer origin.Close()
	c := s3Config{Endpoint: origin.URL, Region: "us-east-1", Bucket: "bucket", AccessKey: "a", SecretKey: "s", PartMiB: 5, PathStyle: true, Timeout: 60}
	for _, endpoint := range []string{origin.URL, "https://a:b@localhost", "https://localhost?token=x", "https://localhost/other"} {
		bad := c
		bad.Endpoint = endpoint
		if _, e := bad.open(); e != errS3Config {
			t.Fatal(endpoint)
		}
	}
	c.AllowHTTP = true
	bad := c
	bad.Endpoint = "http://203.0.113.1"
	if _, e := bad.open(); e != errS3Config {
		t.Fatal("public plain HTTP")
	}
	s, e := c.open()
	if e != nil {
		t.Fatal(e)
	}
	defer s.close()
	if s.put(t.Context(), "item", strings.NewReader("x"), 1, "bad") == nil {
		t.Fatal("redirected upload")
	}
}
