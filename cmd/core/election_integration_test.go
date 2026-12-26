package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	coordarg "github.com/realli07kkk/kibikv/cmd/internal/coordinator"
	"github.com/realli07kkk/kibikv/internal/oteltest"
	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/coreclient"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/models/etcd"
	"github.com/realli07kkk/kibikv/pkg/telemetry"
	"github.com/realli07kkk/kibikv/pkg/topom"
	"github.com/realli07kkk/kibikv/pkg/utils/redis"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

type haFixture struct {
	a         coordarg.Args
	client    *etcd.Client
	root      consoleauth.Key
	manifest  nodeManifest
	elections []*etcd.Election
}

func newHA(t *testing.T, count int, setup func(*haFixture, *clusterSpec)) *haFixture {
	t.Helper()
	t.Setenv("KIBIKV_OTEL_ENABLED", "false")
	a := testCoordinator(t)
	client, err := a.NewClient("")
	mustNode(t, err)
	t.Cleanup(func() { client.Close() })
	m := nodeManifest{NodeID: "a", Nodes: map[string]string{"a": loopback(t), "b": loopback(t), "c": loopback(t)}, Capacity: capacity{4, 8, 8, 2}, StateDir: filepath.Join(t.TempDir(), "state")}
	m.AdminAddr = m.Nodes["a"]
	f := &haFixture{a: a, manifest: m, root: consoleauth.NewKey(), client: client}
	for i := 0; i < count; i++ {
		s := nodeSpec(t, f.root, fmt.Sprintf("cluster%d", i))
		s.Mode = models.ManagedLease
		s.HA = &leaseSettings{Writes: i%2 == 0, TTL: 5, Deadline: 3, Retry: 1, Drain: 4}
		if setup != nil {
			setup(f, &s)
		}
		m.Clusters = append(m.Clusters, s)
	}
	m.platform = f.manifest.platform
	for _, s := range m.Clusters {
		cfg, err := s.config(m.StateDir, m.AdminAddr)
		mustNode(t, err)
		id, _ := client.InitialEndpointVersions()
		plan, _, auth, err := m.plan(s, cfg, id)
		mustNode(t, err)
		init, err := a.NewClient("")
		mustNode(t, err)
		err = init.PrepareCluster(s.ClusterIdentity, auth, s.Resources, func(models.Resource) error { return nil })
		init.Close()
		mustNode(t, err)
		status, err := client.ClusterStatus(s.ClusterIdentity)
		mustNode(t, err)
		mustNode(t, client.ChangeLeaseMode("enable-lease", plan, auth, status.Revision, ""))
		e, err := client.Election(plan, auth)
		mustNode(t, err)
		f.elections = append(f.elections, e)
		f.manifest.Clusters = append(f.manifest.Clusters, s)
	}
	return f
}

func (f *haFixture) start(t *testing.T, name string) *exec.Cmd {
	t.Helper()
	return f.startAt(t, name, filepath.Join(t.TempDir(), "state"))
}

func (f *haFixture) startAt(t *testing.T, name, dir string) *exec.Cmd {
	t.Helper()
	m := f.manifest
	m.NodeID = name
	m.AdminAddr = m.Nodes[name]
	m.StateDir = dir
	b, err := json.Marshal(m)
	mustNode(t, err)
	file := filepath.Join(t.TempDir(), "node.json")
	mustNode(t, os.WriteFile(file, b, 0600))
	cmd := exec.Command(os.Args[0], "-test.run="+coreStartupHelperRun)
	cmd.Env = append(os.Environ(), coreStartupHelperEnv+"=1", coreStartupArgsEnv+"=--clusters="+file+"\n--etcd="+f.a.EndpointsFlag)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	child(t, cmd)
	return cmd
}

func (f *haFixture) ready(t *testing.T, i int, after int64) models.Term {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 18*time.Second)
	defer cancel()
	var last models.Term
	var err error
	for ctx.Err() == nil {
		var v etcd.LeadershipView
		v, err = f.elections[i].Observe(ctx)
		if err == nil {
			last = v.Term
			if last.Phase == models.Ready && last.Epoch > after {
				// etcd 发布 Ready 早于 Master 读回和本地开放。验收同时要求进程探针通过。
				probe, stop := context.WithTimeout(ctx, time.Second)
				req, err := http.NewRequestWithContext(probe, "GET", "http://"+f.manifest.Nodes[last.NodeID]+"/clusters/"+last.Name+"/health/leader", nil)
				mustNode(t, err)
				res, err := http.DefaultClient.Do(req)
				if err == nil {
					res.Body.Close()
				}
				stop()
				if err == nil && res.StatusCode == http.StatusOK {
					return last
				}
			}
		}
		time.Sleep(60 * time.Millisecond)
	}
	if addr := f.manifest.Nodes[last.NodeID]; addr != "" {
		s := f.manifest.Clusters[i]
		_, b := signedNodeRequest(t, addr, "/clusters/"+s.Name+"/api/topom/leadership/"+rpc.NewXAuth(s.Name), s, f.root)
		t.Log(b)
	}
	t.Fatalf("cluster %d not ready after %d: %+v %v", i, after, last, err)
	return models.Term{}
}

