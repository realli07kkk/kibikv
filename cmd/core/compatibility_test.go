//go:build unix && compatibility

package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/internal/testtls"
	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/utils/localstate"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
	goredis "github.com/redis/go-redis/v9"
)

type rollingStatus struct {
	ID         string          `json:"cluster_id"`
	Generation uint64          `json:"generation"`
	Leader     models.Term     `json:"leader"`
	Confirmed  bool            `json:"confirmed"`
	Conditions []condition     `json:"conditions"`
	Features   []featureStatus `json:"features"`
}

func (f *transferLab) rollingCore(t *testing.T, bin, node string) *exec.Cmd {
	t.Helper()
	dir := t.TempDir()
	m := f.manifest
	m.NodeID, m.AdminAddr, m.StateDir = node, m.Nodes[node], filepath.Join(dir, "state")
	raw, err := json.Marshal(m)
	mustNode(t, err)
	file := filepath.Join(dir, "node.json")
	mustNode(t, os.WriteFile(file, raw, 0600))
	cmd := exec.Command(bin, "--clusters="+file, "--etcd="+f.a.EndpointsFlag)
	cmd.Stderr = os.Stderr
	child(t, cmd)
	return cmd
}

// 只使用本轮在两个临时目录生成的账号与证书。通过真实目录获取租户身份，旧版 Console 不需要认识新条件。
func (f *transferLab) rollingConsole(t *testing.T, bin string) func() []byte {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "auth")
	init := exec.CommandContext(t.Context(), bin, "--init-console="+dir)
	init.Stdin = strings.NewReader("local-test-only-28\n")
	init.Stderr = os.Stderr
	mustNode(t, init.Run())
	key := filepath.Join(dir, "gateway.key")
	mustNode(t, os.Rename(key, key+".initial"))
	mustNode(t, f.root.Save(key))
	s := f.manifest.Clusters[0]
	accounts, err := localstate.Open(dir, "codis-fe", "accounts.json", 1<<20)
	mustNode(t, err)
	var state struct {
		Revision int64
		Users    map[string]map[string]json.RawMessage
	}
	ok, err := accounts.Read(&state)
	if !ok || err != nil || state.Users["admin"] == nil {
		t.Fatal("initial account unavailable", err)
	}
	grants, err := json.Marshal(map[string]string{"*": "admin", "cluster:" + s.ID: "reader"})
	mustNode(t, err)
	state.Users["admin"]["grants"] = grants
	state.Revision++
	mustNode(t, accounts.Write(state))
	cert := testtls.New(t)
	ca, err := os.ReadFile(cert.CA)
	mustNode(t, err)
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		t.Fatal("local CA")
	}
	jar, err := cookiejar.New(nil)
	mustNode(t, err)
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}}
	t.Cleanup(transport.CloseIdleConnections)
	client := &http.Client{Transport: transport, Jar: jar, Timeout: 5 * time.Second}
	addr := loopback(t)
	assets, err := filepath.Abs("../console/assets")
	mustNode(t, err)
	if filepath.Dir(bin) == os.Getenv("KIBIKV_COMPAT_OLD") {
		assets = os.Getenv("KIBIKV_COMPAT_OLD_ASSETS")
		if !filepath.IsAbs(assets) {
			t.Fatal("missing historical console assets")
		}
	}
	cmd := exec.Command(bin, "--listen="+addr, "--assets-dir="+assets, "--console-auth-dir="+dir, "--core-endpoints="+f.manifest.Nodes["a"]+","+f.manifest.Nodes["b"], "--tls-cert-file="+cert.Cert, "--tls-key-file="+cert.Key)
	cmd.Stderr = os.Stderr
	child(t, cmd)
	get := func(path string) ([]byte, int, error) {
		res, err := client.Get("https://" + addr + path)
		if err != nil {
			return nil, 0, err
		}
		defer res.Body.Close()
		data, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
		return data, res.StatusCode, err
	}
	for until := time.Now().Add(8 * time.Second); ; time.Sleep(40 * time.Millisecond) {
		_, code, err := get("/list")
		if err == nil && code == 401 {
			break
		}
		if time.Now().After(until) {
			t.Fatal("Console did not require login", code, err)
		}
	}
	req, err := http.NewRequestWithContext(t.Context(), "POST", "https://"+addr+"/console/login", strings.NewReader(`{"name":"admin","password":"local-test-only-28"}`))
	mustNode(t, err)
	req.Header.Set("X-Codis-Console", "1")
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
	mustNode(t, err)
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatal("Console login", res.StatusCode)
	}
	return func() []byte {
		t.Helper()
		raw, code, err := get("/list")
		var names []string
		if err != nil || code != 200 || json.Unmarshal(raw, &names) != nil || !slices.Equal(names, []string{s.Name}) {
			t.Fatal("directory mismatch", code, err)
		}
		raw, code, err = get("/api/topom/leadership/" + rpc.NewXAuth(s.Name) + "?forward=" + s.Name)
		if err != nil || code != 200 {
			t.Fatal("Console leadership", code, err)
		}
		return raw
	}
}

