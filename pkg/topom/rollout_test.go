package topom

import (
	stdcontext "context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/ops"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/utils/redis"
)

func testRolloutFiles(t *testing.T, dir, digest string) string {
	t.Helper()
	hook := filepath.Join(dir, "deployment")
	source := "#!/bin/sh\nset -eu\n[ \"$#\" = 5 ]\n[ -z \"${ROLL_OUT_PRIVATE:-}\" ]\nprintf '%s %s\\n' \"$1\" \"$3\" >> steps\n"
	if e := os.WriteFile(hook, []byte(source), 0700); e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(dir, "release.json")
	b, _ := json.Marshal(rolloutManifest{Hook: hook, SHA256: digest, MinOnline: 1, Drain: 3, Verify: 12, Soak: 1})
	if e := os.WriteFile(path, b, 0600); e != nil {
		t.Fatal(e)
	}
	return path
}

func TestRolloutManifestValidation(t *testing.T) {
	dir := t.TempDir()
	path := testRolloutFiles(t, dir, strings.Repeat("a", 64))
	m, e := loadRollout(path)
	if e != nil {
		t.Fatal(e)
	}
	t.Setenv("ROLL_OUT_PRIVATE", "secret")
	if b, err := os.ReadFile(m.Hook); err != nil || len(b) == 0 {
		t.Fatal(err)
	} else {
		if err = os.WriteFile(m.Hook, append(b, '\n'), 0700); err != nil {
			t.Fatal(err)
		}
		if changed, err := loadRollout(path); err != nil || changed.fingerprint == m.fingerprint {
			t.Fatal("hook change missed", err)
		}
	}
	if err := os.Chmod(m.Hook, 0777); err != nil {
		t.Fatal(err)
	}
	if _, err := loadRollout(path); err == nil {
		t.Fatal("writable hook")
	}
	if err := os.Chmod(m.Hook, 0700); err != nil {
		t.Fatal(err)
	}
	cfg := *config
	cfg.ProxyRolloutFile = path
	if cfg.Validate() == nil {
		t.Fatal("rollout lacks task and account gates")
	}
	cfg.TasksEnabled = true
	if cfg.Validate() == nil {
		t.Fatal("missing roles")
	}
	m.MinOnline = 0
	b, _ := json.Marshal(m)
	os.WriteFile(path, b, 0600)
	if _, err := loadRollout(path); err == nil {
		t.Fatal("zero reserve")
	}
}

func TestRolloutRealProxy(t *testing.T)         { testProxyInstall(t, false) }
func TestSharedInterruptedRollout(t *testing.T) { testProxyInstall(t, true) }