func (f *haFixture) request(t *testing.T, i int, ingress, method, path, op, body string, want int) string {
	t.Helper()
	s := f.manifest.Clusters[i]
	r, err := http.NewRequestWithContext(t.Context(), method, "http://"+f.manifest.Nodes[ingress]+"/clusters/"+s.Name+path, bytes.NewBufferString(body))
	mustNode(t, err)
	if op != "" {
		r.Header.Set(consoleauth.OperationHeader, op)
	}
	key := f.root.ForCluster(s.ID, s.Generation).Derive(consoleauth.Admin)
	mustNode(t, key.Sign(r, consoleauth.Identity{User: "alice", Role: consoleauth.Admin, Product: s.ID}, time.Now()))
	resp, err := http.DefaultClient.Do(r)
	mustNode(t, err)
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	mustNode(t, err)
	if resp.StatusCode != want {
		t.Fatalf("%s %s at %s got %d, want %d: %.512s", method, path, ingress, resp.StatusCode, want, b)
	}
	return string(b)
}

func operationID(t *testing.T) string {
	u, err := uuid.NewV7()
	mustNode(t, err)
	return u.String()
}

// 已受理的迁移和存在未决投递的共享任务都必须阻止降级。
// 核实拒绝类型、目录和控制版本，再按原操作号读取同一回执。
func (f *haFixture) checkPendingDowngrade(t *testing.T, op string, transfer bool) {
	t.Helper()
	s := f.manifest.Clusters[0]
	c, err := s.config(f.manifest.StateDir, f.manifest.AdminAddr)
	mustNode(t, err)
	eid, _ := f.client.InitialEndpointVersions()
	plan, _, authority, err := f.manifest.plan(s, c, eid)
	mustNode(t, err)
	read := func() models.OperationReceipt {
		r, err := f.elections[0].Receipt(t.Context(), op, "alice", consoleauth.Admin)
		mustNode(t, err)
		if r.ID != op || r.Revision <= 0 || r.ClusterIdentity != s.ClusterIdentity {
			t.Fatal("missing original receipt")
		}
		return r
	}
	original := read()
	status, err := f.client.ClusterStatus(s.ClusterIdentity)
	mustNode(t, err)
	err = f.client.ChangeLeaseMode("drain-lease", plan, authority, status.Revision, uuid.NewString())
	if transfer {
		if etcd.Classify(err) != etcd.KindRejected || original.Action != "slot-move" || original.State == models.MoveDone {
			t.Fatal("active transfer did not block downgrade", err, original.State)
		}
	} else if !errors.Is(err, etcd.ErrUnsafe) || original.Action != "tasks/create" {
		t.Fatal("pending notification did not block downgrade", err)
	}
	after, err := f.client.ClusterStatus(s.ClusterIdentity)
	mustNode(t, err)
	again := read()
	if after.Revision != status.Revision || after.State != status.State || after.Mode != status.Mode || again.Revision != original.Revision || again.State != original.State || again.Digest != original.Digest {
		t.Fatal("rejected downgrade changed ownership or operation")
	}
}

