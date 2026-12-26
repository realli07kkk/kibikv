package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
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
	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/models/etcd"
	"github.com/realli07kkk/kibikv/pkg/ops"
	"github.com/realli07kkk/kibikv/pkg/topom"
	"github.com/realli07kkk/kibikv/pkg/utils/redis"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
	v3 "go.etcd.io/etcd/client/v3"
)

func addWorkConfig(t *testing.T, s *clusterSpec, extra string) {
	t.Helper()
	s.HA.SharedTasks = true
	b, e := os.ReadFile(s.Config)
	mustNode(t, e)
	mustNode(t, os.WriteFile(s.Config, append(b, extra...), 0600))
}
func readShared(t *testing.T, e *etcd.Election) (*ops.Shared, models.Term) {
	t.Helper()
	for until := time.Now().Add(10 * time.Second); time.Now().Before(until); time.Sleep(50 * time.Millisecond) {
		v, err := e.Observe(t.Context())
		if err != nil || v.Term.Epoch == 0 {
			continue
		}
		snap, err := e.Snapshot(t.Context(), v.Term, 0)
		if err != nil {
			continue
		}
		w, err := snap.Work()
		mustNode(t, err)
		return w, v.Term
	}
	t.Fatal("missing task ledger")
	return nil, models.Term{}
}
func awaitTask(t *testing.T, e *etcd.Election, done func(*ops.Shared) bool) *ops.Shared {
	t.Helper()
	var w *ops.Shared
	for until := time.Now().Add(18 * time.Second); time.Now().Before(until); time.Sleep(80 * time.Millisecond) {
		w, _ = readShared(t, e)
		if done(w) {
			return w
		}
	}
	b, _ := json.Marshal(w)
	t.Fatalf("task did not converge %.2100s", b)
	return nil
}

