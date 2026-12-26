package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/models/etcd"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

func TestCatalogPrivateFilesAndCapacity(t *testing.T) {
	dir := t.TempDir()
	mustNode(t, os.Chmod(dir, 0700))
	m := nodeManifest{NodeID: "a", Nodes: map[string]string{"a": "a:1", "b": "b:1"}, Capacity: capacity{1, 2, 2, 1}, AdminAddr: "a:1", StateDir: t.TempDir(), ClusterDirectory: dir}
	s := clusterSpec{ClusterIdentity: models.ClusterIdentity{ID: uuid.NewString(), Name: "new", Generation: 1}, Mode: models.ManagedLease, HA: &leaseSettings{}}
	b, _ := json.Marshal(s)
	target := filepath.Join(dir, s.ID+".json")
	other := filepath.Join(dir, "other")
	mustNode(t, os.WriteFile(other, b, 0600))
	mustNode(t, os.Symlink(other, target))
	if _, err := m.catalogSpec(s.ClusterIdentity); err == nil {
		t.Fatal("followed symlink")
	}
	mustNode(t, os.Remove(target))
	mustNode(t, os.WriteFile(target, b, 0600))
	mustNode(t, os.Chmod(target, 0644))
	if _, err := m.catalogSpec(s.ClusterIdentity); err == nil {
		t.Fatal("accepted public file")
	}
	mustNode(t, os.Chmod(target, 0600))
	if _, err := m.catalogSpec(s.ClusterIdentity); err != nil {
		t.Fatal(err)
	}
	p := m.placement(s)
	entries := []etcd.CatalogEntry{{ClusterIdentity: s.ClusterIdentity, Placement: &p}}
	s.ID = uuid.NewString()
	s.Name = "next"
	if _, err := m.catalogBudget(entries, &s); err == nil {
		t.Fatal("lost budget reservation for draining cluster")
	}
	if _, err := m.catalogSpec(models.ClusterIdentity{ID: "../other", Name: "new", Generation: 1}); err == nil {
		t.Fatal("path not constrained")
	}
	if _, err := m.catalogBudget(entries, nil); err != nil {
		t.Fatal(err)
	}
}