func TestLeaseThreeNodesSixClusters(t *testing.T) {
	f := newHA(t, 6, nil)
	children := map[string]*exec.Cmd{}
	for name := range f.manifest.Nodes {
		children[name] = f.start(t, name)
	}
	var terms []models.Term
	for i := range f.elections {
		terms = append(terms, f.ready(t, i, 0))
	}
	lost := terms[0].NodeID
	follower := ""
	for name := range children {
		if name != lost {
			follower = name
			break
		}
	}
	auth := rpc.NewXAuth(terms[0].Name)
	f.request(t, 0, follower, "GET", "/topom/model", "", "", 200)
	op := operationID(t)
	create := "/api/topom/group/create/" + auth + "/7"
	f.request(t, 0, follower, "PUT", create, op, "", 200)
	f.request(t, 0, lost, "PUT", create, op, "", 200)
	f.request(t, 0, follower, "PUT", create+"1", op, "", 409)
	f.request(t, 1, follower, "PUT", "/api/topom/group/create/"+rpc.NewXAuth(terms[1].Name)+"/9", operationID(t), "", 409)
	f.request(t, 0, lost, "PUT", "/api/topom/group/promote/"+auth+"/7/abc", operationID(t), "", 409)
	mustNode(t, children[lost].Process.Kill())
	start := time.Now()
	changed := 0
	for i, term := range terms {
		if term.NodeID != lost {
			continue
		}
		after := f.ready(t, i, term.Epoch)
		if after.NodeID == lost {
			t.Fatal("dead core elected")
		}
		changed++
	}
	if changed == 6 {
		t.Fatal("node capacity exceeded")
	}
	t.Logf("recovered %d of 6 clusters in %s", changed, time.Since(start))
	for i, term := range terms {
		if term.NodeID != lost && f.ready(t, i, 0) != term {
			t.Fatal("unrelated cluster changed term")
		}
	}
	file := filepath.Join(t.TempDir(), "cli.key")
	mustNode(t, f.root.ForCluster(terms[0].ID, terms[0].Generation).Derive(consoleauth.CLI).Save(file))
	t.Setenv("KIBIKV_CORE_KEY_FILE", file)
	mustNode(t, rpc.ConfigureCoreClient(consoleauth.CLI))
	t.Cleanup(func() { os.Setenv("KIBIKV_CORE_KEY_FILE", ""); rpc.ConfigureCoreClient(consoleauth.CLI) })
	api := topom.NewApiClient(f.manifest.Nodes[lost] + "," + f.manifest.Nodes[follower] + "/clusters/" + terms[0].Name)
	api.SetXAuth(terms[0].Name)
	_, err := api.Model()
	mustNode(t, err)
	mustNode(t, api.CreateGroup(12))
	mustNode(t, api.RemoveGroup(12))
	if _, err = api.Stats(); err != nil {
		t.Fatal(err)
	}
	rec := f.request(t, 0, follower, "GET", "/api/v1/operations/"+op, "", "", 200)
	if !strings.Contains(rec, op) {
		t.Fatal(rec)
	}
	after := f.ready(t, 0, terms[0].Epoch)
	f.start(t, lost)
	stepID := operationID(t)
	// 在真实 Core 返回成功后截断回执。客户端只知道原号，不能从旧地址推断结果。
	var submissions, committed atomic.Int32
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "PUT" || r.Header.Get(consoleauth.OperationHeader) != stepID {
			t.Error("unexpected handoff request")
			http.Error(w, "invalid", 400)
			return
		}
		submissions.Add(1)
		out := r.Clone(r.Context())
		out.RequestURI = ""
		out.URL.Scheme = "http"
		out.URL.Host = f.manifest.Nodes[follower]
		res, err := http.DefaultTransport.RoundTrip(out)
		if err != nil {
			t.Error(err)
			http.Error(w, "relay", 502)
			return
		}
		defer res.Body.Close()
		if res.StatusCode != 200 {
			t.Error("handoff did not commit", res.StatusCode)
			http.Error(w, "relay", 502)
			return
		}
		committed.Add(1)
		panic(http.ErrAbortHandler)
	}))
	defer relay.Close()
	identity := after.ClusterIdentity
	signer := f.root.ForCluster(identity.ID, identity.Generation).Derive(consoleauth.Admin)
	pool, err := coreclient.New(http.DefaultTransport, relay.Listener.Addr().String(), func(r *http.Request) error {
		return signer.Sign(r, consoleauth.Identity{User: "alice", Role: consoleauth.Admin, Product: identity.ID}, time.Now())
	})
	mustNode(t, err)
	stepBody := fmt.Sprintf(`{"expected_epoch":%d,"confirm":true}`, after.Epoch)
	req, err := http.NewRequestWithContext(t.Context(), "PUT", relay.URL+"/clusters/"+identity.Name+"/api/topom/leadership/step-down/"+auth, strings.NewReader(stepBody))
	mustNode(t, err)
	req.Header.Set(consoleauth.OperationHeader, stepID)
	reply, err := pool.RoundTrip(req)
	mustNode(t, err)
	reply.Body.Close()
	if submissions.Load() != 1 || committed.Load() != 1 || reply.StatusCode != 503 || reply.Header.Get(consoleauth.OperationHeader) != stepID || reply.Header.Get("X-Kibikv-Outcome") != "unknown" {
		t.Fatal("lost reply was retried or treated as success", reply.StatusCode, submissions.Load())
	}
	next := f.ready(t, 0, after.Epoch)
	if next.NodeID == after.NodeID {
		t.Fatal("outgoing leader reclaimed immediately")
	}
	var revision int64
	for _, node := range []string{next.NodeID, after.NodeID} {
		var receipt models.OperationReceipt
		raw := f.request(t, 0, node, "GET", "/api/v1/operations/"+stepID, "", "", 200)
		mustNode(t, json.Unmarshal([]byte(raw), &receipt))
		if receipt.ID != stepID || receipt.State != "committed" || receipt.Epoch != after.Epoch || receipt.Revision <= 0 || revision != 0 && receipt.Revision != revision {
			t.Fatal("inconsistent handoff confirmation", receipt.State, receipt.Epoch, receipt.Revision)
		}
		revision = receipt.Revision
	}
	if err := f.elections[0].Release(t.Context(), after); err == nil {
		t.Fatal("late release accepted")
	}
	if f.ready(t, 0, 0) != next {
		t.Fatal("late release disturbed new owner")
	}
}