func testProxyInstall(t *testing.T, interrupt bool) {
	t.Setenv("ROLL_OUT_PRIVATE", "not-in-hook")
	dir := t.TempDir()
	bin := filepath.Join(dir, "kibikv-proxy")
	if b, e := exec.Command("go", "build", "-mod=readonly", "-o", bin, "../../cmd/proxy").CombinedOutput(); e != nil {
		t.Fatal(string(b), e)
	}
	b, e := os.ReadFile(bin)
	if e != nil {
		t.Fatal(e)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(b))
	cfg := *config
	cfg.ProductAuth = ""
	cfg.TasksEnabled = true
	cfg.TasksDirectory = t.TempDir()
	cfg.ProxyRolloutFile = testRolloutFiles(t, dir, digest)
	cfg.ConsoleGatewayKeyFile = filepath.Join(dir, "gateway.key")
	if e := consoleauth.NewKey().Save(cfg.ConsoleGatewayKeyFile); e != nil {
		t.Fatal(e)
	}
	s := openTopomWithConfig(t, &cfg)
	defer s.Close()
	backend := startMigrationRedis(t, migrationServerBinary(t))
	contextCreateGroup(t, s, &models.Group{Id: 1, Servers: []*models.GroupServer{{Addr: backend.addr}}})
	slots := make([]*models.SlotMapping, models.MaxSlotNum)
	for i := range slots {
		slots[i] = &models.SlotMapping{Id: i, GroupId: 1}
	}
	if e = s.store.UpdateSlotMappings(slots); e != nil {
		t.Fatal(e)
	}
	s.dirtyCacheAll()
	makeProxy := func() (*proxy.Proxy, *proxy.Config) {
		c := proxy.NewDefaultConfig()
		c.ProxyRolloutEnabled = true
		c.ProxyAddr, c.AdminAddr = "127.0.0.1:0", "127.0.0.1:0"
		c.ProxyHeapPlaceholder, c.ProxyMaxOffheapBytes = 0, 0
		c.ProductName = cfg.ProductName
		p, e := proxy.New(c)
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { p.Close() })
		if e := s.CreateProxy(p.Model().AdminAddr); e != nil {
			t.Fatal(e)
		}
		cp := *c
		// 部署程序使用收到的原 token。新进程可能处于不同的网卡命名空间。
		cp.ProxyToken = p.Model().Token
		cp.AdminAddr, cp.ProxyAddr = p.Model().AdminAddr, p.Model().ProxyAddr
		return p, &cp
	}
	a, ac := makeProxy()
	z, zc := makeProxy()
	testClient := func(addr string, set bool) {
		t.Helper()
		c, e := redis.NewClientNoAuth(addr, 2*time.Second)
		if e != nil {
			t.Fatal(e)
		}
		defer c.Close()
		if set {
			if _, e = c.Do("SET", "rollout-key", "exists"); e != nil {
				t.Fatal(e)
			}
		}
		if v, e := c.Do("GET", "rollout-key"); e != nil || fmt.Sprint(v) != "exists" {
			t.Fatal(v, e)
		}
	}
	testClient(ac.ProxyAddr, true)
	ctx, cancel := stdcontext.WithTimeout(stdcontext.Background(), 40*time.Second)
	defer cancel()
	deploy := func(first *proxy.Proxy, c *proxy.Config, wrong bool) {
		t.Helper()
		p, e := s.rolloutPreview(ctx)
		if e != nil || p.Available != 2 {
			t.Fatal(p, e)
		}
		spec := ops.Spec{Kind: ops.Rollout, Targets: []string{first.Model().Token}, Digest: p.Digest, Plan: p.Plan}
		if wrong {
			spec.Targets = append(spec.Targets, a.Model().Token)
		}
		v := *p
		v.MinOnline = 2
		if v.accepts(spec) {
			t.Fatal("capacity ignored")
		}
		old := spec
		old.Plan = strings.Repeat("1", 64)
		if p.accepts(old) {
			t.Fatal("stale preview")
		}
		// 由测试充当外部部署器。只关闭测试自身的 Proxy，保持相同的回环端口。
		ready := make(chan bool, 1)
		done := make(chan ops.Result, 1)
		go func() {
			done <- s.runTask(ctx, spec, func(_ int, msg string) {
				if strings.Contains(msg, "核对新进程、") {
					ready <- true
				}
			})
		}()
		select {
		case <-ready:
		case v := <-done:
			t.Fatal("before installation", v)
		case <-ctx.Done():
			t.Fatal("timeout")
		}
		if interrupt {
			// 安装程序已返回，尚未核对新进程。收到取消时不得继续恢复流量。
			cancel()
			select {
			case r := <-done:
				if r.State != ops.Review {
					t.Fatal(r)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("rollout still executing")
			}
			testClient(zc.ProxyAddr, false)
			return
		}
		if e := first.Close(); e != nil {
			t.Fatal(e)
		}
		if wrong {
			next, e := proxy.New(c)
			if e != nil {
				t.Fatal(e)
			}
			t.Cleanup(func() { next.Close() })
		} else {
			testClient(zc.ProxyAddr, false)
			file := filepath.Join(dir, "proxy.toml")
			if e = os.WriteFile(file, []byte(c.String()), 0600); e != nil {
				t.Fatal(e)
			}
			cmd := exec.Command(bin, "-c", file, "--log-level=ERROR")
			cmd.Dir = dir
			cmd.Env = []string{"PATH=/usr/bin:/bin"}
			if e = cmd.Start(); e != nil {
				t.Fatal(e)
			}
			t.Cleanup(func() { cmd.Process.Signal(os.Interrupt); cmd.Wait() })
			waitMigrationCheck(t, func() bool {
				m, e := proxy.NewApiClient(c.AdminAddr).Model()
				return e == nil && m.Pid == cmd.Process.Pid
			})
		}
		if e := s.OnlineProxy(c.AdminAddr); e != nil {
			t.Fatal(e)
		}
		select {
		case result := <-done:
			if wrong && result.State != ops.Review || !wrong && result.State != ops.Succeeded {
				t.Fatal(result)
			}
		case <-ctx.Done():
			t.Fatal("completion timeout")
		}
		testClient(ac.ProxyAddr, false)
	}
	deploy(a, ac, false)
	if interrupt {
		steps, e := os.ReadFile(filepath.Join(dir, "steps"))
		if e != nil {
			t.Fatal(e)
		}
		token := a.Model().Token
		if string(steps) != fmt.Sprintf("prepare %s\nwithdraw %s\ninstall %s\n", token, token, token) {
			t.Fatal("unexpected recovery action", string(steps))
		}
		return
	}
	testRolloutFiles(t, dir, strings.Repeat("a", 64))
	deploy(z, zc, true)
	steps, _ := os.ReadFile(filepath.Join(dir, "steps"))
	expected := fmt.Sprintf("prepare %s\nwithdraw %s\ninstall %s\nrestore %s\nprepare %s\nprepare %s\nwithdraw %s\ninstall %s\n",
		a.Model().Token, a.Model().Token, a.Model().Token, a.Model().Token, z.Model().Token, a.Model().Token, z.Model().Token, z.Model().Token)
	if string(steps) != expected {
		t.Fatal(string(steps))
	}
}

