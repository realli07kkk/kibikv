package topom

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/backup"
	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

func TestBackupsAPI(t *testing.T) {
	for _, download := range []bool{false, true} {
		cfg := *config
		cfg.BackupEnabled = true
		cfg.BackupAllowLegacyDownload = download
		cfg.BackupDirectory = t.TempDir()
		cfg.RDBAnalysisRemoteFetchEnabled = true
		cfg.RDBAnalysisRemoteFetchAuth = "secret"
		cfg.RDBAnalysisMaxUploadSize = 1
		s := openTopomWithConfig(t, &cfg)
		defer s.Close()
		raw, e := os.ReadFile(filepath.Join("..", "..", "third_party", "rdb", "core", "testdata", "valkey92.rdb"))
		if e != nil {
			t.Fatal(e)
		}
		var calls atomic.Int64
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "GET" || r.URL.Path != "/codis/rdb/latest" || r.Header.Get("X-Codis-RDB-Auth") != "secret" {
				t.Error("unexpected backend request")
				w.WriteHeader(403)
				return
			}
			calls.Add(1)
			w.Write(raw)
		}))
		defer server.Close()
		seedGroupWithAddr(t, s, 1, remoteFetchAddr(server))
		api := newApiClient(s)
		path := api.encodeURL("/api/topom/rdb-analysis/backups/%s", api.xauth)
		collect := map[string]string{"action": "collect"}
		var v backup.View
		if e := rpc.ApiGetJson(path, &v); e != nil || !v.Enabled || !v.Available || v.Download != download || len(v.Missing) != 1 {
			t.Fatal(e, v)
		}
		if rpc.ApiPutJson(api.encodeURL("/api/topom/rdb-analysis/backups/bad"), collect, nil) == nil || rpc.ApiPutJson(path, map[string]string{"action": "collect", "bucket": "other"}, nil) == nil || calls.Load() != 0 {
			t.Fatal("bad request triggered fetch")
		}
		var item backup.Summary
		if e := rpc.ApiPutJson(path, collect, &item); e != nil || item.ID == "" {
			t.Fatal(e, item)
		}
		for until := time.Now().Add(3 * time.Second); ; {
			v = backup.View{}
			if e := rpc.ApiGetJson(path, &v); e != nil {
				t.Fatal(e)
			}
			if v.Active == "" {
				break
			}
			if time.Now().After(until) {
				t.Fatal(v)
			}
			time.Sleep(10 * time.Millisecond)
		}
		var detail backup.Set
		if e := rpc.ApiGetJson(path+"/"+item.ID, &detail); e != nil || detail.State != "done" || len(detail.Files) != 1 || detail.Files[0].Keys != 15 || len(v.Missing) != 0 || calls.Load() != 1 {
			t.Fatal(e, detail.Summary, detail.Files)
		}
		if v.Readiness == nil || v.Readiness.Groups != 1 || v.Readiness.PITR != "disabled" {
			t.Fatal("missing backup readiness")
		}
		f := s.history.frame(time.Now())
		f.backupMetrics(s)
		if f.Values[clusterResource]["backup_groups"] != 1 {
			t.Fatal("group coverage missing")
		}
		if _, ok := f.Values[clusterResource]["restore_age_seconds"]; ok {
			t.Fatal("no drill should have no age")
		}
		if f.Values[clusterResource]["backup_missing"] != 0 || f.Values[clusterResource]["backup_used_bytes"] != float64(len(raw)) {
			t.Fatal(f.Values)
		}
		rows := s.taskObservations(time.Now().Unix())
		if len(rows) == 0 || rows[0].Kind != "backup" || !rows[0].Terminal || rows[0].Progress != 100 {
			t.Fatal(rows)
		}
		target := path + "/" + item.ID + "/1"
		rsp, e := http.Get(target)
		if e != nil {
			t.Fatal(e)
		}
		b, e := io.ReadAll(rsp.Body)
		rsp.Body.Close()
		if e != nil || download != (rsp.StatusCode == 200) {
			t.Fatal(e, rsp.Status)
		}
		if download && (!bytes.Equal(b, raw) || rsp.Header.Get("Cache-Control") != "no-store" || rsp.Header.Get("X-Codis-SHA256") != fmt.Sprintf("%x", sha256.Sum256(raw))) {
			t.Fatal("download mismatch")
		}
		req, _ := http.NewRequest("GET", target, nil)
		if !consoleauth.Allowed(consoleauth.DBA, req) || consoleauth.Allowed(consoleauth.Reader, req) || consoleauth.Allowed(consoleauth.Operator, req) {
			t.Fatal("role bypass")
		}
	}
}