func TestSharedTasksAcrossLeaders(t *testing.T) {
	var deliveries atomic.Int64
	webhook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		deliveries.Add(1)
		var body map[string]any
		if json.NewDecoder(r.Body).Decode(&body) != nil || body["task_id"] != "health-01" || len(body) != 6 {
			t.Error("unexpected projection")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer webhook.Close()
	f := newHA(t, 2, func(_ *haFixture, s *clusterSpec) {
		if s.Name == "cluster0" {
			s.HA.TaskChannel = "test"
			addWorkConfig(t, s, fmt.Sprintf("alerts_enabled=true\n[[alert_channels]]\nname='test'\ntype='webhook'\nurl=%q\n", webhook.URL))
		}
	})
	children := map[string]*exec.Cmd{}
	for _, name := range []string{"a", "b", "c"} {
		children[name] = f.start(t, name)
	}
	before := f.ready(t, 0, 0)
	other := f.ready(t, 1, 0)
	auth := rpc.NewXAuth(before.Name)
	path := "/api/topom/tasks/" + auth
	op := operationID(t)
	body := `{"action":"create","id":"health-01","notify":true,"spec":{"kind":"health"}}`
	f.request(t, 0, "a", "PUT", path, op, body, 200)
	f.request(t, 0, "b", "PUT", path, op, body, 200)
	f.request(t, 0, "c", "PUT", path, op, strings.ReplaceAll(body, "health-01", "health-02"), 409)
	f.request(t, 1, "a", "PUT", "/api/topom/tasks/"+rpc.NewXAuth(other.Name), operationID(t), body, 409)
	w := awaitTask(t, f.elections[0], func(w *ops.Shared) bool {
		for _, r := range w.Runs {
			if r.Notification != nil && r.Notification.State == ops.Confirmed {
				return true
			}
		}
		return false
	})
	if len(w.Runs) != 1 || deliveries.Load() != 1 || w.Definitions["health-01"].State != ops.Succeeded {
		t.Fatal("duplicate or unsuccessful work", w)
	}
	if !strings.Contains(f.request(t, 0, "b", "GET", "/api/topom/audit/operations/"+auth, "", "", 200), "notify/confirmed") {
		t.Fatal("missing delivery audit")
	}
	who := "a"
	if before.NodeID == who {
		who = "b"
	}
	mustNode(t, children[before.NodeID].Process.Kill())
	after := f.ready(t, 0, before.Epoch)
	f.request(t, 0, who, "PUT", path, op, body, 200)
	data := f.request(t, 0, who, "GET", path, "", "", 200)
	var view ops.SharedReport
	mustNode(t, json.Unmarshal([]byte(data), &view))
	if len(view.Windows) != 1 || view.Windows[0].Epoch != before.Epoch || deliveries.Load() != 1 || after.NodeID == before.NodeID || strings.Contains(data, webhook.URL) || strings.Contains(data, "legacy-history") {
		t.Fatal("work replay or disclosure", data)
	}
}

func TestSharedArchiveOrigin(t *testing.T) {
	var source string
	f := newHA(t, 1, func(f *haFixture, s *clusterSpec) {
		source = t.TempDir()
		dir := filepath.Join(source, s.ID, "1", "1")
		mustNode(t, os.MkdirAll(dir, 0700))
		addWorkConfig(t, s, fmt.Sprintf("backup_enabled=true\nbackup_source_directory=%q\n", source))
		bin := os.Getenv("KIBIKV_TEST_KIBIKV_SERVER")
		if bin == "" {
			t.Skip("requires KIBIKV_TEST_KIBIKV_SERVER")
		}
		addr := loopback(t)
		_, port, _ := net.SplitHostPort(addr)
		child(t, exec.Command(bin, "--dir", dir, "--port", port, "--save", "", "--appendonly", "no", "--bind", "127.0.0.1", "--codis-enabled", "yes", "--requirepass", "backend-"+s.Name))
		for until := time.Now().Add(6 * time.Second); ; time.Sleep(60 * time.Millisecond) {
			c, err := redis.NewClient(addr, "backend-"+s.Name, time.Second)
			if err != nil && time.Now().Before(until) {
				continue
			}
			mustNode(t, err)
			defer c.Close()
			_, err = c.Do("SET", "archive-key", "sensitive-value")
			mustNode(t, err)
			_, err = c.Do("SAVE")
			mustNode(t, err)
			info, err := c.Info()
			mustNode(t, err)
			s.Resources = []models.Resource{{ID: "server-a", Address: addr, BootID: info["run_id"], Kind: "server"}}
			break
		}
		st := models.NewStore(f.client, s.Name)
		mustNode(t, st.UpdateGroup(&models.Group{Id: 1, Servers: []*models.GroupServer{{Addr: addr}}}))
		slots := make([]*models.SlotMapping, models.MaxSlotNum)
		for i := range slots {
			slots[i] = &models.SlotMapping{Id: i, GroupId: 1}
		}
		mustNode(t, st.UpdateSlotMappings(slots))
	})
	nodes := map[string]*exec.Cmd{"a": f.start(t, "a"), "b": f.start(t, "b")}
	term := f.ready(t, 0, 0)
	path := "/api/topom/tasks/" + rpc.NewXAuth(term.Name)
	f.request(t, 0, "a", "PUT", path, operationID(t), `{"action":"create","id":"archive-01","spec":{"kind":"backup-collect"}}`, 200)
	w := awaitTask(t, f.elections[0], func(w *ops.Shared) bool { return w.Definitions["archive-01"].State == ops.Succeeded })
	for _, r := range w.Runs {
		if r.Artifact == nil || r.Artifact.Groups != 1 || r.Artifact.Bytes == 0 || r.Artifact.ID != r.ArchiveID {
			t.Fatal(r)
		}
		check := "/api/topom/tasks/archive/" + rpc.NewXAuth(term.Name) + "/" + r.ArchiveID
		if data := f.request(t, 0, term.NodeID, "GET", check, "", "", 200); !strings.Contains(data, `"file_status":"verified"`) {
			t.Fatal(data)
		}
	}
	mustNode(t, nodes[term.NodeID].Process.Kill())
	after := f.ready(t, 0, term.Epoch)
	for _, r := range w.Runs {
		check := "/api/topom/tasks/archive/" + rpc.NewXAuth(term.Name) + "/" + r.ArchiveID
		if data := f.request(t, 0, after.NodeID, "GET", check, "", "", 200); !strings.Contains(data, "origin_only") {
			t.Fatal(data)
		}
	}
	data := f.request(t, 0, after.NodeID, "GET", path, "", "", 200)
	if !strings.Contains(data, "origin_only") || strings.Contains(data, source) || strings.Contains(data, "sensitive-value") {
		t.Fatal(data)
	}
}

func TestSharedRecoveryRestrictions(t *testing.T) {
	f := newHA(t, 1, func(f *haFixture, s *clusterSpec) {
		s.HA.SharedTasks = true
		l := ops.Ledger{Revision: 1, Entries: map[string]ops.Operation{}}
		for _, kind := range []string{ops.Migration, ops.Rollout, ops.PITR} {
			r := ops.Operation{ID: kind + "-12345678", Kind: kind, Epoch: 1, Version: 2, State: ops.Running, Outcome: ops.Unknown, Created: 1, Updated: 2, OriginNode: "former", OriginBoot: "old-boot"}
			switch kind {
			case ops.PITR:
				r.Group = 7
			case ops.Migration:
				r.WorkerPID = 9999
				r.Writes = 17
				r.Stage = "clear"
			case ops.Rollout:
				r.Targets = []string{"finished", "unverified"}
				r.Confirmed = 1
				r.Target = r.Targets[1]
				r.Plan = strings.Repeat("a", 64)
				r.Digest = strings.Repeat("b", 64)
			}
			l.Entries[r.ID] = r
		}
		mustNode(t, l.Validate())
		b, err := json.Marshal(l)
		mustNode(t, err)
		mustNode(t, f.client.Update(models.OperationsPath(s.Name), b))
	})
	// 正常导入拒绝未完成的维护。在受管目录建立后注入上次切换前中断的维护记录。
	fault, err := v3.New(v3.Config{Endpoints: []string{f.a.EndpointsFlag}, DialTimeout: time.Second})
	mustNode(t, err)
	defer fault.Close()
	_, err = fault.Put(t.Context(), models.GroupPath(f.manifest.Clusters[0].Name, 7), string((&models.Group{Id: 7, PitrJobID: "maintain-12345678"}).Encode()))
	mustNode(t, err)
	_, err = fault.Put(t.Context(), models.SlotPath(f.manifest.Clusters[0].Name, 9), string((&models.SlotMapping{Id: 9, GroupId: 7}).Encode()))
	mustNode(t, err)
	f.start(t, "a")
	var term models.Term
	for until := time.Now().Add(12 * time.Second); time.Now().Before(until); time.Sleep(50 * time.Millisecond) {
		v, err := f.elections[0].Observe(t.Context())
		if err == nil && v.Term.Phase == models.RecoveryOnly {
			term = v.Term
			break
		}
	}
	if term.Epoch == 0 {
		t.Fatal("old operations must block readiness")
	}
	auth := rpc.NewXAuth(term.Name)
	admin := f.sharedAdmin(t)
	if view := admin("recovery"); !strings.Contains(view, "maintain-12345678") {
		t.Fatal("missing maintenance in recovery-only CLI")
	}
	read := func() topom.RecoveryView {
		raw := f.request(t, 0, "a", "GET", "/api/topom/recovery/"+auth, "", "", 200)
		var v topom.RecoveryView
		mustNode(t, json.Unmarshal([]byte(raw), &v))
		return v
	}
	v := read()
	if !v.EvidenceOnly || len(v.Groups) != 1 || len(v.Groups[0].MaintenanceSlots) != 1 || v.Groups[0].MaintenanceSlots[0] != 9 || len(v.Restrictions) != 3 || v.Operations.Entries[ops.Migration+"-12345678"].Writes != 17 || v.Operations.Entries[ops.Rollout+"-12345678"].Confirmed != 1 || v.Groups[0].Maintenance != "maintain-12345678" {
		t.Fatal(v)
	}
	f.request(t, 0, "a", "PUT", "/api/topom/tasks/"+auth, operationID(t), `{"action":"create","id":"health-01","spec":{"kind":"health"}}`, 409)
	for _, kind := range []string{ops.Migration, ops.Rollout, ops.PITR} {
		id := kind + "-12345678"
		p := "/api/topom/recovery/ack/" + auth
		body := fmt.Sprintf(`{"operation_id":%q,"epoch":1,"version":2}`, id)
		f.request(t, 0, "a", "PUT", p, operationID(t), strings.Replace(body, "version\":2", "version\":1", 1), 409)
		if kind == ops.PITR {
			f.request(t, 0, "a", "PUT", p, operationID(t), body, 409)
			continue
		}
		if kind == ops.Migration {
			admin("--recovery-ack="+id, "--record-epoch=1", "--record-version=2", "--confirm")
		} else {
			op := operationID(t)
			f.request(t, 0, "a", "PUT", p, op, body, 200)
			f.request(t, 0, "a", "PUT", p, op, body, 200)
		}
		if r := read().Operations.Entries[id]; r.Outcome != ops.Unknown || r.State != ops.Closed || r.ReviewedEpoch != term.Epoch || r.Version != 3 {
			t.Fatal(r)
		}
	}
	v = read()
	if len(v.Restrictions) != 1 || v.Restrictions[0].FileStatus != "origin_only" || v.Groups[0].Maintenance != "maintain-12345678" || v.Operations.Entries[ops.PITR+"-12345678"].Version != 2 {
		t.Fatal(v)
	}
}

func TestSharedOfflineImportRollback(t *testing.T) {
	a := testCoordinator(t)
	client, err := a.NewClient("")
	mustNode(t, err)
	defer client.Close()
	root := consoleauth.NewKey()
	s := nodeSpec(t, root, "orders")
	s.Mode = models.ManagedLease
	s.HA = &leaseSettings{SharedTasks: true}
	m := nodeManifest{NodeID: "a", Nodes: map[string]string{"a": loopback(t), "b": loopback(t)}, Capacity: capacity{4, 8, 8, 2}, StateDir: filepath.Join(t.TempDir(), "state"), Clusters: []clusterSpec{s}}
	m.AdminAddr = m.Nodes["a"]
	config, err := s.config(m.StateDir, m.AdminAddr)
	mustNode(t, err)
	etcdID, _ := client.InitialEndpointVersions()
	p, _, auth, err := m.plan(s, config, etcdID)
	mustNode(t, err)
	mustNode(t, client.PrepareCluster(s.ClusterIdentity, auth, nil, nil))
	owner := ops.OwnerKey{ID: s.ClusterIdentity, Key: root.ForCluster(s.ID, s.Generation)}
	runner := func(context.Context, ops.Spec, ops.Report) ops.Result { panic("local queue must not run") }
	q, err := ops.OpenOwned(config.TasksDirectory, 1, runner, nil, owner)
	mustNode(t, err)
	now := time.Now().Unix()
	mustNode(t, q.Apply(ops.Change{ID: "pending-01", Action: "create", Spec: &ops.Spec{Kind: ops.Health, At: now + 3600}}, "private-name", now))
	q.Stop()
	rawPath := filepath.Join(config.TasksDirectory, fmt.Sprintf("%x", sha256.Sum256([]byte(s.Name))), "tasks.json")
	raw, err := os.ReadFile(rawPath)
	mustNode(t, err)
	foreign := owner
	foreign.ID.Generation++
	if _, err := ops.OpenOwned(config.TasksDirectory, 1, runner, nil, foreign); err == nil {
		t.Fatal("opened foreign queue")
	}
	if _, err := ops.PreviewImport(ops.OwnerKey{ID: owner.ID, Key: consoleauth.NewKey()}, "a", raw); err == nil {
		t.Fatal("accepted wrong source key")
	}
	if _, err := ops.PreviewImport(foreign, "a", raw); err == nil {
		t.Fatal("imported foreign queue")
	}
	if _, err := ops.PreviewImport(owner, "a", []byte(strings.ReplaceAll(string(raw), "pending-01", "pending-02"))); err == nil {
		t.Fatal("tamper")
	}
	src, err := previewQueue(m, s, root)
	mustNode(t, err)
	if b, _ := json.Marshal(src); src.Count != 1 || strings.Contains(string(b), "private-name") || strings.Contains(string(b), "pending-01") {
		t.Fatal(string(b))
	}
	status := func() int64 { v, err := client.ClusterStatus(s.ClusterIdentity); mustNode(t, err); return v.Revision }
	op := clusterOperation{ClusterIdentity: s.ClusterIdentity, SourceNode: "a", Action: "enable-lease", Expected: status(), Isolated: true}
	cfg := &coreConfig{CoordinatorArg: a}
	cfg.ClusterOp.Value = filepath.Join(t.TempDir(), "op.json")
	apply := func() error {
		b, err := json.Marshal(op)
		mustNode(t, err)
		mustNode(t, os.WriteFile(cfg.ClusterOp.Value, b, 0600))
		return runClusterOperation(m, cfg)
	}
	if apply() == nil {
		t.Fatal("missing digest")
	}
	op.QueueDigest = src.Digest
	mustNode(t, apply())
	sealed, err := client.WorkSealed(s.ClusterIdentity)
	mustNode(t, err)
	if !sealed {
		t.Fatal("missing persistent seal")
	}
	e, err := client.Election(p, auth)
	mustNode(t, err)
	ctx := t.Context()
	early, err := e.Campaign(ctx, "a", uuid.NewString())
	mustNode(t, err)
	v, err := e.Publish(ctx, early, models.Ready)
	mustNode(t, err)
	snap, err := e.Snapshot(ctx, v.Term, 0)
	mustNode(t, err)
	w, err := snap.Work()
	mustNode(t, err)
	d := w.Definitions["pending-01"]
	if d == nil || d.User == "private-name" || d.State != ops.Queued || w.Imported == nil || w.Imported.Digest != src.Digest {
		t.Fatal(w)
	}
	cancel := ops.SharedChange{Change: ops.Change{ID: d.ID, Action: "cancel", Version: d.Version}}
	_, err = e.ChangeTask(ctx, v.Term, snap, models.OperationReceipt{ClusterIdentity: s.ClusterIdentity, Actor: "alice", Role: "admin", ID: operationID(t), Action: "tasks/cancel", Digest: "digest"}, cancel, func() bool { return true })
	mustNode(t, err)
	mustNode(t, e.Release(ctx, v.Term))
	drain := uuid.NewString()
	for _, action := range []string{"drain-lease", "disable-lease"} {
		mustNode(t, client.ChangeLeaseMode(action, p, auth, status(), drain))
	}
	sealed, err = client.WorkSealed(s.ClusterIdentity)
	mustNode(t, err)
	if !sealed || client.CheckWorkSource(s.ClusterIdentity, auth, status()) == nil {
		t.Fatal("old queue can be reactivated")
	}
	op.Expected = status()
	if apply() == nil {
		t.Fatal("imported twice")
	}
	op.SourceNode, op.QueueDigest = "", ""
	mustNode(t, apply())
	e, err = client.Election(p, auth)
	mustNode(t, err)
	early, err = e.Campaign(ctx, "b", uuid.NewString())
	mustNode(t, err)
	snap, err = e.Snapshot(ctx, early.Term, 0)
	mustNode(t, err)
	w, err = snap.Work()
	mustNode(t, err)
	if w.Busy() || w.Definitions["pending-01"].State != ops.Canceled {
		t.Fatal(w)
	}
	after, err := os.ReadFile(rawPath)
	mustNode(t, err)
	if string(raw) != string(after) {
		t.Fatal("source queue modified")
	}
}

func (f *haFixture) sharedAdmin(t *testing.T) func(...string) string {
	t.Helper()
	dir := t.TempDir()
	admin := filepath.Join(dir, "kibikv-admin")
	if out, err := exec.CommandContext(t.Context(), "go", "build", "-o", admin, "../admin").CombinedOutput(); err != nil {
		t.Fatalf("build admin: %v %s", err, out)
	}
	s := f.manifest.Clusters[0]
	key := filepath.Join(dir, "client.key")
	mustNode(t, f.root.ForCluster(s.ID, s.Generation).Derive(consoleauth.CLI).Save(key))
	return func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), admin, append([]string{"--core=" + f.manifest.Nodes["c"] + "," + f.manifest.Nodes["a"], "--cluster=" + s.Name}, args...)...)
		cmd.Env = append(os.Environ(), "KIBIKV_CORE_KEY_FILE="+key)
		// 管理命令仅从标准输出读取 JSON，诊断和操作号打印在标准错误。
		cmd.Stderr = os.Stderr
		b, err := cmd.Output()
		if err != nil {
			t.Fatalf("%v: %v: %.600s", args, err, b)
		}
		return string(b)
	}
}