func TestLeaseIndependentWatchdogs(t *testing.T) {
	f := newHA(t, 3, nil)
	n, err := newCoreNode(f.manifest, f.a)
	mustNode(t, err)
	defer n.close()
	mustNode(t, n.startAll())
	server := &http.Server{Handler: n}
	go server.Serve(n.listener)
	defer server.Close()
	terms := make([]models.Term, 3)
	active := make([]*tenure, 3)
	for i := range terms {
		terms[i] = f.ready(t, i, 0)
		active[i] = n.clusters[terms[i].Name].election.current.Load()
		if active[i] == nil || !active[i].ready() {
			t.Fatal("expected active tenure")
		}
	}
	// 占满普通调度名额并压住一个排队项，续租和独立核对不能依靠这个队列。
	for i := 0; i <= nodeClaims; i++ {
		turn := newWorkTurn()
		n.claims.offer(turn, 1, time.Now())
		defer func() { n.claims.retire(turn, time.Now()) }()
		if (i < nodeClaims) != (len(turn.grant) == 1) {
			t.Fatal("ordinary queue not saturated")
		}
	}
	// 分别阻塞实际串行路径、断开数据/KV 客户端。租约客户端和第三个空闲集群保持连通。
	stalled, disconnected, idle := active[0], active[1], active[2]
	if !stalled.enter(t.Context()) {
		t.Fatal("failed to hold gate")
	}
	defer stalled.leave()
	start := time.Now()
	previousLease := []int64{stalled.lastLease.Load(), disconnected.lastLease.Load()}
	mustNode(t, disconnected.controller.clients[1].Close())
	time.Sleep(2300 * time.Millisecond)
	if stalled.ready() || disconnected.ready() || !idle.ready() {
		t.Fatalf("admission: stalled=%t progress_age=%s checking=%t, disconnected=%t kv_age=%s, idle=%t", stalled.ready(), stalled.age(&stalled.lastProgress), stalled.checkPending.Load(), disconnected.ready(), disconnected.age(&disconnected.lastKV), idle.ready())
	}
	// 两个集群在故障发生后都必须收到新的真实续租确认。不能等另一个集群切换后再要求它继续续租。
	for i, v := range active[:2] {
		if v.lastLease.Load() <= previousLease[i] || !v.leaseOK.Load() {
			t.Fatalf("no independent renewal for %s after fault", terms[i].Name)
		}
	}
	for _, v := range active[:2] {
		select {
		case <-v.ctx.Done():
			t.Logf("%s stopped in %s: %v", v.controller.plan.Name, time.Since(start), context.Cause(v.ctx))
		case <-time.After(2500 * time.Millisecond):
			t.Fatal("watchdog missed cancellation")
		}
		if v.valid() || v.ready() {
			t.Fatal("stale worker regained permission")
		}
	}
	// 等协调器自然删除原租约锁。即使后来同一节点再次成为 Master，也不能复用原选主版本。
	for until := time.Now().Add(9 * time.Second); time.Now().Before(until); time.Sleep(100 * time.Millisecond) {
		expired := 0
		for i, term := range terms[:2] {
			v, err := f.elections[i].Observe(t.Context())
			mustNode(t, err)
			if v.Term.Epoch != term.Epoch {
				expired++
			}
		}
		if expired == 2 {
			t.Logf("both locks expired in %s", time.Since(start))
			if !idle.ready() || f.ready(t, 2, 0) != terms[2] {
				t.Fatal("healthy cluster lost ownership")
			}
			return
		}
	}
	t.Fatal("old lease remained after deadline")
}

func TestLeaseCapacityAdmission(t *testing.T) {
	m := nodeManifest{NodeID: "a", Nodes: map[string]string{"a": "a:1", "b": "b:2", "c": "c:3"}, Capacity: capacity{2, 2, 1, 1}}
	for i := 0; i < 5; i++ {
		m.Clusters = append(m.Clusters, clusterSpec{ClusterIdentity: models.ClusterIdentity{ID: uuid.NewString()}, Mode: models.ManagedLease})
	}
	if _, err := newBudget(m, "a:1"); err == nil {
		t.Fatal("accepted impossible N-1 load")
	}
	m.Clusters = m.Clusters[:4]
	b, err := newBudget(m, "a:1")
	mustNode(t, err)
	v := capacity{Clusters: 1, Servers: 1}
	if !b.reserve(v) || b.reserve(v) {
		t.Fatal("concurrent recovery cap")
	}
	b.recovered()
	if !b.reserve(v) {
		t.Fatal("recovery not released")
	}
	b.recovered()
	if b.reserve(v) {
		t.Fatal("accepted active cluster over cap")
	}
	b.release(v)
	if !b.reserve(v) {
		t.Fatal("active capacity not returned")
	}
}

func TestLeaseLateProgressCannotRevive(t *testing.T) {
	c := &clusterElection{plan: models.ControlPlan{Retry: 1, Deadline: 3}}
	x := &tenure{born: time.Now().Add(-2500 * time.Millisecond), controller: c}
	x.ctx, x.cancel = context.WithCancelCause(t.Context())
	defer x.cancel(nil)
	x.view.Store(&etcd.LeadershipView{Term: models.Term{Leadership: models.Leadership{Phase: models.Ready}}})
	x.blocker.Store("")
	x.leaseOK.Store(true)
	x.kvOK.Store(true)
	x.progressOK.Store(true)
	if !x.valid() || x.ready() {
		t.Fatal("stall admitted before the next supervisor tick")
	}
	x.born = time.Now().Add(-3500 * time.Millisecond)
	x.lastLease.Store(int64(3 * time.Second))
	x.lastKV.Store(int64(3 * time.Second))
	x.progress()
	if x.ready() || x.ctx.Err() == nil || x.lastProgress.Load() != 0 {
		t.Fatal("late receipt revived expired term")
	}
}