func TestBackupsDisabledAndRedacted(t *testing.T) {
	cfg := *config
	cfg.BackupDirectory = t.TempDir()
	cfg.BackupS3ConfigFile = filepath.Join(t.TempDir(), "secret-name.json")
	b, _ := json.Marshal(&cfg)
	if strings.Contains(cfg.String(), "secret-name") || bytes.Contains(b, []byte("secret-name")) || bytes.Contains(b, []byte(cfg.BackupDirectory)) {
		t.Fatal("backup paths exposed")
	}
	for _, enabled := range []bool{false, true} {
		cfg.BackupEnabled = enabled
		s := openTopomWithConfig(t, &cfg)
		defer s.Close()
		seedGroupWithAddr(t, s, 1, "127.0.0.1:1234")
		api := newApiClient(s)
		path := api.encodeURL("/api/topom/rdb-analysis/backups/%s", api.xauth)
		var v backup.View
		if e := rpc.ApiGetJson(path, &v); e != nil || v.Enabled != enabled || v.Available || v.Issue == "" {
			t.Fatal(e, v)
		}
		if rpc.ApiPutJson(path, map[string]string{"action": "collect"}, nil) == nil {
			t.Fatal("triggered unavailable backup")
		}
	}
	cfg.BackupInterval = 1
	if cfg.Validate() == nil {
		t.Fatal("accepted unsafe schedule")
	}
}

func TestBackupsRemoteExportToS3(t *testing.T) {
	var mu sync.Mutex
	store := map[string][]byte{}
	var calls []string
	objects := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		key := r.URL.Path
		if !strings.HasPrefix(key, "/data-bucket/test/") || !strings.Contains(r.Header.Get("Authorization"), "Credential=fixture/") || r.Header.Get("X-Codis-RDB-Auth") != "" {
			t.Error("invalid S3 target or credentials")
			w.WriteHeader(403)
			return
		}
		calls = append(calls, r.Method+" "+filepath.Base(key))
		if r.Method == "PUT" {
			b, e := io.ReadAll(r.Body)
			if e != nil || r.Header.Get("If-None-Match") != "*" {
				t.Error("unexpected request")
				w.WriteHeader(400)
				return
			}
			store[key] = b
			w.Header().Set("ETag", "\"sample\"")
			return
		}
		if b, ok := store[key]; ok && r.Method == "GET" {
			w.Write(b)
			return
		}
		w.WriteHeader(404)
	}))
	defer objects.Close()
	dir := t.TempDir()
	credentials := filepath.Join(dir, "s3.json")
	cfg := *config
	cfg.BackupEnabled = true
	cfg.BackupDirectory = dir
	cfg.BackupS3ConfigFile = credentials
	cfg.RDBAnalysisRemoteFetchEnabled = true
	cfg.RDBAnalysisRemoteFetchAuth = "secret"
	if e := os.WriteFile(credentials, []byte(fmt.Sprintf(`{"endpoint":%q,"bucket":"data-bucket","region":"test","prefix":"test","access_key_id":"fixture","secret_access_key":"test-only","allow_private_http":true}`, objects.URL)), 0600); e != nil {
		t.Fatal(e)
	}
	s := openTopomWithConfig(t, &cfg)
	defer s.Close()
	files := map[int][]byte{}
	for g := 1; g <= 2; g++ {
		raw := slotRDB(t, g, 800, time.Now().Unix()-int64(g))
		files[g] = raw
		export := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "GET" || r.URL.Path != "/codis/rdb/latest" || r.Header.Get("X-Codis-RDB-Auth") != "secret" || r.Header.Get("Authorization") != "" {
				t.Error("unexpected export request")
				w.WriteHeader(403)
				return
			}
			w.Write(raw)
		}))
		defer export.Close()
		seedGroupWithAddr(t, s, g, remoteFetchAddr(export))
	}
	api := newApiClient(s)
	path := api.encodeURL("/api/topom/rdb-analysis/backups/%s", api.xauth)
	var item backup.Summary
	if e := rpc.ApiPutJson(path, map[string]string{"action": "collect"}, &item); e != nil {
		t.Fatal(e)
	}
	for deadline := time.Now().Add(5 * time.Second); ; {
		var result backup.Set
		if e := rpc.ApiGetJson(path+"/"+item.ID, &result); e != nil {
			t.Fatal(e)
		}
		if result.State != "running" {
			if result.State != "done" || !result.Manifest || result.Uploaded != 2 {
				t.Fatal(result.Summary, result.Files)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("backup timeout")
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	prefix := "/data-bucket/test/" + cfg.ProductName + "/" + item.ID + "/"
	for id, raw := range files {
		if !bytes.Equal(store[fmt.Sprintf("%sgroup-%d.rdb", prefix, id)], raw) {
			t.Fatal("remote RDB mismatch")
		}
	}
	var result backup.Set
	if json.Unmarshal(store[prefix+"manifest.json"], &result) != nil || result.ID != item.ID || len(result.Files) != 2 || len(result.Topology.Slots) != MaxSlotNum {
		t.Fatal("invalid remote manifest")
	}
	if strings.Join(calls, ",") != "PUT group-1.rdb,GET group-1.rdb,PUT group-2.rdb,GET group-2.rdb,PUT manifest.json,GET manifest.json" {
		t.Fatal(calls)
	}
}
