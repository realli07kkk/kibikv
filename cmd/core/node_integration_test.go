package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	coordarg "github.com/realli07kkk/kibikv/cmd/internal/coordinator"
	"github.com/realli07kkk/kibikv/internal/oteltest"
	"github.com/realli07kkk/kibikv/internal/testtls"
	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/monitor"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/topom"
	"github.com/realli07kkk/kibikv/pkg/utils/localstate"
	"github.com/realli07kkk/kibikv/pkg/utils/redis"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

func mustNode(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func loopback(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	mustNode(t, err)
	defer l.Close()
	return l.Addr().String()
}
func child(t *testing.T, cmd *exec.Cmd) {
	t.Helper()
	cmd.Dir = t.TempDir()
	mustNode(t, cmd.Start())
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
}
func testCoordinator(t *testing.T) coordarg.Args {
	bin := os.Getenv("KIBIKV_ETCD_SERVER_BINARY")
	if bin == "" {
		t.Skip("requires KIBIKV_ETCD_SERVER_BINARY")
	}
	endpoint, peer := "http://"+loopback(t), "http://"+loopback(t)
	child(t, exec.Command(bin, "--listen-client-urls", endpoint, "--advertise-client-urls", endpoint, "--listen-peer-urls", peer, "--initial-advertise-peer-urls", peer, "--initial-cluster", "default="+peer, "--log-level", "error"))
	c := http.Client{Timeout: time.Second}
	defer c.CloseIdleConnections()
	for until := time.Now().Add(12 * time.Second); time.Now().Before(until); time.Sleep(40 * time.Millisecond) {
		res, err := c.Get(endpoint + "/readyz")
		if err == nil {
			res.Body.Close()
			if res.StatusCode == 200 {
				return coordarg.Args{EndpointsFlag: endpoint, HasEndpoints: true}
			}
		}
	}
	t.Fatal("etcd readiness timed out")
	return coordarg.Args{}
}
func nodeServer(t *testing.T, name string) models.Resource {
	bin := os.Getenv("KIBIKV_TEST_KIBIKV_SERVER")
	if bin == "" {
		t.Skip("requires KIBIKV_TEST_KIBIKV_SERVER")
	}
	addr := loopback(t)
	_, port, _ := net.SplitHostPort(addr)
	child(t, exec.Command(bin, "--bind", "127.0.0.1", "--port", port, "--save", "", "--appendonly", "no", "--codis-enabled", "yes", "--requirepass", "backend-"+name))
	for until := time.Now().Add(8 * time.Second); time.Now().Before(until); time.Sleep(30 * time.Millisecond) {
		c, err := redis.NewClient(addr, "backend-"+name, time.Second)
		if err != nil {
			continue
		}
		info, err := c.Info()
		c.Close()
		mustNode(t, err)
		if info["run_id"] != "" {
			return models.Resource{Kind: "server", ID: name + "-db", Address: addr, BootID: info["run_id"]}
		}
	}
	t.Fatal("server readiness timed out")
	return models.Resource{}
}

func nodeSpec(t *testing.T, root consoleauth.Key, name string) clusterSpec {
	dir := t.TempDir()
	gate := filepath.Join(dir, "gateway.key")
	mustNode(t, root.Save(gate))
	spec := clusterSpec{ClusterIdentity: models.ClusterIdentity{ID: uuid.NewString(), Generation: 1, Name: name}, Mode: models.ManagedPersistent, Config: filepath.Join(dir, "core.toml")}
	// 模拟已有单机的损坏队列，任何误加载都会导致任务中心不可用。
	f, err := localstate.Open(dir, name, "tasks.json", 1024)
	mustNode(t, err)
	mustNode(t, f.Write(map[string]any{"tasks": "legacy"}))
	history, err := monitor.Open(dir, name, 1, 16<<20, time.Now())
	mustNode(t, err)
	frame := monitor.NewFrame(time.Now().Unix() - 30)
	frame.Events = []monitor.Event{{At: frame.At, Kind: "legacy", Detail: "legacy-history"}}
	mustNode(t, history.Append(frame))
	config := fmt.Sprintf("console_gateway_key_file=%q\nproduct_auth=%q\ntasks_enabled=true\ntasks_directory=%q\nhistory_enabled=true\nhistory_period=\"5s\"\nhistory_directory=%q\n", gate, "backend-"+name, dir, dir)
	mustNode(t, os.WriteFile(spec.Config, []byte(config), 0600))
	return spec
}

func nodeProxy(t *testing.T, name string, pair testtls.Pair) models.Resource {
	cfg := proxy.NewDefaultConfig()
	cfg.AdminTLSCertFile, cfg.AdminTLSKeyFile, cfg.AdminTLSClientCAFile = pair.Cert, pair.Key, pair.CA
	cfg.ProductName, cfg.ProductAuth = name, "backend-"+name
	cfg.ProxyAddr, cfg.AdminAddr = "127.0.0.1:0", "127.0.0.1:0"
	cfg.ProxyHeapPlaceholder, cfg.ProxyMaxOffheapBytes = 0, 0
	p, err := proxy.New(cfg)
	mustNode(t, err)
	t.Cleanup(func() { p.Close() })
	m := p.Model()
	return models.Resource{Kind: "proxy", ID: name + "-proxy", Address: m.AdminAddr, Aliases: []string{m.ProxyAddr}, Token: m.Token, BootID: m.StartTime}
}

func signedNodeRequest(t *testing.T, addr, path string, spec clusterSpec, root consoleauth.Key) (int, string) {
	t.Helper()
	r, err := http.NewRequest("GET", "http://"+addr+path, nil)
	mustNode(t, err)
	key := root.ForCluster(spec.ID, spec.Generation).Derive(consoleauth.Admin)
	mustNode(t, key.Sign(r, consoleauth.Identity{User: "alice", Role: consoleauth.Admin, Product: spec.ID}, time.Now()))
	res, err := http.DefaultClient.Do(r)
	mustNode(t, err)
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	mustNode(t, err)
	return res.StatusCode, string(b)
}

func TestManagedNodeEndToEnd(t *testing.T) {
	a := testCoordinator(t)
	t.Setenv("KIBIKV_OTEL_ENABLED", "false")
	root := consoleauth.NewKey()
	m := nodeManifest{AdminAddr: "127.0.0.1:0", StateDir: filepath.Join(t.TempDir(), "state")}
	for _, name := range []string{"orders", "payments"} {
		s := nodeSpec(t, root, name)
		pair := testtls.New(t)
		s.ProxyCA, s.ProxyCert, s.ProxyKey = pair.CA, pair.Cert, pair.Key
		s.Resources = []models.Resource{nodeServer(t, name), nodeProxy(t, name, pair)}
		m.Clusters = append(m.Clusters, s)
	}
	bad := nodeSpec(t, root, "broken")
	mustNode(t, os.WriteFile(bad.Config, []byte("bad = ["), 0600))
	m.Clusters = append(m.Clusters, bad)
	recv := oteltest.Start(t)
	n, err := newCoreNode(m, a)
	mustNode(t, err)
	defer n.close()
	mustNode(t, n.startAll())
	if n.clusters["broken"].err == nil {
		t.Fatal("malformed cluster not rejected")
	}
	server := &http.Server{Handler: n}
	go server.Serve(n.listener)
	defer server.Close()
	if code, _ := signedNodeRequest(t, n.addr, "/api/topom/model", m.Clusters[0], root); code != 400 {
		t.Fatal("implicit route accepted", code)
	}
	if code, _ := signedNodeRequest(t, n.addr, "/clusters/payments/api/topom/model", m.Clusters[0], root); code != 403 {
		t.Fatal("A admin could read B", code)
	}
	if code, _ := signedNodeRequest(t, n.addr, "/clusters/orders/api/topom/model?forward=payments", m.Clusters[0], root); code != 400 {
		t.Fatal("ambiguous route accepted", code)
	}
	old := m.Clusters[0]
	old.Generation++
	if code, _ := signedNodeRequest(t, n.addr, "/clusters/orders/api/topom/model", old, root); code != 403 {
		t.Fatal("wrong generation accepted", code)
	}
	t.Setenv("KIBIKV_CORE_KEY_FILE", "")
	defer func() { os.Setenv("KIBIKV_CORE_KEY_FILE", ""); rpc.ConfigureCoreClient(consoleauth.CLI) }()
	admin := filepath.Join(t.TempDir(), "kibikv-admin")
	if out, err := exec.CommandContext(t.Context(), "go", "build", "-o", admin, "../admin").CombinedOutput(); err != nil {
		t.Fatalf("build admin %v %.120s", err, out)
	}
	var apis []*topom.ApiClient
	for _, s := range m.Clusters[:2] {
		rt := n.clusters[s.Name]
		if rt.err != nil {
			t.Fatal(rt.err)
		}
		cfg := rt.topom.Config()
		if cfg.CoordinatorAddr != a.EndpointsFlag {
			t.Fatalf("managed overview shows incorrect coordinator %q", cfg.CoordinatorAddr)
		}
		for _, dir := range []string{cfg.HistoryDirectory, cfg.TasksDirectory, cfg.AuditDirectory, cfg.BackupDirectory, cfg.RDBAnalysisWorkspace, cfg.DataMigrationWorkspace, cfg.AlertDirectory} {
			if !strings.HasPrefix(dir, filepath.Join(m.StateDir, s.ID, "1")+"/") {
				t.Fatalf("unscoped state %q", dir)
			}
		}
		path := "/clusters/" + s.Name + "/api/topom/tasks/" + rpc.NewXAuth(s.Name)
		if code, body := signedNodeRequest(t, n.addr, path, s, root); code != 200 || strings.Contains(body, "storage_error") {
			t.Fatalf("tasks %d %s", code, body)
		}
		key := filepath.Join(t.TempDir(), "admin.key")
		mustNode(t, root.ForCluster(s.ID, s.Generation).Derive(consoleauth.CLI).Save(key))
		t.Setenv("KIBIKV_CORE_KEY_FILE", key)
		// 显式 --cluster 也可用于持久模式。必须保留原 Topom 正常写响应。
		cli := exec.CommandContext(t.Context(), admin, "--core="+n.addr, "--cluster="+s.Name, "--create-group", "--gid=17")
		if out, err := cli.CombinedOutput(); err != nil {
			t.Errorf("persistent CLI: %v %.200s", err, out)
		}
		mustNode(t, rpc.ConfigureCoreClient(consoleauth.CLI))
		api := topom.NewApiClient(rt.topom.Model().AdminAddr)
		api.SetXAuth(s.Name)
		apis = append(apis, api)
		mustNode(t, api.RemoveGroup(17))
		mustNode(t, api.CreateGroup(1))
		mustNode(t, api.GroupAddServer(1, "", s.Resources[0].Address))
		mustNode(t, api.SlotsAssignGroup([]*models.SlotMapping{{Id: 0, GroupId: 1}}))
		mustNode(t, api.CreateProxy(s.Resources[1].Address))
		_, err := api.SetACL(&topom.ACLUpdateRequest{Enabled: true, Users: []*topom.ACLUserUpdate{{Name: "same", Enabled: true, NewPassword: "pass-" + s.Name, Rules: []string{"~" + s.Name + ":*", "+@read"}}}})
		mustNode(t, err)
		slots, err := api.Slots()
		mustNode(t, err)
		if slots[0].BackendAddr != s.Resources[0].Address {
			t.Fatal("cross-cluster slot")
		}
	}
	for _, s := range m.Clusters[:2] {
		path := "/clusters/" + s.Name + "/api/topom/monitor/history/" + rpc.NewXAuth(s.Name)
		for limit := time.Now().Add(9 * time.Second); ; time.Sleep(150 * time.Millisecond) {
			code, data := signedNodeRequest(t, n.addr, path, s, root)
			var result monitor.Result
			if code != 200 || json.Unmarshal([]byte(data), &result) != nil || strings.Contains(data, "legacy-history") {
				t.Fatalf("history %d %.128s", code, data)
			}
			if result.FilesRead > 0 {
				break
			}
			if time.Now().After(limit) {
				t.Fatalf("no current history for %s: %.160s", s.Name, data)
			}
		}
	}
	if _, err := apis[0].Topology(); err == nil {
		t.Fatal("B CLI key accessed A")
	}
	for _, spec := range m.Clusters[:2] {
		view, err := n.clusters[spec.Name].topom.GetACL()
		mustNode(t, err)
		if len(view.Users) != 1 || view.Users[0].Rules[0] != "~"+spec.Name+":*" {
			t.Fatal("shared ACL")
		}
	}
	mustNode(t, n.clusters["orders"].topom.Close())
	mustNode(t, apis[1].CreateGroup(2))
	if _, err := apis[1].Stats(); err != nil {
		t.Fatal(err)
	}
	if code, _ := signedNodeRequest(t, n.addr, "/clusters/orders/api/topom/model", m.Clusters[0], root); code != 503 {
		t.Fatal("closed route remained active")
	}
	current := n.clusters["payments"].topom
	file := filepath.Join(t.TempDir(), "manifest.json")
	manifest, err := json.Marshal(m)
	mustNode(t, err)
	mustNode(t, os.WriteFile(file, manifest, 0600))
	mustNode(t, n.retryStopped(file))
	if !n.clusters["orders"].topom.IsOnline() || n.clusters["payments"].topom != current {
		t.Fatal("restart changed unaffected cluster")
	}
	mustNode(t, n.clusters["orders"].topom.Close())
	n.otel.Close()
	mustNode(t, current.Close())
	states := map[string]float64{}
	for _, pt := range recv.Metrics["kibikv_core_cluster_online"].GetGauge().GetDataPoints() {
		for _, attr := range pt.Attributes {
			if attr.Key == "cluster_id" {
				states[attr.Value.GetStringValue()] = pt.GetAsDouble()
			}
		}
	}
	if len(states) != 3 || states[m.Clusters[0].ID] != 0 || states[m.Clusters[1].ID] != 1 || states[bad.ID] != 0 {
		t.Fatalf("cluster status: %v", states)
	}
}

func TestManagedNodeCrash(t *testing.T) {
	a := testCoordinator(t)
	root := consoleauth.NewKey()
	spec := nodeSpec(t, root, "crash")
	m := nodeManifest{AdminAddr: loopback(t), StateDir: filepath.Join(t.TempDir(), "state"), Clusters: []clusterSpec{spec}}
	file := filepath.Join(t.TempDir(), "node.json")
	b, err := json.Marshal(m)
	mustNode(t, err)
	mustNode(t, os.WriteFile(file, b, 0600))
	cmd := exec.Command(os.Args[0], "-test.run="+coreStartupHelperRun)
	cmd.Env = append(os.Environ(), coreStartupHelperEnv+"=1", coreStartupArgsEnv+"=--clusters="+file+"\n--etcd="+a.EndpointsFlag)
	child(t, cmd)
	client, err := a.NewClient("")
	mustNode(t, err)
	defer client.Close()
	store := models.NewStore(client, spec.Name)
	for until := time.Now().Add(12 * time.Second); time.Now().Before(until); time.Sleep(60 * time.Millisecond) {
		info, err := store.ShowLock()
		mustNode(t, err)
		if info == nil {
			continue
		}
		mustNode(t, cmd.Process.Kill())
		cmd.Wait()
		after, err := store.ShowLock()
		mustNode(t, err)
		if after == nil || after.Lease != 0 || info.CreateRevision != after.CreateRevision {
			t.Fatal("persistent lock lost")
		}
		mustNode(t, store.RemoveLock(info.CreateRevision))
		if _, e := store.AcquireLock(&models.Topom{ProductName: spec.Name}); e == nil {
			t.Fatal("legacy stole cluster after recovery")
		}
		return
	}
	t.Fatal("child did not acquire lock")
}