func TestLeaseProbesAndTelemetry(t *testing.T) {
	f := newHA(t, 2, func(_ *haFixture, s *clusterSpec) { s.HA.Mode = models.FailoverObserve; s.HA.SharedTasks = true })
	f.manifest.ClusterDirectory = t.TempDir()
	mustNode(t, os.Chmod(f.manifest.ClusterDirectory, 0700))
	recv := oteltest.Start(t)
	n, err := newCoreNode(f.manifest, f.a)
	mustNode(t, err)
	defer n.close()
	mustNode(t, n.startAll())
	srv := &http.Server{Handler: n}
	go srv.Serve(n.listener)
	defer srv.Close()
	probe := func(path string, want int) {
		t.Helper()
		res, err := http.Get("http://" + n.addr + path)
		mustNode(t, err)
		res.Body.Close()
		if res.StatusCode != want {
			t.Fatalf("probe %s %d", path, res.StatusCode)
		}
	}
	probe("/health/live", 200)
	probe("/health/ready", 200)
	probe("/clusters/absent/health/leader", 503)
	for i, s := range f.manifest.Clusters {
		f.ready(t, i, 0)
		path := "/clusters/" + s.Name
		probe(path+"/health/leader", 200)
		code, _ := signedNodeRequest(t, n.addr, path+"/api/topom/model?min_revision=900000000", s, f.root)
		if code != 503 {
			t.Fatal("stale read accepted", code)
		}
		code, _ = signedNodeRequest(t, n.addr, path+"/api/topom/model?cluster=another", s, f.root)
		if code != 400 {
			t.Fatal("redundant selector accepted", code)
		}
		code, _ = signedNodeRequest(t, n.addr, path+"/api/topom/model", s, consoleauth.NewKey())
		if code != 403 {
			t.Fatal("foreign control identity", code)
		}
		req, err := http.NewRequest("GET", "http://"+n.addr+path+"/topom/model", nil)
		mustNode(t, err)
		req.Header.Set(consoleauth.HopHeader, "fake-hop")
		mustNode(t, f.root.ForCluster(s.ID, s.Generation).Derive(consoleauth.Admin).Sign(req, consoleauth.Identity{User: "alice", Role: consoleauth.Admin, Product: s.ID}, time.Now()))
		res, err := http.DefaultClient.Do(req)
		mustNode(t, err)
		res.Body.Close()
		if res.StatusCode != 409 {
			t.Fatal("forged hop", res.StatusCode)
		}
		legacy, err := http.NewRequest("PUT", "http://"+n.addr+path+"/api/topom/group/promote/"+rpc.NewXAuth(s.Name)+"/1/node", nil)
		mustNode(t, err)
		mustNode(t, f.root.ForCluster(s.ID, s.Generation).Derive(consoleauth.HA).Sign(legacy, consoleauth.Identity{Role: consoleauth.HA, User: consoleauth.HA}, time.Now()))
		denied, err := http.DefaultClient.Do(legacy)
		mustNode(t, err)
		denied.Body.Close()
		if denied.StatusCode != 403 {
			t.Fatal("legacy HA accepted", denied.StatusCode)
		}
	}
	// 只给本轮填充一次普通计划，核对真实 OTLP 的桶、单位和试排次数。
	n.plans.lookup(t.Context(), capacity{4, 8, 8, 2}, map[string]capacity{"a": {}}, []placementNeed{{ID: "sample", Nodes: []string{"a"}}}, 777, nil, nil)
	n.otel.Close()
	products := map[string]string{}
	for _, spec := range f.manifest.Clusters {
		products[spec.ID] = spec.Name
	}
	recv.CheckAdditions(t, "core", products)
	for _, key := range []string{"placement_steps", "reconcile_wait_seconds"} {
		m := recv.Metrics["kibikv_core_catalog_"+key]
		if m.GetHistogram() == nil || m.GetUnit() != map[string]string{"placement_steps": "1", "reconcile_wait_seconds": "s"}[key] {
			t.Fatal("node histogram", key, m)
		}
		if key == "placement_steps" {
			var count uint64
			for _, pt := range m.GetHistogram().GetDataPoints() {
				count += pt.GetCount()
			}
			if count == 0 {
				t.Fatal("missing search distribution")
			}
		}
	}
	var unavailable int64
	for _, pt := range recv.Metrics["kibikv_core_revision_rereads_total"].GetSum().GetDataPoints() {
		unavailable += pt.GetAsInt()
	}
	if unavailable != 2 {
		t.Fatal("missing rejected revisions", unavailable)
	}
	if pts := recv.Metrics["kibikv_core_feature_rejections_total"].GetSum().GetDataPoints(); len(pts) != 16 {
		t.Fatal("rejection categories", len(pts))
	}
	for _, name := range []string{"loaded_clusters", "pending_clusters"} {
		pts := recv.Metrics["kibikv_core_catalog_"+name].GetGauge().GetDataPoints()
		if len(pts) != 1 || pts[0].GetAsDouble() != 0 {
			t.Fatal("node catalog gauge", name, pts)
		}
	}
	if pts := recv.Metrics["kibikv_core_catalog_sync_errors_total"].GetSum().GetDataPoints(); len(pts) != 1 || pts[0].GetAsInt() != 0 {
		t.Fatal("catalog sync errors", pts)
	}
	for k, want := range map[string]float64{"leader_ready": 2, "handoff_pending": 0, "metadata_write_ready": 1, "recovery_blocked": 0, "capacity_exhausted": 0, "failover_sample_stale": 0, "failover_fenced_pending": 0, "failover_drain_pending": 0, "tasks_queued": 0, "tasks_running": 0, "tasks_review": 0, "task_deliveries_pending": 0} {
		points := recv.Metrics["kibikv_core_"+k].GetGauge().GetDataPoints()
		var got float64
		for _, pt := range points {
			got += pt.GetAsDouble()
		}
		if len(points) != 2 || got != want {
			t.Fatal(k, len(points), got)
		}
	}
	if len(recv.Metrics["kibikv_core_slot_move_active"].GetGauge().GetDataPoints()) != 2 ||
		len(recv.Metrics["kibikv_core_slot_moves_total"].GetSum().GetDataPoints()) != 6 ||
		len(recv.Metrics["kibikv_core_slot_copy_cleanup_errors_total"].GetSum().GetDataPoints()) != 2 {
		t.Fatal("missing bounded online slot move metrics")
	}

	if len(recv.Metrics["kibikv_core_takeover_incomplete_duration_seconds"].GetHistogram().GetDataPoints()) != 4 || len(recv.Metrics["kibikv_core_blocked_resources"].GetGauge().GetDataPoints()) != 6 {
		t.Fatal("missing takeover dimensions")
	}
	for _, point := range recv.Metrics["kibikv_core_lease_remaining_seconds"].GetGauge().GetDataPoints() {
		if point.GetAsDouble() <= 0 || point.GetAsDouble() > 3 {
			t.Fatal("invalid lease margin", point)
		}
	}
	if pts := recv.Metrics["kibikv_core_task_transitions_total"].GetSum().GetDataPoints(); len(pts) != 8 {
		t.Fatal("work metric dimensions", len(pts))
	}
	points := recv.Metrics["kibikv_core_failover_legacy_rejected_total"].GetSum().GetDataPoints()
	if len(points) != 2 || points[0].GetAsInt() != 1 || points[1].GetAsInt() != 1 {
		t.Fatal("legacy HA rejection missing", points)
	}
	if len(recv.Metrics["kibikv_ha_health_available"].GetGauge().GetDataPoints()) != 2 {
		t.Fatal("missing embedded HA samples")
	}
	if len(recv.Metrics["kibikv_core_takeover_duration_seconds"].GetHistogram().GetDataPoints()) != 2 {
		t.Fatal("takeover histogram missing")
	}
}