func TestRolloutQuorumAtMinimum(t *testing.T) {
	node := rolloutNode{Token: "first", boot: "new", Status: "ready"}
	x := rolloutPlan{MinOnline: 2, Available: 2, Nodes: []rolloutNode{node, {Token: "second", Status: "ready"}, {Token: "third", Status: "offline"}}}
	if x.hasQuorum(node, beforeWithdraw, nil) || !x.hasQuorum(node, beforeRestore, nil) || !x.hasQuorum(node, afterRestore, nil) {
		t.Fatal("恰达下限时只能恢复，不能继续摘流")
	}
	done := []rolloutNode{{Token: "third", boot: "previous", Status: "ready"}}
	if !x.hasQuorum(node, beforeRestore, done) || x.hasQuorum(node, afterRestore, done) {
		t.Fatal("先恢复当前节点，再停止批次")
	}
	x.Nodes[0].boot = "changed"
	if x.hasQuorum(node, beforeRestore, nil) {
		t.Fatal("不能恢复未确认的进程")
	}
}
func TestRolloutRejectsPinnedProxyCollision(t *testing.T) {
	p := &models.Proxy{Token: "token", AdminAddr: "a", ProxyAddr: "b"}
	ctx := &context{proxy: map[string]*models.Proxy{"token": p}}
	next := *p
	next.TokenPinned = true
	if err := ctx.checkProxyIdentity(&next); err != nil {
		t.Fatal(err)
	}
	next.Token = "other"
	if ctx.checkProxyIdentity(&next) == nil {
		t.Fatal("同一入口重复计数")
	}
	next.Token = p.Token
	next.AdminAddr = "other"
	if ctx.checkProxyIdentity(&next) == nil {
		t.Fatal("复用其他实例的身份")
	}
}

func TestRolloutDrainedProof(t *testing.T) {
	now := time.Now()
	orig := rolloutNode{Token: "entry", boot: "original", Status: "draining", drainProof: "operation", expires: now.Unix() + 60}
	if !orig.holdsDrain(orig, now) {
		t.Fatal("missing valid proof")
	}
	for _, mutate := range []func(*rolloutNode){
		func(n *rolloutNode) { n.boot = "next" },
		func(n *rolloutNode) { n.drainProof = "other" },
		func(n *rolloutNode) { n.drainProof = "" },
		func(n *rolloutNode) { n.expires = now.Unix() },
		func(n *rolloutNode) { n.Clients++ },
		func(n *rolloutNode) { n.InFlight++ },
		func(n *rolloutNode) { n.PendingBytes++ },
		func(n *rolloutNode) { n.ReplyBytes++ },
		func(n *rolloutNode) { n.Blocked++ },
		func(n *rolloutNode) { n.Dedicated++ },
		func(n *rolloutNode) { n.Waiting++ },
		func(n *rolloutNode) { n.Status = "ready" },
	} {
		changed := orig
		mutate(&changed)
		if changed.holdsDrain(orig, now) {
			t.Fatal("accepted stale, changed or busy proxy", changed)
		}
	}
}

