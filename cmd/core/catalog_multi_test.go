package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/coreclient"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

// A 固定在旧快照，B 正常同步。即使首个地址恰好是落后节点，发现与状态也必须一致。
func TestCatalogMultiAddress(t *testing.T) {
	for _, unit := range []bool{false, true} {
		t.Run(fmt.Sprintf("rendered=%v", unit), func(t *testing.T) {
			f := newHA(t, 0, nil)
			m := f.manifest
			m.Clusters = []clusterSpec{}
			m.ClusterDirectory = t.TempDir()
			mustNode(t, os.Chmod(m.ClusterDirectory, 0700))
			m.DirectoryKey = filepath.Join(t.TempDir(), "root")
			mustNode(t, f.root.Save(m.DirectoryKey))
			a, err := newCoreNode(m, f.a)
			mustNode(t, err)
			defer a.close()
			a.catalog.retiring = map[string]<-chan struct{}{}
			_, err = a.syncCatalog(t.Context())
			mustNode(t, err)
			a.routing.Store(true)
			srv := &http.Server{Handler: a}
			go srv.Serve(a.listener)
			defer srv.Close()
			other := m
			other.NodeID = "b"
			other.AdminAddr = m.Nodes["b"]
			other.StateDir = filepath.Join(t.TempDir(), "state")
			if unit {
				startFromUnit(t, other, f.a.EndpointsFlag)
			} else {
				b, err := newCoreNode(other, f.a)
				mustNode(t, err)
				defer b.close()
				mustNode(t, b.startAll())
				server := &http.Server{Handler: b}
				go server.Serve(b.listener)
				defer server.Close()
			}
			s := nodeSpec(t, f.root, "orders")
			s.Mode = models.ManagedLease
			s.HA = &leaseSettings{TTL: 5, Deadline: 3, Retry: 1, Drain: 4}
			raw, err := json.Marshal(s)
			mustNode(t, err)
			mustNode(t, os.WriteFile(filepath.Join(m.ClusterDirectory, s.ID+".json"), raw, 0600))
			cfg := &coreConfig{CoordinatorArg: f.a}
			cfg.ClusterOp.Value = filepath.Join(t.TempDir(), "op.json")
			drain := uuid.NewString()
			op := func(action string) {
				t.Helper()
				var rev int64
				if action != "register" {
					status, err := f.client.ClusterStatus(s.ClusterIdentity)
					mustNode(t, err)
					rev = status.Revision
				}
				b, err := json.Marshal(clusterOperation{ClusterIdentity: s.ClusterIdentity, Action: action, Expected: rev, Isolated: true, DrainID: drain})
				mustNode(t, err)
				mustNode(t, os.WriteFile(cfg.ClusterOp.Value, b, 0600))
				mustNode(t, runClusterOperation(m, cfg))
			}
			key := f.root.ForCluster(s.ID, s.Generation).Derive(consoleauth.Admin)
			tr, err := coreclient.New(nil, a.addr+","+other.AdminAddr, func(r *http.Request) error {
				if r.URL.Path == "/api/v1/clusters" {
					f.root.SignDirectory(r, time.Now())
					return nil
				}
				return key.Sign(r, consoleauth.Identity{Role: consoleauth.Admin, User: "alice", Product: s.ID}, time.Now())
			})
			mustNode(t, err)
			check := func(size, code int) {
				t.Helper()
				for _, path := range []string{"/api/v1/clusters", "/clusters/orders/api/topom/leadership/" + rpc.NewXAuth(s.Name)} {
					for i := 0; i < 4; i++ {
						r, err := http.NewRequestWithContext(t.Context(), "GET", "http://"+a.addr+path, nil)
						mustNode(t, err)
						res, err := tr.RoundTrip(r)
						mustNode(t, err)
						if path == "/api/v1/clusters" {
							var got []models.ClusterIdentity
							if res.StatusCode != 200 || json.NewDecoder(res.Body).Decode(&got) != nil || len(got) != size || size == 1 && got[0] != s.ClusterIdentity {
								t.Errorf("directory %d %v, want %d", res.StatusCode, got, size)
							}
						} else if res.StatusCode != code {
							t.Errorf("status %d want %d", res.StatusCode, code)
						}
						res.Body.Close()
					}
				}
			}
			wait := func(ok func() bool) {
				t.Helper()
				for until := time.Now().Add(18 * time.Second); time.Now().Before(until); time.Sleep(40 * time.Millisecond) {
					if ok() {
						return
					}
				}
				t.Fatal("node readiness timed out")
			}
			wait(func() bool {
				res, err := http.Get("http://" + other.AdminAddr + "/health/ready")
				if err != nil {
					return false
				}
				res.Body.Close()
				return res.StatusCode == 200
			})
			check(0, 404)
			op("register")
			op("enable-lease")
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if _, err = a.syncCatalog(ctx); err == nil {
				t.Fatal("expected canceled sync")
			}
			wait(func() bool {
				code, _ := signedNodeRequest(t, other.AdminAddr, "/clusters/orders/api/topom/leadership/"+rpc.NewXAuth(s.Name), s, f.root)
				return code == 200
			})
			check(1, 200)
			_, err = a.syncCatalog(t.Context())
			mustNode(t, err)
			check(1, 200)
			op("drain-lease")
			wait(func() bool {
				st, err := f.client.ClusterStatus(s.ClusterIdentity)
				return err == nil && st.LockRevision == 0
			})
			op("disable-lease")
			op("detach")
			// A 仍保留活动快照，不能因为本地已加载就继续返回旧的 200 状态。
			check(0, 404)
			wait(func() bool {
				code, _ := signedNodeRequest(t, other.AdminAddr, "/clusters/orders/api/topom/leadership/"+rpc.NewXAuth(s.Name), s, f.root)
				return code == 404
			})
			check(0, 404)
			_, err = a.syncCatalog(t.Context())
			mustNode(t, err)
			check(0, 404)
		})
	}
}

// 使用生成的 ExecStart 参数，仅替换安装目录和测试进程入口，不安装系统服务。
func startFromUnit(t *testing.T, m nodeManifest, endpoint string) {
	t.Helper()
	dir := t.TempDir()
	manifest := filepath.Join(dir, "clusters.json")
	b, err := json.Marshal(m)
	mustNode(t, err)
	mustNode(t, os.WriteFile(manifest, b, 0600))
	mustNode(t, os.WriteFile(filepath.Join(dir, "etcd.toml"), []byte(fmt.Sprintf("endpoints = [%q]\n", endpoint)), 0600))
	out, err := exec.Command("python3", "-B", "../../deploy/render.py", "--managed-core", manifest, "--output-dir", dir).CombinedOutput()
	if err != nil {
		t.Fatalf("render: %s", out)
	}
	unit, err := os.ReadFile(filepath.Join(dir, "kibikv_core_"+m.NodeID+".service"))
	mustNode(t, err)
	_, args, ok := strings.Cut(string(unit), "ExecStart=/opt/kibikv/bin/kibikv-core ")
	if !ok {
		t.Fatal("missing ExecStart")
	}
	args, _, _ = strings.Cut(args, "\n")
	argv := strings.Fields(args)
	if len(argv) != 2 {
		t.Fatal("invalid ExecStart")
	}
	cmd := exec.Command(os.Args[0], "-test.run="+coreStartupHelperRun)
	cmd.Env = append(os.Environ(), coreStartupHelperEnv+"=1", coreStartupArgsEnv+"="+strings.ReplaceAll(strings.Join(argv, "\n"), "/opt/kibikv/etc/"+m.NodeID+"/", dir+"/"))
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	child(t, cmd)
}