func TestLeaseReplicationRecovery(t *testing.T) {
	f := newHA(t, 2, func(f *haFixture, s *clusterSpec) {
		if s.Name != "cluster0" {
			return
		}
		first, second := nodeServer(t, s.Name), nodeServer(t, s.Name)
		second.ID += "-replica"
		s.Resources = []models.Resource{first, second}
		st := models.NewStore(f.client, s.Name)
		mustNode(t, st.UpdateGroup(&models.Group{Id: 1, Servers: []*models.GroupServer{{Addr: first.Address}, {Addr: second.Address}}}))
	})
	f.start(t, "a")
	other := f.ready(t, 1, 0)
	s := f.manifest.Clusters[0]
	var restricted models.Term
	for until := time.Now().Add(8 * time.Second); time.Now().Before(until); time.Sleep(100 * time.Millisecond) {
		v, err := f.elections[0].Observe(t.Context())
		mustNode(t, err)
		if v.Term.Phase == models.RecoveryOnly {
			restricted = v.Term
			break
		}
	}
	if restricted.Epoch == 0 {
		t.Fatal("two primaries did not block recovery")
	}
	auth := rpc.NewXAuth(s.Name)
	body := f.request(t, 0, "a", "GET", "/api/topom/leadership/"+auth, "", "", 200)
	if !strings.Contains(body, "replication_changed") {
		t.Fatal(body)
	}
	f.request(t, 0, "a", "PUT", "/api/topom/group/create/"+auth+"/10", operationID(t), "", 503)
	// 仅测试夹具手工修复两台临时 Server 的复制关系。Core 只能再次探测，不能替用户决定角色。
	replica, err := redis.NewClient(s.Resources[1].Address, "backend-"+s.Name, 2*time.Second)
	mustNode(t, err)
	defer replica.Close()
	info, err := replica.Info()
	mustNode(t, err)
	if info["role"] != "master" {
		t.Fatal("Core changed the server role")
	}
	host, port, err := net.SplitHostPort(s.Resources[0].Address)
	mustNode(t, err)
	_, err = replica.Do("CONFIG", "SET", "masterauth", "backend-"+s.Name)
	mustNode(t, err)
	_, err = replica.Do("REPLICAOF", host, port)
	mustNode(t, err)
	if !f.ready(t, 0, 0).SameOwner(restricted) || f.ready(t, 1, 0) != other {
		t.Fatal("recovery caused unnecessary election")
	}
}

func TestSharedMaintenanceAcrossNodes(t *testing.T) {
	f := newHA(t, 2, nil)
	for node := range f.manifest.Nodes {
		f.start(t, node)
	}
	a, b := f.ready(t, 0, 0), f.ready(t, 1, 0)
	cfg := &coreConfig{CoordinatorArg: f.a}
	cfg.ClusterOp.Value = filepath.Join(t.TempDir(), "maintenance.json")
	status := func() *etcd.ClusterStatus {
		v, err := f.client.ClusterStatus(a.ClusterIdentity)
		mustNode(t, err)
		return v
	}
	body := clusterOperation{ClusterIdentity: a.ClusterIdentity, Action: "maintain-node", SourceNode: a.NodeID, DrainID: uuid.NewString(), Expected: status().Revision}
	apply := func(op clusterOperation) error {
		raw, err := json.Marshal(op)
		mustNode(t, err)
		mustNode(t, os.WriteFile(cfg.ClusterOp.Value, raw, 0600))
		return runClusterOperation(f.manifest, cfg)
	}
	wrong := body
	wrong.Expected++
	if apply(wrong) == nil {
		t.Fatal("stale directory admitted")
	}
	mustNode(t, apply(body))
	if status().Maintenance[a.NodeID] != body.DrainID {
		t.Fatal("maintenance not stored")
	}
	after := f.ready(t, 0, a.Epoch)
	if after.NodeID == a.NodeID || !b.SameOwner(f.ready(t, 1, 0)) {
		t.Fatal("unrelated cluster changed or paused node reelected")
	}
	wrong = body
	wrong.Action = "resume-node"
	wrong.DrainID = uuid.NewString()
	if apply(wrong) == nil {
		t.Fatal("resumed another request")
	}
	body.Action = "resume-node"
	mustNode(t, apply(body))
	if len(status().Maintenance) != 0 || !after.SameOwner(f.ready(t, 0, 0)) {
		t.Fatal("resumption preempted active master")
	}
}