// 固定集群和三个进程始终运行。新集群单独走登记、选主、排空、撤回和停止管理。
func TestCatalogLifecycle(t *testing.T) {
	f := newHA(t, 1, nil)
	m := &f.manifest
	m.ClusterDirectory = t.TempDir()
	mustNode(t, os.Chmod(m.ClusterDirectory, 0700))
	for node := range m.Nodes {
		f.start(t, node)
	}
	stable := f.ready(t, 0, 0)
	discovery := checkDiscovery(t, f)
	discovery("cluster0")
	s := nodeSpec(t, f.root, "orders")
	s.Mode = models.ManagedLease
	s.HA = &leaseSettings{SharedTasks: true, TTL: 5, Deadline: 3, Retry: 1, Drain: 4}
	path := filepath.Join(m.ClusterDirectory, s.ID+".json")
	raw, _ := json.Marshal(s)
	mustNode(t, os.WriteFile(path, raw, 0600))
	cfg := &coreConfig{CoordinatorArg: f.a}
	cfg.ClusterOp.Value = filepath.Join(t.TempDir(), "op.json")
	drain := uuid.NewString()
	op := func(action string, rev int64) error {
		b, _ := json.Marshal(clusterOperation{ClusterIdentity: s.ClusterIdentity, Action: action, Expected: rev, Isolated: true, DrainID: drain})
		mustNode(t, os.WriteFile(cfg.ClusterOp.Value, b, 0600))
		return runClusterOperation(*m, cfg)
	}
	status := func() *etcd.ClusterStatus {
		v, err := f.client.ClusterStatus(s.ClusterIdentity)
		mustNode(t, err)
		return v
	}
	await := func(ok func() bool) {
		t.Helper()
		for until := time.Now().Add(15 * time.Second); time.Now().Before(until); time.Sleep(50 * time.Millisecond) {
			if ok() {
				return
			}
		}
		t.Fatalf("catalog timeout: %+v", status())
	}
	routed := func(code int) bool {
		for _, addr := range m.Nodes {
			got, _ := signedNodeRequest(t, addr, "/clusters/"+s.Name+"/api/topom/leadership/"+rpc.NewXAuth(s.Name), s, f.root)
			if got != code {
				return false
			}
		}
		return true
	}
	mustNode(t, op("preflight", 0))
	b, _ := json.Marshal(map[string]any{"action": "register", "cluster_id": s.ID, "name": s.Name, "generation": 1, "isolation_confirmed": true})
	mustNode(t, os.WriteFile(cfg.ClusterOp.Value, b, 0600))
	if runClusterOperation(*m, cfg) == nil {
		t.Fatal("implicit registration revision")
	}
	mustNode(t, op("register", 0))
	if op("register", 0) == nil || !routed(404) {
		t.Fatal("implicit election or duplicate registration")
	}
	s.dynamic = true
	c, err := s.config(m.StateDir, m.AdminAddr)
	mustNode(t, err)
	eid, _ := f.client.InitialEndpointVersions()
	plan, _, auth, err := m.plan(s, c, eid)
	mustNode(t, err)
	entries, r, err := f.client.Catalog(context.Background())
	mustNode(t, err)
	if len(entries) != 2 {
		t.Fatal(entries)
	}
	rev := status().Revision
	old := etcd.CatalogAdmission{Revision: r, Placement: m.placement(s)}
	mustNode(t, op("enable-lease", rev))
	if err := f.client.EnableCatalog(plan, auth, rev, nil, old); err == nil {
		t.Fatal("stale admission")
	}
	waitLeader := func(after int64) models.Term {
		t.Helper()
		e, err := f.client.Election(plan, auth)
		mustNode(t, err)
		f.elections = append(f.elections[:1], e)
		await(func() bool { return routed(200) })
		return f.ready(t, 1, after)
	}
	first := waitLeader(0)
	discovery("cluster0", "orders")
	for _, addr := range m.Nodes {
		got, body := signedNodeRequest(t, addr, "/clusters/"+s.Name+"/api/topom/leadership/overview/"+rpc.NewXAuth(s.Name), s, f.root)
		var v struct {
			Node     string      `json:"node_id"`
			Epoch    models.Term `json:"leader"`
			Ready    bool        `json:"leader_ready"`
			Recovery *int64      `json:"recovery_ms"`
		}
		if got != http.StatusOK || json.Unmarshal([]byte(body), &v) != nil || v.Node != first.NodeID || !v.Ready || v.Recovery == nil || !v.Epoch.SameOwner(first) {
			t.Fatalf("wrong overview %d %s", got, body)
		}
	}
	if op("detach", status().Revision) == nil {
		t.Fatal("detached active lease")
	}
	mustNode(t, op("drain-lease", status().Revision))
	await(func() bool { return status().LockRevision == 0 && routed(404) })
	mustNode(t, op("abort-drain", status().Revision))
	second := waitLeader(first.Epoch)
	discovery("cluster0", "orders")
	mustNode(t, op("drain-lease", status().Revision))
	await(func() bool { return status().LockRevision == 0 })
	mustNode(t, op("disable-lease", status().Revision))
	if op("detach", rev) == nil {
		t.Fatal("stale detach")
	}
	mustNode(t, op("detach", status().Revision))
	await(func() bool { return status().State == "Detached" && routed(404) })
	discovery("cluster0")
	if op("handoff-legacy", status().Revision) == nil || op("register", 0) == nil {
		t.Fatal("detached name reservation bypass")
	}
	mustNode(t, op("reenroll", status().Revision))
	mustNode(t, op("register", status().Revision))
	mustNode(t, op("enable-lease", status().Revision))
	waitLeader(second.Epoch)
	discovery("cluster0", "orders")
	if current := f.ready(t, 0, 0); !current.SameOwner(stable) {
		t.Fatal("static cluster disrupted")
	}
}