func TestCompatibilityRollingBinaries(t *testing.T) {
	old, now := os.Getenv("KIBIKV_COMPAT_OLD"), os.Getenv("KIBIKV_COMPAT_CURRENT")
	if !filepath.IsAbs(old) || !filepath.IsAbs(now) || old == now {
		t.Fatal("use the compatibility runner")
	}
	f := prepareTransferLab(t, "sync", nil, [2]string{filepath.Join(old, "proxy"), filepath.Join(now, "proxy")}, true)
	s := f.manifest.Clusters[0]
	st := models.NewStore(f.client, s.Name)
	cliKey := filepath.Join(t.TempDir(), "cli.key")
	mustNode(t, f.root.ForCluster(s.ID, s.Generation).Derive(consoleauth.CLI).Save(cliKey))
	run := func(dir, node string, args ...string) []byte {
		t.Helper()
		ctx, stop := context.WithTimeout(t.Context(), 12*time.Second)
		defer stop()
		cmd := exec.CommandContext(ctx, filepath.Join(dir, "admin"), append([]string{"--core=" + f.manifest.Nodes[node], "--cluster=" + s.Name}, args...)...)
		cmd.Env = append(os.Environ(), "KIBIKV_CORE_KEY_FILE="+cliKey)
		cmd.Stderr = os.Stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("Admin %v: %v", args, err)
		}
		return out
	}
	const key = movingTag + "rolling"
	clients := make([]*goredis.Client, 2)
	for i, addr := range f.addresses {
		c := goredis.NewClient(&goredis.Options{Addr: addr, Username: "orders", Password: "local-only", Protocol: 2, DisableIdentity: true, MaxRetries: -1})
		t.Cleanup(func() { c.Close() })
		clients[i] = c
	}
	ctx := t.Context()
	check := func(term models.Term, group int, earlier, updated string, consoles ...func() []byte) {
		t.Helper()
		verify := func(raw []byte) {
			t.Helper()
			var status rollingStatus
			mustNode(t, json.Unmarshal(raw, &status))
			if status.ID != s.ID || status.Generation != s.Generation || !status.Confirmed || !status.Leader.SameOwner(term) || (len(status.Conditions) > 0) != (term.NodeID == "b") {
				t.Fatal("leadership mismatch", term.NodeID, status.ID, status.Generation, len(status.Conditions))
			}
			if term.NodeID != "b" {
				if len(status.Features) != 0 {
					t.Fatal("invented capabilities on legacy Core")
				}
				return
			}
			// 两代 Admin 与 Console 读取相同来源。核对稳定字段，不要求不同请求的时间戳相同。
			want := map[string]string{"master": "owner_confirmed", "takeover": "operational", "proxy_routes": "routes_confirmed"}
			for _, c := range status.Conditions {
				reason, ok := want[c.Type]
				if !ok {
					continue
				}
				if c.ClusterIdentity != s.ClusterIdentity || c.Epoch != term.Epoch || c.Status != "true" || c.Reason != reason || c.Message != conditionText[reason] || c.Sampled == 0 || c.Revision <= 0 {
					t.Fatal("management status differs from active owner", c.Type, c.Status, c.Reason, c.Epoch)
				}
				if c.Type == "proxy_routes" && (c.Required != len(clients) || c.Confirmed != c.Required) {
					t.Fatal("incomplete route sample", c.Required, c.Confirmed)
				}
				delete(want, c.Type)
			}
			if len(want) != 0 || len(status.Features) != len(models.ManagedFeatures()) {
				t.Fatal("missing checks during upgrade", want, len(status.Features))
			}
			at := slices.IndexFunc(status.Features, func(x featureStatus) bool { return x.Name == "online_slot_moves" })
			if at < 0 || !status.Features[at].Supported || status.Features[at].Intent != "true" || status.Features[at].Check != "required" {
				t.Fatal("mixed-version capability changed", status.Features)
			}
		}
		for _, dir := range []string{old, now} {
			verify(run(dir, term.NodeID, "--leadership"))
		}
		for _, console := range consoles {
			verify(console())
		}
		slot, err := st.LoadSlotMapping(f.slot, true)
		mustNode(t, err)
		acl, err := st.LoadACL(true)
		mustNode(t, err)
		if slot.GroupId != group || !acl.Enabled || acl.Revision != 1 || len(acl.Users) != 1 || acl.Users[0].Name != "orders" || acl.Users[0].DB == nil || *acl.Users[0].DB != 7 {
			t.Fatal("slot or policy changed across version boundary")
		}
		if earlier != "" {
			for _, c := range clients {
				if v, err := c.Get(ctx, key).Result(); err != nil || v != earlier {
					t.Fatal("lost prior value", v, err)
				}
			}
		}
		mustNode(t, clients[group-1].Set(ctx, key, updated, 0).Err())
		for _, c := range clients {
			if v, err := c.Get(ctx, key).Result(); err != nil || v != updated {
				t.Fatal("readback", v, err)
			}
			if err := c.Del(ctx, key).Err(); err == nil || !strings.Contains(err.Error(), "NOPERM") {
				t.Fatal("privilege changed", err)
			}
		}
	}
	a := f.rollingCore(t, filepath.Join(old, "core"), "a")
	first := f.ready(t, 0, 0)
	legacy := f.rollingConsole(t, filepath.Join(old, "console"))
	current := f.rollingConsole(t, filepath.Join(now, "console"))
	check(first, 1, "", "old", legacy, current)
	b := f.rollingCore(t, filepath.Join(now, "core"), "b")
	mustNode(t, a.Process.Signal(syscall.SIGTERM))
	second := f.ready(t, 0, first.Epoch)
	if second.NodeID != "b" {
		t.Fatal("new Core did not take over")
	}
	check(second, 1, "old", "new", legacy, current)
	raw := run(old, "b", "--move-slot", fmt.Sprintf("--sid=%d", f.slot), "--gid-from=1", "--gid-to=2", fmt.Sprintf("--record-epoch=%d", second.Epoch), "--confirm")
	var pending models.OperationReceipt
	mustNode(t, json.Unmarshal(raw, &pending))
	if pending.ID == "" || pending.ClusterIdentity != s.ClusterIdentity || pending.Action != "slot-move" || pending.State == models.MoveDone || pending.Epoch != second.Epoch {
		t.Fatal("initial receipt not pending", pending.State)
	}
	query := func(dir, node string) models.OperationReceipt {
		t.Helper()
		var rec models.OperationReceipt
		mustNode(t, json.Unmarshal(run(dir, node, "--operation="+pending.ID), &rec))
		if rec.ID != pending.ID || rec.Epoch != pending.Epoch || rec.Digest != pending.Digest || rec.ClusterIdentity != s.ClusterIdentity || rec.Revision < pending.Revision {
			t.Fatal("changed receipt identity")
		}
		return rec
	}
	var done models.OperationReceipt
	for until := time.Now().Add(16 * time.Second); ; time.Sleep(60 * time.Millisecond) {
		done = query(now, "b")
		if done.State == models.MoveDone {
			break
		}
		if time.Now().After(until) {
			t.Fatal("migration did not complete", done.State)
		}
	}
	check(second, 2, "new", "moved", legacy, current)
	// 只有终态和两入口实际读回一致才允许回到旧写端。
	if query(old, "b") != done {
		t.Fatal("old client disagrees")
	}
	f.rollingCore(t, filepath.Join(old, "core"), "a")
	mustNode(t, b.Process.Signal(syscall.SIGTERM))
	last := f.ready(t, 0, second.Epoch)
	if last.NodeID != "a" || query(old, "a") != done || query(now, "a") != done {
		t.Fatal("rollback receipt mismatch")
	}
	check(last, 2, "moved", "rollback", legacy, current)
	if got, err := moveClient(t, f.dst.Address, "backend-"+s.Name, 7).Get(ctx, key).Result(); err != nil || got != "rollback" {
		t.Fatal("destination DB", got, err)
	}
	if err := moveClient(t, f.src.Address, "backend-"+s.Name, 7).Get(ctx, key).Err(); err != goredis.Nil {
		t.Fatal("source DB", err)
	}
}