// 两个在线候选剩余 3 和 4，待接管集群需要 6。将占 3 的 Master 从 a 交给 b 才能容纳。
// 只模拟容量计费，锁、监听、探测、重选及预算释放都使用运行中的 Core 和 etcd。
func TestSharedFragmentedPlacement(t *testing.T) {
	charges := []int{3, 2, 4, 6}
	f := newHA(t, len(charges), func(_ *haFixture, s *clusterSpec) {
		index := int(s.Name[len(s.Name)-1] - '0')
		s.charge = &capacity{Clusters: 1, Servers: charges[index]}
	})
	key := uuid.NewString()
	paused := []string{"b", "b", "a"}
	for i, id := range paused {
		mustNode(t, f.elections[i].SetMaintenance(t.Context(), id, key, false))
	}
	hold, err := f.elections[3].Campaign(t.Context(), "c", uuid.NewString())
	mustNode(t, err)
	var nodes []*CoreNode
	var replacement atomic.Bool
	otherBoot := uuid.NewString()
	for _, id := range []string{"a", "b"} {
		m := f.manifest
		m.NodeID, m.AdminAddr = id, m.Nodes[id]
		m.RebalanceMasters = true
		m.StateDir = filepath.Join(t.TempDir(), "state")
		n, err := newCoreNode(m, f.a)
		mustNode(t, err)
		t.Cleanup(n.close)
		srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if id == "b" && replacement.Load() && r.URL.Path == "/health/ready" {
				w.Header().Set(placementHeader, placementProtocol)
				w.Header().Set(placementBootHeader, otherBoot)
				w.WriteHeader(http.StatusOK)
				return
			}
			n.ServeHTTP(w, r)
		})}
		go srv.Serve(n.listener)
		t.Cleanup(func() { srv.Close() })
		mustNode(t, n.startAll())
		nodes = append(nodes, n)
	}
	a := f.ready(t, 0, 0)
	one, two := f.ready(t, 1, 0), f.ready(t, 2, 0)
	if a.NodeID != "a" || one.NodeID != "a" || two.NodeID != "b" {
		t.Fatal("unexpected initial placement")
	}
	for i, id := range paused {
		mustNode(t, f.elections[i].SetMaintenance(t.Context(), id, key, true))
	}
	mustNode(t, f.elections[3].Release(t.Context(), hold.Term))
	// 第三个候选失联时两端都不能据此证明无解。旧版本即使明确 503，也没有共同的迁出协议。
	for _, n := range nodes {
		ctrl := n.clusters[a.Name].election
		if ctrl.checkedRelocation(t.Context()) != nil {
			t.Fatal("unreachable candidate allowed relocation")
		}
	}
	listener, err := net.Listen("tcp", f.manifest.Nodes["c"])
	mustNode(t, err)
	var upgraded atomic.Bool
	thirdBoot := uuid.NewString()
	unavailable := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if upgraded.Load() {
			w.Header().Set(placementHeader, placementProtocol)
			w.Header().Set(placementBootHeader, thirdBoot)
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	})}
	go unavailable.Serve(listener)
	t.Cleanup(func() { unavailable.Close() })
	for _, n := range nodes {
		ctrl := n.clusters[a.Name].election
		if ctrl.checkedRelocation(t.Context()) != nil {
			t.Fatal("mixed placement protocol allowed relocation")
		}
	}
	current, err := f.elections[0].Observe(t.Context())
	mustNode(t, err)
	if !current.Term.SameOwner(a) {
		t.Fatal("old owner moved without complete proof")
	}
	// 目标已登记预留。源侧本轮重读若发现地址相同但进程不同，不能交回。
	replacement.Store(true)
	upgraded.Store(true)
	ctrl := nodes[0].clusters[a.Name].election
	for until := time.Now().Add(12 * time.Second); ctrl.rejected.restarted.Load() == 0; time.Sleep(30 * time.Millisecond) {
		if time.Now().After(until) {
			t.Fatal("unmatched reservation was not checked")
		}
	}
	current, err = f.elections[0].Observe(t.Context())
	mustNode(t, err)
	if !current.Term.SameOwner(a) {
		t.Fatal("different process inherited reservation")
	}
	replacement.Store(false)
	b := f.ready(t, 0, a.Epoch)
	large := f.ready(t, 3, hold.Term.Epoch)
	if b.NodeID != "b" || large.NodeID != "a" || !one.SameOwner(f.ready(t, 1, 0)) || !two.SameOwner(f.ready(t, 2, 0)) {
		t.Fatal("wrong transfer")
	}
	for i, n := range nodes {
		n.budget.mu.Lock()
		used := n.budget.used
		n.budget.mu.Unlock()
		if used.Servers != []int{8, 7}[i] || used.Clusters != 2 {
			t.Fatal("capacity leak", used)
		}
	}
}