func TestSharedAdminNative(t *testing.T) {
	f := newHA(t, 1, func(_ *haFixture, s *clusterSpec) { s.HA.SharedTasks = true })
	execute := f.sharedAdmin(t)
	f.start(t, "a")
	f.ready(t, 0, 0)
	file := filepath.Join(t.TempDir(), "create.json")
	mustNode(t, os.WriteFile(file, []byte(`{"action":"create","id":"check-01","spec":{"kind":"health"}}`), 0600))
	if out := execute("--task-change=" + file); !strings.Contains(out, "check-01") {
		t.Fatal(out)
	}
	awaitTask(t, f.elections[0], func(w *ops.Shared) bool {
		return w.Definitions["check-01"] != nil && w.Definitions["check-01"].State == ops.Succeeded
	})
	for _, arg := range []string{"--tasks", "--task-audit", "recovery"} {
		if out := execute(arg); !strings.Contains(out, "check-01") {
			t.Fatal(out)
		}
	}
}

func TestSharedCatalogIdentity(t *testing.T) {
	root := consoleauth.NewKey()
	id := models.ClusterIdentity{ID: uuid.NewString(), Name: "orders", Generation: 1}
	for _, kind := range []string{"alerts", "backup"} {
		dir := t.TempDir()
		mustNode(t, bindLocalCatalog(dir, kind, "a", id, root))
		mustNode(t, bindLocalCatalog(dir, kind, "a", id, root))
		for _, foreign := range []models.ClusterIdentity{{ID: uuid.NewString(), Name: id.Name, Generation: 1}, {ID: id.ID, Name: id.Name, Generation: 2}} {
			if bindLocalCatalog(dir, kind, "a", foreign, root) == nil {
				t.Fatal("adopted foreign catalog")
			}
		}
		if bindLocalCatalog(dir, kind, "b", id, root) == nil {
			t.Fatal("wrong node")
		}
		unverified := t.TempDir()
		hash := filepath.Join(unverified, fmt.Sprintf("%x", sha256.Sum256([]byte(id.Name))))
		mustNode(t, os.MkdirAll(hash, 0700))
		mustNode(t, os.WriteFile(filepath.Join(hash, kind+".json"), []byte("legacy-private"), 0600))
		if bindLocalCatalog(unverified, kind, "a", id, root) == nil {
			t.Fatal("adopted unsigned data")
		}
	}
}

