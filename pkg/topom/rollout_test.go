package topom

import (
	stdcontext "context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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