// 只重启 A 的管理实例。B 需跨越完整租约周期，使用原锁读写并继续上报。
func TestSharedLateCollectionAcrossRestart(t *testing.T) {
	f := newHA(t, 2, func(_ *haFixture, s *clusterSpec) { s.HA.Writes = true })
	recv := oteltest.Start(t)
	n, err := newCoreNode(f.manifest, f.a)
	mustNode(t, err)
	defer n.close()
	mustNode(t, n.startAll())
	srv := &http.Server{Handler: n}
	go srv.Serve(n.listener)
	defer srv.Close()
	a, b := f.ready(t, 0, 0), f.ready(t, 1, 0)
	rt := n.clusters[a.Name]
	old := rt.election
	other := n.clusters[b.Name].election.current.Load()
	startLease := other.lastLease.Load()
	var collected atomic.Int32
	// 保留旧回调，待重新注册后由旧导出器的最后一次采集触发。
	delayed, err := n.otel.OpenCluster(a.Name, a.ID, a.Generation, func(snapshot *telemetry.Snapshot) {
		old.collect(snapshot)
		collected.Add(1)
	})
	mustNode(t, err)
	defer delayed.Close()
	write := func(gid int) {
		t.Helper()
		path := fmt.Sprintf("/api/topom/group/create/%s/%d", rpc.NewXAuth(b.Name), gid)
		f.request(t, 1, "a", "PUT", path, operationID(t), "", 200)
		f.request(t, 1, "a", "GET", "/topom/model", "", "", 200)
		current, err := f.elections[1].Observe(t.Context())
		mustNode(t, err)
		if current.Term != b || n.clusters[b.Name].election.current.Load() != other {
			t.Fatal("unrelated cluster re-elected")
		}
		for _, name := range []string{a.Name, b.Name} {
			group, err := models.NewStore(f.client, name).LoadGroup(gid, false)
			mustNode(t, err)
			if (group != nil) != (name == b.Name) {
				t.Fatal("group in wrong cluster", gid, name)
			}
		}
	}
	write(1)
	old.close()
	write(2)
	mustNode(t, n.start(rt, rt.spec))
	next := f.ready(t, 0, a.Epoch)
	before := collected.Load()
	old.close()
	delayed.Close()
	delayed.Close()
	if collected.Load() != before+1 || old.current.Load() != nil || rt.election == old {
		t.Fatal("late collection or duplicate close failed")
	}
	for i := 0; i <= int(other.controller.plan.TTL); i++ {
		if i > 0 {
			time.Sleep(time.Second)
		}
		write(3 + i)
	}
	if other.lastLease.Load() <= startLease || f.ready(t, 0, 0) != next {
		t.Fatal("stale callback disturbed active lease")
	}
	n.otel.Close()
	n.close()
	points := recv.Metrics["kibikv_core_leader_ready"].GetGauge().GetDataPoints()
	seen := map[string]int{}
	for _, point := range points {
		if point.GetAsDouble() != 1 {
			t.Fatal("missing live leader")
		}
		for _, attr := range point.Attributes {
			if attr.Key == "cluster_id" {
				seen[attr.Value.GetStringValue()]++
			}
		}
	}
	if len(points) != 2 || seen[a.ID] != 1 || seen[b.ID] != 1 {
		t.Fatal("missing or duplicate active metrics", seen)
	}
}

func TestLeaseCapacityEventTelemetry(t *testing.T) {
	f := newHA(t, 1, nil)
	n, err := newCoreNode(f.manifest, f.a)
	mustNode(t, err)
	defer n.close()
	hold := capacity{Clusters: n.budget.limit.Clusters}
	if !n.budget.reserve(hold) {
		t.Fatal("failed to occupy cluster capacity")
	}
	n.budget.recovered()
	mustNode(t, n.startAll())
	srv := &http.Server{Handler: n}
	go srv.Serve(n.listener)
	defer srv.Close()
	c := n.clusters[f.manifest.Clusters[0].Name].election
	for until := time.Now().Add(4 * time.Second); c.capacityReason.Load() != placementFull; {
		if time.Now().After(until) {
			t.Fatal("candidate never refused for capacity")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// 容量尝试是实时状态，试排步数耗尽是另一次有界搜索，不能混成同一个值。
	var plans placementCache
	needs := []placementNeed{{"one", capacity{Clusters: 1}, []string{"a"}, 1}, {"two", capacity{Clusters: 1}, []string{"a"}, 2}}
	bounded := planPlacement(t.Context(), capacity{Clusters: 4}, map[string]capacity{"a": {}}, needs, 1)
	if bounded.Reason != placementLimit {
		t.Fatal(bounded)
	}
	plans.observe(bounded)
	for i, want := range []float64{1, 0, 0} {
		if i == 1 {
			n.budget.release(hold)
			f.ready(t, 0, 0)
		}
		// 独立快照分别覆盖搜寻耗尽和实际容量等待。状态以发布点为准。
		checkCoreGauge(t, nodeSnapshot(t, c.collect), "capacity_exhausted", want)
		checkCoreCounter(t, nodeSnapshot(t, plans.collect), "catalog_placement_total", map[string]int64{placementLimit: 1, placementFull: 0})
	}
}