func TestSharedWebhookInterrupted(t *testing.T)     { testInterruptedDelivery(t, false) }
func TestSharedHandoffExitDuringDrain(t *testing.T) { testInterruptedDelivery(t, true) }

func testInterruptedDelivery(t *testing.T, planned bool) {
	// 接收端已收到实际通知，回执尚未送达时令 Master 异常退出。
	var sent atomic.Int32
	received := make(chan struct{}, 2)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent.Add(1)
		select {
		case received <- struct{}{}:
		default:
		}
		select {
		case <-release:
		case <-r.Context().Done():
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	defer close(release)
	f := newHA(t, 1, func(_ *haFixture, s *clusterSpec) {
		s.HA.TaskChannel = "receiver"
		addWorkConfig(t, s, fmt.Sprintf("alerts_enabled=true\n[[alert_channels]]\nname='receiver'\ntype='webhook'\nurl=%q\n", srv.URL))
	})
	nodes := map[string]*exec.Cmd{"a": f.start(t, "a"), "b": f.start(t, "b")}
	leader := f.ready(t, 0, 0)
	path := "/api/topom/tasks/" + rpc.NewXAuth(leader.Name)
	op := operationID(t)
	body := `{"action":"create","id":"health-02","notify":true,"spec":{"kind":"health"}}`
	f.request(t, 0, leader.NodeID, "PUT", path, op, body, 200)
	select {
	case <-received:
	case <-time.After(10 * time.Second):
		t.Fatal("no notification")
	}
	var handoff models.OperationReceipt
	if planned {
		// 通知已发送，此时交回只能登记为等待。进程直接退出，接班者只核对原记录。
		step := operationID(t)
		resp := f.request(t, 0, leader.NodeID, "PUT", "/api/topom/leadership/step-down/"+rpc.NewXAuth(leader.Name), step, fmt.Sprintf(`{"expected_epoch":%d,"confirm":true}`, leader.Epoch), 503)
		if !strings.Contains(resp, "handoff_waiting") {
			t.Fatal("missing pending handoff")
		}
		query := f.request(t, 0, leader.NodeID, "GET", "/api/v1/operations/"+step, "", "", 200)
		mustNode(t, json.Unmarshal([]byte(query), &handoff))
		if handoff.State != "waiting" || handoff.ID != step || handoff.Epoch != leader.Epoch || handoff.Revision <= 0 {
			t.Fatal("wrong pending operation")
		}
	}
	mustNode(t, nodes[leader.NodeID].Process.Kill())
	after := f.ready(t, 0, leader.Epoch)
	if planned {
		var revision int64
		for range 2 {
			query := f.request(t, 0, after.NodeID, "GET", "/api/v1/operations/"+handoff.ID, "", "", 200)
			var final models.OperationReceipt
			mustNode(t, json.Unmarshal([]byte(query), &final))
			if final.ID != handoff.ID || final.State != "committed" || final.Epoch != handoff.Epoch || final.Revision <= handoff.Revision || final.Digest != handoff.Digest || revision > 0 && revision != final.Revision {
				t.Fatal("replayed or misattributed completion")
			}
			revision = final.Revision
		}
		if f.ready(t, 0, 0) != after {
			t.Fatal("successor released its own lock")
		}
	}
	f.request(t, 0, after.NodeID, "PUT", path, op, body, 200)
	w := awaitTask(t, f.elections[0], func(w *ops.Shared) bool {
		for _, r := range w.Runs {
			if r.Notification != nil && r.Notification.State == ops.Unknown {
				return true
			}
		}
		return false
	})
	if len(w.Runs) != 1 || sent.Load() != 1 || !w.Busy() {
		t.Fatal("replayed or lost notification")
	}
	for _, r := range w.Runs {
		if r.State != ops.Succeeded || r.Outcome != ops.Confirmed || r.Notification.Node != leader.NodeID {
			t.Fatal(r)
		}
		ack := fmt.Sprintf(`{"action":"ack","id":"health-02","scheduled_at":%d,"version":%d,"isolation_confirmed":true}`, r.At, r.Version)
		f.request(t, 0, after.NodeID, "PUT", path, operationID(t), ack, 200)
	}
	w, _ = readShared(t, f.elections[0])
	if w.Busy() || sent.Load() != 1 {
		t.Fatal("outstanding notification")
	}
}

// 已证实的局部冲突只允许独立空分组操作。关联分组和需要完整拓扑的任务继续拒绝。
func TestSharedScopedGroup(t *testing.T) {
	f := newHA(t, 1, func(_ *haFixture, s *clusterSpec) { s.HA.SharedTasks = true })
	name := f.manifest.Clusters[0].Name
	fault, err := v3.New(v3.Config{Endpoints: []string{f.a.EndpointsFlag}, DialTimeout: time.Second})
	mustNode(t, err)
	defer fault.Close()
	target := models.GroupPath(name, 7)
	_, err = fault.Put(t.Context(), target, string((&models.Group{Id: 7, PitrJobID: "maintenance"}).Encode()))
	mustNode(t, err)
	f.start(t, "a")
	var term models.Term
	for until := time.Now().Add(15 * time.Second); time.Now().Before(until); time.Sleep(50 * time.Millisecond) {
		v, err := f.elections[0].Observe(t.Context())
		if err == nil && v.Term.Phase == models.Degraded {
			term = v.Term
			break
		}
	}
	if term.Epoch == 0 {
		t.Fatal("restricted group did not converge")
	}
	auth := rpc.NewXAuth(name)
	f.request(t, 0, "a", "PUT", "/api/topom/group/remove/"+auth+"/7", operationID(t), "", 409)
	f.request(t, 0, "a", "PUT", "/api/topom/group/create/"+auth+"/8", operationID(t), "", 200)
	f.request(t, 0, "a", "PUT", "/api/topom/group/remove/"+auth+"/8", operationID(t), "", 200)
	f.request(t, 0, "a", "PUT", "/api/topom/tasks/"+auth, operationID(t), `{"action":"create","id":"health-01","spec":{"kind":"health"}}`, 409)
	_, err = fault.Put(t.Context(), target, string((&models.Group{Id: 7}).Encode()))
	mustNode(t, err)
	if f.ready(t, 0, 0).Epoch != term.Epoch {
		t.Fatal("unnecessary election")
	}
}

// 任务号、频道名和发起人都相同。跨集群错投不能被全局通知计数掩盖。
func TestSharedTaskAndAuditIsolation(t *testing.T) {
	sent := map[string]*atomic.Int32{}
	f := newHA(t, 2, func(_ *haFixture, s *clusterSpec) {
		id := s.ClusterIdentity
		count := new(atomic.Int32)
		sent[id.ID] = count
		endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var payload map[string]any
			if json.NewDecoder(r.Body).Decode(&payload) != nil || len(payload) != 6 || payload["cluster_id"] != id.ID || payload["generation"] != float64(id.Generation) || payload["task_id"] != "health-01" {
				t.Errorf("wrong notification for %s", id.Name)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			count.Add(1)
			w.WriteHeader(http.StatusNoContent)
		}))
		t.Cleanup(endpoint.Close)
		s.HA.TaskChannel = "shared"
		addWorkConfig(t, s, fmt.Sprintf("alerts_enabled=true\n[[alert_channels]]\nname='shared'\ntype='webhook'\nurl=%q\n", endpoint.URL))
	})
	f.start(t, "a")
	f.start(t, "b")
	// 一台已完成选主时，另一入口可能尚未开放路由。只重试就绪探测。
	probe := &http.Client{Timeout: time.Second}
	for _, name := range []string{"a", "b"} {
		for until := time.Now().Add(15 * time.Second); ; time.Sleep(50 * time.Millisecond) {
			res, err := probe.Get("http://" + f.manifest.Nodes[name] + "/health/ready")
			if err == nil {
				res.Body.Close()
				if res.StatusCode == http.StatusOK {
					break
				}
			}
			if time.Now().After(until) {
				t.Fatalf("ingress %s not ready", name)
			}
		}
	}
	requests := []string{operationID(t), operationID(t)}
	for i, s := range f.manifest.Clusters {
		f.ready(t, i, 0)
		f.request(t, i, "a", "PUT", "/api/topom/tasks/"+rpc.NewXAuth(s.Name), requests[i], `{"action":"create","id":"health-01","notify":true,"spec":{"kind":"health"}}`, 200)
	}
	for i, s := range f.manifest.Clusters {
		work := awaitTask(t, f.elections[i], func(w *ops.Shared) bool {
			for _, run := range w.Runs {
				if run.Notification != nil && run.Notification.State == ops.Confirmed {
					return true
				}
			}
			return false
		})
		if work.ClusterIdentity != s.ClusterIdentity || len(work.Runs) != 1 || sent[s.ID].Load() != 1 {
			t.Fatal("mixed task histories", s.Name)
		}
		raw := f.request(t, i, "b", "GET", "/api/topom/audit/operations/"+rpc.NewXAuth(s.Name), "", "", 200)
		var result struct {
			ID         string      `json:"cluster_id"`
			Generation uint64      `json:"generation"`
			Events     []ops.Event `json:"events"`
		}
		mustNode(t, json.Unmarshal([]byte(raw), &result))
		var actions, notifications int
		for _, event := range result.Events {
			if event.Request == requests[1-i] {
				t.Fatal("another cluster's request in audit")
			}
			if event.Request == requests[i] && event.Actor == "alice" {
				actions++
			}
			if event.Action == "notify/confirmed" {
				notifications++
			}
		}
		if result.ID != s.ID || result.Generation != s.Generation || actions != 1 || notifications != 1 {
			t.Fatalf("%s: requests=%d notifications=%d", s.Name, actions, notifications)
		}
	}
}