func TestRolloutFenceBeforeHook(t *testing.T) {
	for _, phase := range []string{"withdraw", "install", "restore"} {
		for _, why := range []string{"cancel", "lost", "mismatch", "deadline", "manifest", "missing"} {
			name := why
			if phase != "install" {
				name = phase + "-" + why
			}
			t.Run(name, func(t *testing.T) {
				cfg := *config
				dir := t.TempDir()
				cfg.ProxyRolloutFile = testRolloutFiles(t, dir, strings.Repeat("a", 64))
				cfg.TasksEnabled = true
				cfg.TasksDirectory = t.TempDir()
				cfg.ConsoleGatewayKeyFile = filepath.Join(dir, "gateway.key")
				if err := consoleauth.NewKey().Save(cfg.ConsoleGatewayKeyFile); err != nil {
					t.Fatal(err)
				}
				s := openTopomWithConfig(t, &cfg)
				defer s.Close()
				manifest, err := loadRollout(cfg.ProxyRolloutFile)
				if err != nil {
					t.Fatal(err)
				}
				timeout := 10 * time.Second
				if why == "deadline" {
					timeout = 400 * time.Millisecond
				}
				ctx, cancel := stdcontext.WithTimeout(t.Context(), timeout)
				defer cancel()
				checks := 0
				check := func(run stdcontext.Context) bool {
					checks++
					if why == "lost" {
						s.BeginShutdown()
					}
					if why == "cancel" {
						cancel()
					}
					if why == "deadline" {
						<-run.Done()
					}
					if why == "manifest" {
						if err := os.WriteFile(manifest.Hook, []byte("#!/bin/sh\necho changed >> steps\n"), 0700); err != nil {
							t.Fatal(err)
						}
					}
					return why != "mismatch"
				}
				want := 1
				if why == "missing" {
					check = nil
					want = 0
				}
				err = s.rolloutHookChecked(ctx, manifest, phase, "token", "boot", check)
				if checks != want || err == nil {
					t.Fatal("final check", checks, err)
				}
				if _, err := os.Stat(filepath.Join(dir, "steps")); !os.IsNotExist(err) {
					t.Fatal(phase, "called after fence", err)
				}
			})
		}
	}
}

