//go:build unix

package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/utils/redis"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

func TestLeasePausedCoreWithLiveProxy(t *testing.T) {
	var p *proxy.Proxy
	var writes, queries atomic.Int32
	type observedStop struct {
		id   string
		body []byte
	}
	captured := make(chan observedStop, 1)
	// 用两个独立入口转发真实签名请求。仅在停服已经落盘时丢弃首个响应。
	relay := func(target string) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			out := r.Clone(r.Context())
			out.RequestURI = ""
			out.URL.Scheme = "http"
			out.URL.Host = target
			var raw []byte
			if r.Method == "PUT" {
				writes.Add(1)
				raw, _ = io.ReadAll(r.Body)
				out.Body = io.NopCloser(bytes.NewReader(raw))
			}
			res, err := http.DefaultTransport.RoundTrip(out)
			if err != nil {
				http.Error(w, "relay", 502)
				return
			}
			defer res.Body.Close()
			if r.Method == "PUT" && res.StatusCode == 200 {
				select {
				case captured <- observedStop{r.Header.Get(consoleauth.OperationHeader), raw}:
				default:
				}
				panic(http.ErrAbortHandler)
			}
			if r.Method == "GET" && strings.Contains(r.URL.Path, "/api/v1/operations/") && res.StatusCode == 200 {
				queries.Add(1)
			}
			for k, v := range res.Header {
				w.Header()[k] = v
			}
			w.WriteHeader(res.StatusCode)
			io.Copy(w, res.Body)
		}))
		t.Cleanup(srv.Close)
		return srv.Listener.Addr().String()
	}
	const key = "keep-route"
	slot := int(proxy.Hash([]byte(key)) % models.MaxSlotNum)
	f := newHA(t, 1, func(f *haFixture, s *clusterSpec) {
		srv := nodeServer(t, s.Name)
		cfg := proxy.NewDefaultConfig()
		cfg.ProductName, cfg.ProductAuth = s.Name, "backend-"+s.Name
		cfg.AdminAddr, cfg.ProxyAddr = "127.0.0.1:0", "127.0.0.1:0"
		cfg.ProxyHeapPlaceholder, cfg.ProxyMaxOffheapBytes = 0, 0
		var err error
		p, err = proxy.New(cfg, proxy.WithControl(s.ClusterIdentity, relay(f.manifest.Nodes["b"])+","+relay(f.manifest.Nodes["c"]), f.root.ForCluster(s.ID, s.Generation).Derive("proxy-control"), f.client))
		mustNode(t, err)
		t.Cleanup(func() { p.Close() })
		m := *p.Model()
		s.Resources = []models.Resource{srv, {Kind: "proxy", ID: "edge", Address: m.AdminAddr, Aliases: []string{m.ProxyAddr}, Token: m.Token, BootID: m.StartTime}}
		st := models.NewStore(f.client, s.Name)
		m.ReinitRequired = true
		m.StopDigest = ""
		mustNode(t, st.UpdateGroup(&models.Group{Id: 1, Servers: []*models.GroupServer{{Addr: srv.Address}}}))
		slots := make([]*models.SlotMapping, models.MaxSlotNum)
		for i := range slots {
			slots[i] = &models.SlotMapping{Id: i, GroupId: 1}
		}
		mustNode(t, st.UpdateSlotMappings(slots))
		mustNode(t, st.UpdateProxy(&m))
	})
	file := filepath.Join(t.TempDir(), "proxy.key")
	s := f.manifest.Clusters[0]
	mustNode(t, f.root.ForCluster(s.ID, s.Generation).Derive(consoleauth.Proxy).Save(file))
	t.Setenv("KIBIKV_CORE_KEY_FILE", file)
	mustNode(t, rpc.ConfigureCoreClient(consoleauth.Proxy))
	t.Cleanup(func() { os.Setenv("KIBIKV_CORE_KEY_FILE", ""); rpc.ConfigureCoreClient(consoleauth.Proxy) })
	m := p.Model()
	api := proxy.NewApiClient(m.AdminAddr)
	api.SetXAuth(m.ProductName, "backend-"+m.ProductName, m.Token)
	if err := api.FillSlots(&models.Slot{Id: slot}); err == nil || p.IsOnline() {
		t.Fatal("legacy command before admission")
	}
	children := map[string]*exec.Cmd{}
	for name := range f.manifest.Nodes {
		children[name] = f.start(t, name)
	}
	before := f.ready(t, 0, 0)
	if !p.IsOnline() {
		t.Fatal("not admitted")
	}
	user, err := redis.NewClient(m.ProxyAddr, "", 2*time.Second)
	mustNode(t, err)
	defer user.Close()
	_, err = user.Do("SET", key, "kept")
	mustNode(t, err)
	old := children[before.NodeID]
	mustNode(t, old.Process.Signal(syscall.SIGSTOP))
	value, err := user.Do("GET", key)
	mustNode(t, err)
	if value != "kept" {
		t.Fatalf("unexpected value %v", value)
	}
	after := f.ready(t, 0, before.Epoch)
	mustNode(t, old.Process.Signal(syscall.SIGCONT))
	persisted, err := models.NewStore(f.client, m.ProductName).LoadProxy(m.Token, true)
	mustNode(t, err)
	if persisted.AdmissionEpoch != after.Epoch || persisted.AdmissionDigest == "" || persisted.ReinitRequired || persisted.StopDigest != m.StopDigest {
		t.Fatal("missing verified receipt")
	}
	stale := models.Admission{Term: before, Token: m.Token, StartTime: m.StartTime}
	control := f.root.ForCluster(before.ID, before.Generation).Derive("proxy-control")
	if api.Admit(t.Context(), stale, nil, control) == nil || api.FillSlots(&models.Slot{Id: slot}) == nil {
		t.Fatal("accepted stale authority")
	}
	time.Sleep(1300 * time.Millisecond)
	if f.ready(t, 0, 0) != after {
		t.Fatal("resumed old Core interfered with takeover")
	}
	value, err = user.Do("GET", key)
	mustNode(t, err)
	if value != "kept" {
		t.Fatalf("unexpected value %v", value)
	}
	p.Close()
	if writes.Load() != 1 || queries.Load() != 1 {
		t.Fatalf("stop writes=%d confirmed lookups=%d", writes.Load(), queries.Load())
	}
	observed := <-captured
	// 使用新签名和同一操作号。相同内容可回读，语义等价但原文不同也必须拒绝。
	for _, changed := range []bool{false, true} {
		data := observed.body
		if changed {
			data = append(bytes.Clone(data), ' ')
		}
		uri := "/clusters/" + s.Name + "/api/topom/proxy/stopped/" + rpc.NewXAuth(s.Name)
		req, err := http.NewRequestWithContext(t.Context(), "PUT", "http://"+f.manifest.Nodes[after.NodeID]+uri, bytes.NewReader(data))
		mustNode(t, err)
		req.Header.Set(consoleauth.OperationHeader, observed.id)
		mustNode(t, f.root.ForCluster(s.ID, s.Generation).Derive(consoleauth.Proxy).Sign(req, consoleauth.Identity{Role: consoleauth.Proxy, User: consoleauth.Proxy}, time.Now()))
		res, err := http.DefaultClient.Do(req)
		mustNode(t, err)
		res.Body.Close()
		if changed && res.StatusCode != 409 || !changed && res.StatusCode != 200 {
			t.Fatalf("replay changed=%v, status=%d", changed, res.StatusCode)
		}
	}
	stopped, err := models.NewStore(f.client, m.ProductName).LoadProxy(m.Token, true)
	mustNode(t, err)
	if !stopped.StoppedFor(s.ClusterIdentity) || stopped.Stopped.Epoch != after.Epoch {
		t.Fatalf("missing durable confirmation after stopping the proxy: recorded=%t", stopped.Stopped != nil)
	}
	for _, node := range []string{"b", "c"} {
		var rec models.OperationReceipt
		addr := f.manifest.Nodes[node] + "/clusters/" + s.Name
		url := rpc.EncodeURL(addr, "/api/v1/operations/%s", stopped.Stopped.Receipt)
		mustNode(t, rpc.ApiGetJsonWithTimeout(url, &rec, time.Second))
		if rec.ID != stopped.Stopped.Receipt || rec.Name != s.Name || rec.Action != "proxy/stopped" {
			t.Fatal("wrong stop operation")
		}
	}
	for _, reader := range f.elections {
		rec, err := reader.Receipt(t.Context(), stopped.Stopped.Receipt, consoleauth.Proxy, consoleauth.Proxy)
		mustNode(t, err)
		if rec.Action != "proxy/stopped" || rec.State != "committed" || rec.Epoch != after.Epoch || len(rec.Digest) != 64 || rec.Revision <= stopped.Stopped.Revision || rec.Object != stopped.Token {
			t.Fatal("stop operation not queryable after commit")
		}
		if _, err = reader.Receipt(t.Context(), rec.ID, "other", consoleauth.Proxy); err == nil {
			t.Fatal("leaked receipt")
		}
	}
	staleBoot := *stopped
	staleBoot.StartTime += "changed"
	if staleBoot.StoppedFor(s.ClusterIdentity) {
		t.Fatal("proof reused for a different process")
	}
	for until := time.Now().Add(6 * time.Second); time.Now().Before(until); time.Sleep(100 * time.Millisecond) {
		v, err := f.elections[0].Observe(t.Context())
		mustNode(t, err)
		if v.Term.Phase == models.RecoveryOnly && v.Term.Epoch == after.Epoch {
			mustNode(t, children[after.NodeID].Process.Kill())
			for until := time.Now().Add(16 * time.Second); time.Now().Before(until); time.Sleep(80 * time.Millisecond) {
				view, err := f.elections[0].Observe(t.Context())
				mustNode(t, err)
				if view.Term.Epoch <= after.Epoch {
					continue
				}
				if view.Term.Phase == models.Ready {
					t.Fatal("no live proxy after takeover")
				}
				if view.Term.Phase != models.RecoveryOnly {
					continue
				}
				proof, err := models.NewStore(f.client, m.ProductName).LoadProxy(m.Token, true)
				mustNode(t, err)
				if !proof.StoppedFor(s.ClusterIdentity) || *proof.Stopped != *stopped.Stopped {
					t.Fatal("stop receipt lost at takeover")
				}
				return
			}
			t.Fatal("replacement did not enter recovery")
		}
	}
	t.Fatal("unreachable proxy did not block control writes")
}
