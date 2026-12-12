package audit

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func settings(t *testing.T) Settings {
	return Settings{AuditEnabled: true, AuditDirectory: t.TempDir(), AuditFileBytes: 1 << 20, AuditKeepFiles: 2, AuditDays: 7, AuditQueue: 4096}
}
func TestAuditRotationPagingAndRecovery(t *testing.T) {
	cfg := settings(t)
	l := Open(cfg, "p", "node")
	now := time.Now().UnixMilli()
	for i := range 3100 {
		l.Emit(Record{Kind: "admin", At: now, Before: strings.Repeat("r", 950), Operation: "op", User: "reader", DB: 9, After: fmt.Sprint(i)})
	}
	l.Close()
	if v := l.Status(); v.Dropped != 0 || v.Written != 3100 {
		t.Fatal(v)
	}
	names, err := l.files()
	if err != nil || len(names) != 2 {
		t.Fatal(names, err)
	}
	for _, name := range names {
		f, err := os.Stat(filepath.Join(l.dir, name))
		if err != nil || f.Size() > 1<<20 || f.Mode().Perm()&0077 != 0 {
			t.Fatal(f, err)
		}
	}
	other := filepath.Join(l.dir, "unrelated.jsonl")
	if err = os.WriteFile(other, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	l = Open(cfg, "p", "node")
	q, e := Parse(url.Values{"limit": {"100"}, "user": {"reader"}, "db": {"9"}, "operation": {"OP"}})
	if e != nil {
		t.Fatal(e)
	}
	v := l.Query(t.Context(), q)
	if v.Incomplete || len(v.Records) != 100 || v.Next == "" || v.Records[0].After != "3099" {
		t.Fatal("first page", v.Next, len(v.Records))
	}
	q.Before = v.Next
	if v = l.Query(t.Context(), q); v.Incomplete || len(v.Records) != 100 || v.Records[0].After != "2999" {
		t.Fatal("next page")
	}
	q.DB = 3
	if len(l.Query(t.Context(), q).Records) != 0 {
		t.Fatal("filter")
	}
	l.Close()
	old := time.Now().Add(-8 * 24 * time.Hour)
	for _, name := range names {
		if e = os.Chtimes(filepath.Join(l.dir, name), old, old); e != nil {
			t.Fatal(e)
		}
	}
	l = Open(cfg, "p", "node")
	l.Close()
	if names, e := l.files(); e != nil || len(names) != 0 {
		t.Fatal(names, e)
	}
	if b, e := os.ReadFile(other); e != nil || string(b) != "keep" {
		t.Fatal("pruned unrelated file")
	}
}
func TestAuditStorageFailureAndGap(t *testing.T) {
	cfg := settings(t)
	cfg.AuditDirectory = filepath.Join(cfg.AuditDirectory, "blocked")
	if e := os.WriteFile(cfg.AuditDirectory, []byte("test"), 0600); e != nil {
		t.Fatal(e)
	}
	l := Open(cfg, "p", "node")
	defer l.Close()
	l.Emit(Record{Kind: "request", At: time.Now().UnixMilli()})
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end) && l.Status().Dropped == 0; {
		time.Sleep(time.Millisecond)
	}
	if v := l.Status(); !v.StorageError || v.Dropped != 1 {
		t.Fatal(v)
	}
	if e := os.Rename(cfg.AuditDirectory, cfg.AuditDirectory+"-original"); e != nil {
		t.Fatal(e)
	}
	time.Sleep(125 * time.Millisecond)
	l.Emit(Record{Kind: "request", At: time.Now().UnixMilli()})
	l.Close()
	q, _ := Parse(nil)
	p := l.Query(t.Context(), q)
	if l.Status().StorageError || len(p.Records) != 1 || p.Records[0].Gap != 1 {
		t.Fatal(l.Status(), p)
	}
}
func TestAuditConcurrentCloseAndFull(t *testing.T) {
	l := &Log{queue: make(chan Record, 1)}
	l.Emit(Record{})
	l.Emit(Record{})
	if l.Status().Dropped != 1 || l.Status().Queued != 1 {
		t.Fatal(l.Status())
	}
	l = Open(settings(t), "p", "x")
	var w sync.WaitGroup
	for range 8 {
		w.Go(func() {
			for range 100 {
				l.Emit(Record{At: time.Now().UnixMilli()})
			}
		})
	}
	w.Go(l.Close)
	w.Wait()
	if v := l.Status(); v.Dropped+v.Written != 800 {
		t.Fatal(v)
	}
}
func TestAuditManagement(t *testing.T) {
	l := Open(settings(t), "p", "dashboard")
	mux := http.NewServeMux()
	state := "before"
	mux.HandleFunc("PUT /api/test/{xauth}/{name}", func(w http.ResponseWriter, r *http.Request) { state = "after"; w.WriteHeader(403) })
	r := httptest.NewRequest(http.MethodPut, "/api/test/private-token/private-argument?value=private", strings.NewReader("private"))
	r.Header.Set("X-Real-IP", "private")
	l.Middleware(func() string { return state })(mux).ServeHTTP(httptest.NewRecorder(), WithActor(r, "ops"))
	l.Close()
	q, _ := Parse(nil)
	page := l.Query(t.Context(), q)
	b, _ := json.Marshal(page)
	if len(page.Records) != 1 || bytes.Contains(b, []byte("private")) {
		t.Fatal(string(b))
	}
	row := page.Records[0]
	if row.Code != "403" || row.Outcome != "error" || row.User != "ops" || row.Operation != "PUT /api/test" || row.Before != "before" || row.After != "after" {
		t.Fatal(row)
	}
}
func TestAuditMergeAndQuery(t *testing.T) {
	p := Page{Records: []Record{{ID: "9"}, {ID: "5"}, {ID: "3"}}, Next: "3"}
	p.Merge(Page{Records: []Record{{ID: "8"}, {ID: "6"}}, Next: "6"}, 3)
	if p.Next != "6" || len(p.Records) != 3 || p.Records[2].ID != "6" {
		t.Fatal(p)
	}
	for _, v := range []url.Values{{"limit": {"0"}}, {"db": {"-1"}}, {"before": {"oops"}}, {"kind": {"other"}}, {"from": {"2"}, "to": {"1"}}} {
		if _, e := Parse(v); e == nil {
			t.Fatal(v)
		}
	}
}
