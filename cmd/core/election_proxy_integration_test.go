//go:build unix

package main

import (
	"os"
	"os/exec"
	"path/filepath"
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
	const key = "keep-route"
	slot := int(proxy.Hash([]byte(key)) % models.MaxSlotNum)
	f := newHA(t, 1, func(f *haFixture, s *clusterSpec) {
		srv := nodeServer(t, s.Name)
		cfg := proxy.NewDefaultConfig()
		cfg.ProductName, cfg.ProductAuth = s.Name, "backend-"+s.Name
		cfg.AdminAddr, cfg.ProxyAddr = "127.0.0.1:0", "127.0.0.1:0"
		cfg.ProxyHeapPlaceholder, cfg.ProxyMaxOffheapBytes = 0, 0
		var err error
		p, err = proxy.New(cfg, proxy.WithControl(s.ClusterIdentity, f.manifest.Nodes["b"]+","+f.manifest.Nodes["c"], f.root.ForCluster(s.ID, s.Generation).Derive("proxy-control"), f.client))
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
	stopped, err := models.NewStore(f.client, m.ProductName).LoadProxy(m.Token, true)
	mustNode(t, err)
	if !stopped.StoppedFor(s.ClusterIdentity) || stopped.Stopped.Epoch != after.Epoch {
		t.Fatalf("missing durable confirmation after stopping the proxy: recorded=%t", stopped.Stopped != nil)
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