func TestCatalogSnapshotAndMissingLocal(t *testing.T) {
	f := newHA(t, 0, nil)
	m := &f.manifest
	m.ClusterDirectory = t.TempDir()
	mustNode(t, os.Chmod(m.ClusterDirectory, 0700))
	m.DirectoryKey = filepath.Join(t.TempDir(), "gateway.key")
	mustNode(t, f.root.Save(m.DirectoryKey))
	n, err := newCoreNode(*m, f.a)
	mustNode(t, err)
	defer n.close()
	n.catalog.retiring = map[string]<-chan struct{}{}
	syncNow := func() { t.Helper(); _, err := n.syncCatalog(t.Context()); mustNode(t, err) }
	syncNow()
	n.routing.Store(true)
	directory := func(root consoleauth.Key, want int, count int) {
		t.Helper()
		r := httptest.NewRequest("GET", "http://"+n.addr+"/api/v1/clusters", nil)
		root.SignDirectory(r, time.Now())
		w := httptest.NewRecorder()
		n.ServeHTTP(w, r)
		var ids []models.ClusterIdentity
		if w.Code != want || want == 200 && (json.Unmarshal(w.Body.Bytes(), &ids) != nil || len(ids) != count) {
			t.Fatalf("directory %d %s", w.Code, w.Body)
		}
	}
	directory(f.root, 200, 0)
	directory(consoleauth.NewKey(), 403, 0)
	s := nodeSpec(t, f.root, "tenant")
	s.dynamic = true
	s.Mode = models.ManagedLease
	s.HA = &leaseSettings{}
	c, err := s.config(m.StateDir, m.AdminAddr)
	mustNode(t, err)
	eid, _ := f.client.InitialEndpointVersions()
	p, _, auth, err := m.plan(s, c, eid)
	mustNode(t, err)
	register := func(id models.ClusterIdentity) {
		x, err := f.a.NewClient("")
		mustNode(t, err)
		defer x.Close()
		mustNode(t, x.RegisterCluster(id, auth, nil, func(models.Resource) error { return nil }, 0))
	}
	register(s.ClusterIdentity)
	st, err := f.client.ClusterStatus(s.ClusterIdentity)
	mustNode(t, err)
	admission := func() etcd.CatalogAdmission {
		_, rev, err := f.client.Catalog(t.Context())
		mustNode(t, err)
		return etcd.CatalogAdmission{Revision: rev, Placement: m.placement(s)}
	}
	old := admission()
	register(models.ClusterIdentity{Name: "late", ID: uuid.NewString(), Generation: 1})
	if err := f.client.EnableCatalog(p, auth, st.Revision, nil, old); err == nil {
		t.Fatal("concurrent registration missed by budget")
	}
	mustNode(t, f.client.EnableCatalog(p, auth, st.Revision, nil, admission()))
	syncNow()
	if !n.catalog.unavailable(s.Name) || n.routes()[s.Name] != nil {
		t.Fatal("started without private config")
	}
	directory(f.root, 200, 1)
	directory(consoleauth.NewKey(), 403, 0)
	path := filepath.Join(m.ClusterDirectory, s.ID+".json")
	raw, _ := json.Marshal(s)
	mustNode(t, os.WriteFile(path, raw, 0600))
	syncNow()
	original := n.routes()[s.Name]
	if original == nil || n.catalog.unavailable(s.Name) {
		t.Fatal("missing route after local repair")
	}
	mustNode(t, os.Remove(path))
	syncNow()
	if n.routes()[s.Name] != original {
		t.Fatal("local unlink detached cluster")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := n.syncCatalog(ctx); err == nil || n.routes()[s.Name] != original {
		t.Fatal("unavailable snapshot detached cluster")
	}
}

// 每次读独立 nonce。跨节点仍须同一作用域，版本只前进，且签名覆盖准确的响应字节。
func checkDiscovery(t *testing.T, f *haFixture) func(...string) {
	t.Helper()
	var scope string
	var last int64
	return func(names ...string) {
		t.Helper()
		slices.Sort(names)
		for _, host := range f.manifest.Nodes {
			req, err := http.NewRequestWithContext(t.Context(), "GET", "http://"+host+"/api/v1/clusters", nil)
			mustNode(t, err)
			nonce := uuid.NewString()
			req.Header.Set(consoleauth.DirectoryNonceHeader, nonce)
			f.root.SignDirectory(req, time.Now())
			resp, err := http.DefaultClient.Do(req)
			mustNode(t, err)
			body, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			mustNode(t, err)
			key, rev, err := f.root.CheckDirectoryProof(resp.Header.Get(consoleauth.DirectoryProofHeader), nonce, body)
			if err != nil || resp.StatusCode != 200 || key == "" || scope != "" && key != scope || rev < last {
				t.Fatalf("invalid discovery status=%d rev=%d previous=%d err=%v", resp.StatusCode, rev, last, err)
			}
			scope, last = key, rev
			var ids []models.ClusterIdentity
			mustNode(t, json.Unmarshal(body, &ids))
			var got []string
			for _, v := range ids {
				got = append(got, v.Name)
			}
			slices.Sort(got)
			if !slices.Equal(got, names) {
				t.Fatal(got, names)
			}
		}
	}
}

func TestCatalogStaticProofAndRevocation(t *testing.T) {
	other := consoleauth.NewKey()
	f := newHA(t, 2, func(f *haFixture, s *clusterSpec) {
		if s.Name == "cluster1" {
			copy := nodeSpec(t, other, s.Name)
			copy.Mode, copy.HA = s.Mode, s.HA
			*s = copy
		}
	})
	for node := range f.manifest.Nodes {
		f.start(t, node)
	}
	f.ready(t, 0, 0)
	f.ready(t, 1, 0)
	first := checkDiscovery(t, f)
	first("cluster0")
	alternate := *f
	alternate.root = other
	second := checkDiscovery(t, &alternate)
	second("cluster1")
	s := f.manifest.Clusters[0]
	cfg, err := s.config(f.manifest.StateDir, f.manifest.AdminAddr)
	mustNode(t, err)
	eid, _ := f.client.InitialEndpointVersions()
	plan, _, auth, err := f.manifest.plan(s, cfg, eid)
	mustNode(t, err)
	status, err := f.client.ClusterStatus(s.ClusterIdentity)
	mustNode(t, err)
	mustNode(t, f.client.ChangeLeaseMode("drain-lease", plan, auth, status.Revision, uuid.NewString()))
	first()
	second("cluster1")
}

func TestCatalogDrainedBeforeStartup(t *testing.T) {
	other := consoleauth.NewKey()
	f := newHA(t, 2, func(f *haFixture, s *clusterSpec) {
		if s.Name == "cluster1" {
			copy := nodeSpec(t, other, s.Name)
			copy.Mode, copy.HA = s.Mode, s.HA
			*s = copy
		}
	})
	s := f.manifest.Clusters[0]
	cfg, err := s.config(f.manifest.StateDir, f.manifest.AdminAddr)
	mustNode(t, err)
	eid, _ := f.client.InitialEndpointVersions()
	plan, _, auth, err := f.manifest.plan(s, cfg, eid)
	mustNode(t, err)
	status, err := f.client.ClusterStatus(s.ClusterIdentity)
	mustNode(t, err)
	mustNode(t, f.client.ChangeLeaseMode("drain-lease", plan, auth, status.Revision, uuid.NewString()))
	for node := range f.manifest.Nodes {
		f.start(t, node)
	}
	f.ready(t, 1, 0)
	checkDiscovery(t, f)()
	for _, addr := range f.manifest.Nodes {
		code, _ := signedNodeRequest(t, addr, "/clusters/"+s.Name+"/api/topom/leadership/"+rpc.NewXAuth(s.Name), s, f.root)
		if code != 404 {
			t.Fatalf("drained cluster returned %d", code)
		}
	}
	alternate := *f
	alternate.root = other
	checkDiscovery(t, &alternate)("cluster1")
}

func TestCatalogVersionBarrier(t *testing.T) {
	var state catalogRuntime
	if !state.checkRevision(7) || state.checkRevision(6) || !state.checkRevision(7) || !state.checkRevision(8) || state.checkRevision(0) {
		t.Fatal("stale snapshot crossed publication barrier")
	}
}

// 发布时再看已经验证的最高目录版本，旧加载者不能复活被撤销的集群。
func TestCatalogLatePublication(t *testing.T) {
	c := &catalogRuntime{wake: make(chan struct{}, 1)}
	a := etcd.CatalogEntry{ClusterIdentity: models.ClusterIdentity{Name: "a", ID: uuid.NewString(), Generation: 1}, Revision: 100, Active: true, Authority: "old"}
	b := etcd.CatalogEntry{ClusterIdentity: models.ClusterIdentity{Name: "b", ID: uuid.NewString(), Generation: 1}, Revision: 102, Active: true}
	if !c.observeEntries([]etcd.CatalogEntry{a, b}, 103) || !c.observeEntries([]etcd.CatalogEntry{b, a}, 103) {
		t.Fatal("unstable order")
	}
	conflict := a
	conflict.Authority = "revoked"
	if c.observeEntries([]etcd.CatalogEntry{conflict, b}, 103) {
		t.Fatal("same revision conflict")
	}
	started := make(chan struct{})
	resume := make(chan struct{})
	late := make(chan bool, 1)
	go func() {
		close(started)
		<-resume
		late <- c.publish(t.Context(), 103, func() { c.snapshot.Store(&catalogRoutes{loaded: map[string]*ClusterRuntime{"a": {}}, revision: 103}) })
	}()
	<-started
	conflict.Active = false
	conflict.Revision = 104
	b.Revision = 105
	stable := &ClusterRuntime{}
	if !c.observeEntries([]etcd.CatalogEntry{conflict, b}, 105) || !c.publish(t.Context(), 105, func() {
		c.snapshot.Store(&catalogRoutes{loaded: map[string]*ClusterRuntime{"b": stable}, revision: 105})
	}) {
		t.Fatal("new directory not applied")
	}
	close(resume)
	if <-late || c.snapshot.Load().revision != 105 || c.snapshot.Load().loaded["b"] != stable || c.snapshot.Load().loaded["a"] != nil || len(c.wake) != 1 || c.stale.Load() != 1 {
		t.Fatal("stale publication")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if c.publish(ctx, 105, func() { t.Error("cancelled publication") }) || c.publish(t.Context(), 106, func() { t.Error("unverified version") }) {
		t.Fatal("unconfirmed directory")
	}
	if !c.observeEntries(nil, 107) || !c.publish(t.Context(), 107, func() { c.snapshot.Store(&catalogRoutes{loaded: map[string]*ClusterRuntime{}, revision: 107}) }) || len(c.snapshot.Load().loaded) != 0 {
		t.Fatal("empty confirmed directory blocked")
	}
}

func TestCatalogCancelledStageNeverCampaigns(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	c := &clusterElection{ctx: ctx, cancel: cancel, published: make(chan struct{}), done: make(chan struct{})}
	go c.run()
	cancel()
	<-c.done
	if c.attempts.Load() != 0 || c.current.Load() != nil {
		t.Fatal("staged election ran")
	}
}

func TestCatalogPlacementNeedsCompleteView(t *testing.T) {
	n := &CoreNode{manifest: nodeManifest{NodeID: "a", Nodes: map[string]string{"a": "a:1", "b": "b:1"}}}
	spec := clusterSpec{ClusterIdentity: models.ClusterIdentity{Name: "added", Generation: 1, ID: uuid.NewString()}, dynamic: true, revision: 103}
	plan := n.manifest.placement(spec)
	entries := []etcd.CatalogEntry{{ClusterIdentity: spec.ClusterIdentity, Placement: &plan, Active: true, Revision: 103, Authority: "first"}}
	view := catalogRoutes{revision: 102, loaded: map[string]*ClusterRuntime{}, proof: catalogProof(nil)}
	if n.placementComplete(view, entries) {
		t.Fatal("old pool missed new registration")
	}
	view.revision = 103
	view.proof = catalogProof(entries)
	if n.placementComplete(view, entries) {
		t.Fatal("approved but not loaded")
	}
	view.loaded[spec.Name] = &ClusterRuntime{spec: spec}
	if !n.placementComplete(view, entries) {
		t.Fatal("complete view rejected")
	}
	entries[0].Authority = "new"
	if n.placementComplete(view, entries) {
		t.Fatal("stale authorization")
	}
}