// 完整容量检查允许并发读多台 Proxy。故意让目标在这一轮刚答完后改变，
// 只允许在外部动作前再核对一次当前目标。旧版必须携原凭据，新版只读。
func TestRolloutLastProbe(t *testing.T) {
	cfg := *config
	dir := t.TempDir()
	digest := strings.Repeat("a", 64)
	cfg.ProxyRolloutFile = testRolloutFiles(t, dir, digest)
	cfg.TasksEnabled = true
	cfg.TasksDirectory = t.TempDir()
	cfg.ConsoleGatewayKeyFile = filepath.Join(dir, "gateway.key")
	if err := consoleauth.NewKey().Save(cfg.ConsoleGatewayKeyFile); err != nil {
		t.Fatal(err)
	}
	s := openTopomWithConfig(t, &cfg)
	defer s.Close()
	contextCreateGroup(t, s, &models.Group{Id: 1, Servers: []*models.GroupServer{{Addr: "127.0.0.1:9101"}}})
	slots := make([]*models.SlotMapping, models.MaxSlotNum)
	for i := range slots {
		slots[i] = &models.SlotMapping{Id: i, GroupId: 1}
	}
	if err := s.storeUpdateSlotMappings(slots); err != nil {
		t.Fatal(err)
	}
	var target atomic.Value
	var peer atomic.Pointer[proxy.RolloutStatus]
	token := strings.Repeat("1", 32)
	other := strings.Repeat("2", 32)
	for i, id := range []string{token, other} {
		endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if id == token {
				target.Load().(http.HandlerFunc)(w, r)
				return
			}
			if r.Method != http.MethodGet {
				t.Error("unexpected change on peer")
			}
			json.NewEncoder(w).Encode(peer.Load())
		}))
		defer endpoint.Close()
		contextCreateProxy(t, s, &models.Proxy{Token: id, Id: i + 1, AdminAddr: endpoint.Listener.Addr().String(), ProxyAddr: fmt.Sprintf("127.0.0.1:%d", 9201+i), StartTime: "started"})
	}
	snap, err := s.readTopoSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	plan := &rolloutPlan{shape: rolloutShape(snap)}
	plan.manifest, err = loadRollout(cfg.ProxyRolloutFile)
	if err != nil || plan.shape == "" {
		t.Fatal("invalid initial topology", err)
	}
	status := func(id string) proxy.RolloutStatus {
		slots, err := snap.newContext().toSlotSliceWithin(t.Context(), snap.slots, snap.proxy[id])
		if err != nil {
			t.Fatal(err)
		}
		v := proxy.RolloutStatus{Token: id, Start: "started", Boot: id, Ready: true, Artifact: digest, Routes: proxy.RouteDigest(slots, false), ACLRevision: snap.acl.Revision, ACLEnabled: snap.acl.Enabled}
		if got := rolloutStatus(t.Context(), snap, snap.proxy[id], &v); got != "ready" {
			t.Fatal("invalid initial status", got)
		}
		return v
	}
	second := status(other)
	peer.Store(&second)
	d := &proxy.Drain{Boot: token, Lease: strings.Repeat("x", 24)}
	initial := status(token)
	steps := filepath.Join(dir, "steps")
	expected := ""
	for _, tc := range []struct {
		name, phase string
		pass        bool
	}{
		{"legacy", "install", true}, {"legacy-conflict", "install", false}, {"legacy-expired", "install", false},
		{"modern", "install", true}, {"released", "install", false}, {"changed-proof", "install", false},
		{"restarted", "install", false}, {"busy", "install", false},
		{"withdraw", "withdraw", true}, {"withdraw-restarted", "withdraw", false},
		{"restore", "restore", true}, {"restore-restarted", "restore", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := initial
			previous := rolloutNode{Token: v.Token, Artifact: digest, start: v.Start, boot: v.Boot}
			legacy := strings.HasPrefix(tc.name, "legacy")
			if tc.phase == "install" {
				v.Draining = true
				v.Expires = time.Now().Add(time.Minute).Unix()
				if !legacy {
					v.DrainProof = d.Proof()
				}
				previous.expires, previous.drainProof = v.Expires, v.DrainProof
			}
			var calls atomic.Int32
			target.Store(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := calls.Add(1)
				last := v
				if n == 2 && legacy {
					var got proxy.Drain
					if r.Method != "PUT" || json.NewDecoder(r.Body).Decode(&got) != nil || got != *d {
						t.Error("legacy recheck did not use original drain")
					}
				} else if r.Method != "GET" {
					t.Error("unexpected drain update")
				}
				if n == 2 {
					switch tc.name {
					case "legacy-conflict":
						http.Error(w, "busy", http.StatusConflict)
						return
					case "legacy-expired":
						last.Expires = time.Now().Unix() - 1
					case "released":
						last.Draining = false
						last.DrainProof = ""
					case "changed-proof":
						last.DrainProof = ""
					case "busy":
						last.ReplyBytes = 1
					case "restarted", "withdraw-restarted", "restore-restarted":
						last.Boot = "other-boot"
					}
				}
				json.NewEncoder(w).Encode(last)
			}))
			stage := map[string]rolloutStage{"withdraw": beforeWithdraw, "install": afterDrain, "restore": beforeRestore}[tc.phase]
			err := s.rolloutChange(t.Context(), plan, previous, stage, d, nil)
			if (err == nil) != tc.pass || calls.Load() != 2 {
				t.Errorf("last probe: calls=%d, err=%v", calls.Load(), err)
			}
			if tc.pass {
				expected += tc.phase + " " + token + "\n"
			}
			b, err := os.ReadFile(steps)
			if err != nil && !(os.IsNotExist(err) && expected == "") || string(b) != expected {
				t.Fatal("wrong deployment steps", string(b), err)
			}
		})
	}
}
