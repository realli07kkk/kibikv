//go:build unix

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/migration"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/ops"
	"github.com/realli07kkk/kibikv/pkg/topom"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
	goredis "github.com/redis/go-redis/v9"
	v3 "go.etcd.io/etcd/client/v3"
)

// 只对本用例新建的空目录、随机回环端口和专属进程执行清库。
// 共享模式不派发 Shake。用原进程的实际 PID 和操作记录复现升级时留下的在途工作。
func TestSharedInterruptedShake(t *testing.T) {
	f := newHA(t, 1, func(f *haFixture, s *clusterSpec) { s.HA.SharedTasks = true })
	connect := func(name string) (migration.Endpoint, *goredis.Client) {
		server := nodeServer(t, name)
		e := migration.Endpoint{Kind: migration.EndpointStandalone, Address: server.Address, Password: "backend-" + name}
		c := goredis.NewClient(&goredis.Options{Addr: e.Address, Password: e.Password, MaxRetries: -1})
		t.Cleanup(func() { c.Close() })
		return e, c
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "kibikv-shake")
	if output, err := exec.Command("go", "build", "-mod=readonly", "-o", bin, "../shake").CombinedOutput(); err != nil {
		t.Fatal(err, string(output))
	}
	source, src := connect("source")
	target, dst := connect("destination")
	ctx := t.Context()
	mustNode(t, src.Set(ctx, "from-source", "before", 0).Err())
	mustNode(t, dst.Set(ctx, "only-on-target", "sentinel", 0).Err())
	// 不指定持久地址，所有进程与数据仅存活在本测试。
	leader := f.start(t, "a")
	term := f.ready(t, 0, 0)
	spec := migration.Spec{ID: "transfer-0001", Name: "interrupted", Source: source, Target: target, Mode: migration.ModeSync, Advanced: migration.Advanced{EmptyDBBeforeSync: true, Ncpu: 1}}
	data, err := json.Marshal(spec)
	mustNode(t, err)
	path := filepath.Join(dir, "spec.json")
	mustNode(t, os.WriteFile(path, data, 0600))
	cmd := exec.Command(bin, "--spec", path)
	cmd.Dir = dir
	mustNode(t, cmd.Start())
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	current := ops.Operation{ID: spec.ID, Kind: ops.Migration, State: ops.Running, Stage: "clear", Outcome: ops.Unknown, OriginNode: term.NodeID, OriginBoot: term.BootID, Epoch: term.Epoch, Version: 1, Created: time.Now().Unix(), Updated: time.Now().Unix(), WorkerPID: cmd.Process.Pid}
	ledger := ops.Ledger{Revision: 1, Entries: map[string]ops.Operation{current.ID: current}}
	mustNode(t, ledger.Validate())
	encoded, err := json.Marshal(ledger)
	mustNode(t, err)
	store, err := v3.New(v3.Config{Endpoints: []string{f.a.EndpointsFlag}, DialTimeout: time.Second})
	mustNode(t, err)
	defer store.Close()
	_, err = store.Put(ctx, models.OperationsPath(term.Name), string(encoded))
	mustNode(t, err)
	until := func(description string, check func() bool) {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(80 * time.Millisecond) {
			if check() {
				return
			}
		}
		t.Fatalf("%s timed out", description)
	}
	until("snapshot and clear", func() bool {
		a, e := dst.Get(ctx, "from-source").Result()
		b, x := dst.Exists(ctx, "only-on-target").Result()
		return e == nil && x == nil && a == "before" && b == 0
	})
	mustNode(t, src.Set(ctx, "from-source", "after", 0).Err())
	until("incremental echo", func() bool { return dst.Get(ctx, "from-source").Val() == "after" })
	mustNode(t, leader.Process.Kill())
	mustNode(t, cmd.Process.Kill())
	_ = cmd.Wait()
	mustNode(t, dst.Set(ctx, "after-stop", "preserve", 0).Err())
	f.start(t, "b")
	var next models.Term
	until("protected takeover", func() bool {
		v, err := f.elections[0].Observe(ctx)
		next = v.Term
		return err == nil && next.Epoch > term.Epoch && next.Phase == models.RecoveryOnly
	})
	auth := rpc.NewXAuth(term.Name)
	var view topom.RecoveryView
	mustNode(t, json.Unmarshal([]byte(f.request(t, 0, "b", "GET", "/api/topom/recovery/"+auth, "", "", 200)), &view))
	record := view.Operations.Entries[current.ID]
	if !view.EvidenceOnly || record.WorkerPID != current.WorkerPID || record.OriginBoot != term.BootID || !record.NeedsReview(next.Epoch) || len(view.Restrictions) != 1 || view.Restrictions[0].FileStatus != "origin_only" {
		t.Fatal("handover lost worker evidence")
	}
	id := operationID(t)
	for range 2 {
		f.request(t, 0, "b", "PUT", "/api/topom/recovery/ack/"+auth, id, fmt.Sprintf(`{"operation_id":%q,"epoch":%d,"version":1}`, current.ID, term.Epoch), 200)
	}
	f.ready(t, 0, term.Epoch)
	result, err := store.Get(ctx, models.OperationsPath(term.Name))
	mustNode(t, err)
	mustNode(t, json.Unmarshal(result.Kvs[0].Value, &ledger))
	r := ledger.Entries[current.ID]
	if r.State != ops.Closed || r.Outcome != ops.Unknown || r.Version != 2 || r.ReviewedEpoch != next.Epoch || dst.Get(ctx, "after-stop").Val() != "preserve" || dst.Get(ctx, "from-source").Val() != "after" {
		t.Fatal("replayed or misclassified transfer")
	}
}
