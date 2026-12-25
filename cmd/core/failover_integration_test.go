//go:build unix

package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/internal/testtls"
	"github.com/realli07kkk/kibikv/pkg/failover"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/utils/redis"
	"github.com/realli07kkk/kibikv/pkg/utils/tlsconfig"
	goredis "github.com/redis/go-redis/v9"
)

type labServer struct {
	models.Resource
	cmd    *exec.Cmd
	guard  failover.LocalGuard
	closed string
}

func (s *labServer) start() error {
	if _, err := os.Stat(s.closed); !os.IsNotExist(err) {
		return failover.ErrDenied
	}
	return s.cmd.Start()
}

func startGuarded(t *testing.T, name, id, upstream string) *labServer {
	t.Helper()
	return startGuardedWithUser(t, name, id, upstream, "")
}
func startGuardedWithUser(t *testing.T, name, id, upstream, user string) *labServer {
	t.Helper()
	bin := os.Getenv("KIBIKV_TEST_KIBIKV_SERVER")
	if bin == "" {
		t.Skip("requires KIBIKV_TEST_KIBIKV_SERVER")
	}
	// macOS 默认测试目录长度可能超过 Unix 套接字上限。
	dir, err := os.MkdirTemp("/tmp", "kibi-guard-")
	mustNode(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	addr := loopback(t)
	_, port, _ := net.SplitHostPort(addr)
	s := &labServer{Resource: models.Resource{Kind: "server", ID: id, Address: addr}, guard: failover.LocalGuard{Socket: filepath.Join(dir, "local.sock"), Grant: filepath.Join(dir, "permit"), Password: "isolated-grant"}, closed: filepath.Join(dir, "restart.disabled")}
	cfg := fmt.Sprintf(`bind 127.0.0.1
port %s
save ""
appendonly no
codis-enabled yes
unixsocket %s
unixsocketperm 700
kibikv-control-grant %s
user default on >backend-%s ~* &* +@all
user kibikv-fence on >%s ~* +ping +replicaof +slaveof +client|id +client|setname +multi +exec +set +info
repl-diskless-sync-delay 0
repl-timeout 4
repl-ping-replica-period 1
loglevel warning
`, port, s.guard.Socket, s.guard.Grant, name, s.guard.Password)
	if user != "" {
		cfg += "user " + user + "\n"
	}
	if upstream != "" {
		cfg += fmt.Sprintf("primaryauth backend-%s\nreplicaof %s\n", name, strings.Replace(upstream, ":", " ", 1))
	}
	file := filepath.Join(dir, "server.conf")
	mustNode(t, os.WriteFile(file, []byte(cfg), 0600))
	s.cmd = exec.Command(bin, file)
	s.cmd.Dir = dir
	s.cmd.Stdout, s.cmd.Stderr = os.Stderr, os.Stderr
	mustNode(t, s.start())
	t.Cleanup(func() { s.cmd.Process.Kill(); s.cmd.Wait() })
	for until := time.Now().Add(7 * time.Second); time.Now().Before(until); time.Sleep(40 * time.Millisecond) {
		c, err := redis.NewClient(addr, "backend-"+name, time.Second)
		if err != nil {
			continue
		}
		info, err := c.Info()
		c.Close()
		mustNode(t, err)
		if info["kibikv_control_protocol"] != "1" {
			t.Fatal("Server binary lacks management guard")
		}
		if upstream != "" && info["master_link_status"] != "up" {
			continue
		}
		s.BootID = info["run_id"]
		return s
	}
	t.Fatalf("protected %s not ready", id)
	return nil
}

// 本地演练只持有本测试创建的进程句柄。不能通过清单指定 PID、命令、文件或宿主机。
type labHost struct {
	dropCommand bool
	old, next   *labServer
	calls       atomic.Int32
	isolated    atomic.Bool
	result      chan error
	lost        atomic.Bool
	deny        atomic.Bool
	quarantine  *exec.Cmd
}

func (h *labHost) Admit(p models.ControlPlan, r []models.Resource) error {
	if len(r) < 3 || p.Failover.Fence != models.ExternalFence || h.old == h.next {
		return failover.ErrDenied
	}
	return nil
}
func (h *labHost) Check(ctx context.Context, t models.Term, f *models.Failover) error {
	if h.deny.Load() || f.Source.BootID != h.old.BootID || f.Source.Address != h.old.Address || f.Candidate.BootID != h.next.BootID || f.Candidate.Address != h.next.Address {
		return failover.ErrDenied
	}
	return ctx.Err()
}
func (h *labHost) Fence(ctx context.Context, p failover.Proof) error {
	if p.Boot != h.old.BootID || ctx.Err() != nil {
		return failover.ErrDenied
	}
	if err := os.WriteFile(h.old.closed, []byte(p.Operation), 0600); err != nil {
		return err
	}
	if err := h.old.cmd.Process.Kill(); err != nil {
		return err
	}
	_ = h.old.cmd.Wait()
	h.isolated.Store(true)
	return h.Held(ctx, p)
}
func (h *labHost) Held(ctx context.Context, p failover.Proof) error {
	b, err := os.ReadFile(h.old.closed)
	if h.lost.Load() || err != nil || string(b) != p.Operation || !h.isolated.Load() || h.old.start() != failover.ErrDenied {
		return failover.ErrDenied
	}
	return ctx.Err()
}
func (h *labHost) Promote(ctx context.Context, t models.Term, f *models.Failover, valid func() error) error {
	h.calls.Add(1)
	if h.dropCommand {
		return context.DeadlineExceeded
	}
	err := h.next.guard.Promote(ctx, t, f, valid)
	h.result <- err
	// 实际已送达，向控制器模拟回执丢失。
	return context.DeadlineExceeded
}
func (h *labHost) Recover(ctx context.Context, p failover.Proof, state string) error {
	if state == failover.Quarantine {
		if h.quarantine != nil {
			return failover.ErrDenied
		}
		ip, port, _ := net.SplitHostPort(h.next.Address)
		// 仅启动本测试独占目录中的副本，TCP 端口关闭，管理面使用私有套接字。
		cmd := exec.Command(h.old.cmd.Path, h.old.cmd.Args[1], "--port", "0", "--replicaof", ip, port, "--primaryauth", "backend-"+p.Name, "--replica-read-only", "yes")
		cmd.Dir = h.old.cmd.Dir
		cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
		if err := cmd.Start(); err != nil {
			return err
		}
		h.quarantine = cmd
		return nil
	}
	if h.quarantine == nil {
		return failover.ErrDenied
	}
	local := goredis.NewClient(&goredis.Options{Network: "unix", Addr: h.old.guard.Socket, Password: "backend-" + p.Name, Protocol: 2, DisableIdentity: true, MaxRetries: -1, DialerRetries: 1})
	defer local.Close()
	_, port, _ := net.SplitHostPort(h.next.Address)
	for ; ctx.Err() == nil; time.Sleep(50 * time.Millisecond) {
		info, err := local.Info(ctx).Result()
		if err != nil || !strings.Contains(info, "master_link_status:up") || !strings.Contains(info, "master_port:"+port+"\r\n") || strings.Contains(info, h.old.BootID) || !strings.Contains(info, "master_sync_in_progress:0") {
			continue
		}
		if value, err := local.Get(ctx, "after").Result(); err != nil || value != "writable" {
			continue
		}
		if err := local.Set(ctx, "denied", "x", 0).Err(); err == nil || !strings.Contains(err.Error(), "READONLY") {
			return failover.ErrDenied
		}
		if conn, err := net.DialTimeout("tcp", h.old.Address, 100*time.Millisecond); err == nil {
			conn.Close()
			return failover.ErrDenied
		}
		return nil
	}
	return ctx.Err()
}

func TestFailoverIsolation(t *testing.T)      { runIsolation(t, "restore") }
func TestFailoverNewTerm(t *testing.T)        { runIsolation(t, "takeover") }
func TestFailoverProofLost(t *testing.T)      { runIsolation(t, "proof_lost") }
func TestFailoverUnknownReplica(t *testing.T) { runIsolation(t, "unknown_replica") }
func runIsolation(t *testing.T, scenario string) {
	takeover := scenario == "takeover"
	h := &labHost{result: make(chan error, 2), dropCommand: scenario == "unknown_replica"}
	h.deny.Store(takeover)
	var p *proxy.Proxy
	f := newHA(t, 1, func(f *haFixture, s *clusterSpec) {
		s.HA.FailoverPolicy = models.FailoverPolicy{Mode: models.FailoverAuto, Fence: models.ExternalFence, Interval: "1s", Probe: "300ms", Drain: "1s", MaxDown: "60s"}
		if takeover {
			s.HA.Interval = "5s"
		}
		h.old = startGuarded(t, s.Name, "old", "")
		h.next = startGuarded(t, s.Name, "new", h.old.Address)
		authority := &failover.Authority{Reader: f.client, Host: h, Dir: t.TempDir()}
		serverPair, clientPair := testtls.New(t), testtls.New(t)
		tlsServer, _, err := (tlsconfig.Files{CertFile: serverPair.Cert, KeyFile: serverPair.Key, ClientCAFile: clientPair.CA}).Server()
		mustNode(t, err)
		tlsClient, err := tlsconfig.ProxyClient(serverPair.CA, clientPair.Cert, clientPair.Key)
		mustNode(t, err)
		handler := failover.AuthorityHandler(s.ClusterIdentity, sha256.Sum256(tlsClient.Certificates[0].Certificate[0]), authority)
		srv := httptest.NewUnstartedServer(handler)
		srv.TLS = tlsServer
		srv.StartTLS()
		t.Cleanup(srv.Close)
		f.manifest.platform, err = failover.NewRemote(srv.URL, s.ClusterIdentity, tlsClient)
		mustNode(t, err)
		cfg := proxy.NewDefaultConfig()
		cfg.ProductName, cfg.ProductAuth = s.Name, "backend-"+s.Name
		cfg.AdminAddr, cfg.ProxyAddr = "127.0.0.1:0", "127.0.0.1:0"
		cfg.ProxyHeapPlaceholder, cfg.ProxyMaxOffheapBytes = 0, 0
		p, err = proxy.New(cfg, proxy.WithControl(s.ClusterIdentity, f.manifest.Nodes["a"], f.root.ForCluster(s.ID, s.Generation).Derive("proxy-control"), f.client))
		mustNode(t, err)
		t.Cleanup(func() { p.Close() })
		m := *p.Model()
		s.Resources = []models.Resource{h.old.Resource, h.next.Resource, {Kind: "proxy", ID: "edge", Address: m.AdminAddr, Aliases: []string{m.ProxyAddr}, Token: m.Token, BootID: m.StartTime}}
		st := models.NewStore(f.client, s.Name)
		m.ReinitRequired, m.StopDigest = true, ""
		mustNode(t, st.UpdateGroup(&models.Group{Id: 1, Servers: []*models.GroupServer{{Addr: h.old.Address}, {Addr: h.next.Address}}}))
		slots := make([]*models.SlotMapping, models.MaxSlotNum)
		for i := range slots {
			slots[i] = &models.SlotMapping{Id: i, GroupId: 1}
		}
		mustNode(t, st.UpdateSlotMappings(slots))
		mustNode(t, st.UpdateProxy(&m))
	})
	s := f.manifest.Clusters[0]
	untrusted := f.manifest
	untrusted.platform = nil
	bad, err := newCoreNode(untrusted, f.a)
	mustNode(t, err)
	err = bad.startAll()
	bad.close()
	if err == nil || !strings.Contains(fmt.Sprint(bad.clusters[s.Name].err), "independently admitted") {
		t.Fatal("auto accepted without independent platform", err)
	}
	n, err := newCoreNode(f.manifest, f.a)
	mustNode(t, err)
	defer n.close()
	mustNode(t, n.startAll())
	srv := &http.Server{Handler: n}
	go srv.Serve(n.listener)
	defer srv.Close()
	term := f.ready(t, 0, 0)
	user, err := redis.NewClient(p.Model().ProxyAddr, "", 2*time.Second)
	mustNode(t, err)
	defer user.Close()
	bypass, err := redis.NewClient(h.old.Address, "backend-"+s.Name, time.Second)
	mustNode(t, err)
	defer bypass.Close()
	_, err = user.Do("SET", "before", "replicated")
	mustNode(t, err)
	replica, err := redis.NewClient(h.next.Address, "backend-"+s.Name, time.Second)
	mustNode(t, err)
	defer replica.Close()
	for _, cmd := range []string{"REPLICAOF", "SLAVEOF"} {
		if _, err := replica.Do(cmd, "NO", "ONE"); err == nil {
			t.Fatal("legacy promotion accepted")
		}
	}
	for until := time.Now().Add(3 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		v, err := replica.Do("GET", "before")
		if err == nil && v == "replicated" {
			break
		}
		if time.Now().After(until) {
			t.Fatalf("missing replicated write %v %v", v, err)
		}
	}
	mustNode(t, h.old.cmd.Process.Signal(syscall.SIGSTOP))
	last := ""
	var sent, retired bool
	var blockedAt time.Time
	for until := time.Now().Add(70 * time.Second); time.Now().Before(until); time.Sleep(120 * time.Millisecond) {
		select {
		case err := <-h.result:
			mustNode(t, err)
			sent = true
		default:
		}
		current := n.clusters[s.Name].election.current.Load()
		if current == nil {
			continue
		}
		status := current.ha.Status()
		if status == nil {
			continue
		}
		desc := fmt.Sprint(current.view.Load().Term.Phase, " ", current.blocker.Load(), " ", status.Phase, " ", status.Blocked, " ", status.Decisions)
		if last != desc {
			last = desc
			t.Log(desc)
		}
		if takeover && h.deny.Load() && len(status.Decisions) > 0 && status.Decisions[0].Reason == "fence_unavailable" {
			if h.calls.Load() != 0 || h.isolated.Load() || p.Slots()[0].Locked {
				t.Fatal("no platform proof, yet action executed")
			}
			mustNode(t, h.old.cmd.Process.Signal(syscall.SIGCONT))
			bypass, err := redis.NewClient(h.old.Address, "backend-"+s.Name, time.Second)
			mustNode(t, err)
			_, err = bypass.Do("SET", "direct", "still writable")
			bypass.Close()
			mustNode(t, err)
			mustNode(t, h.old.cmd.Process.Signal(syscall.SIGSTOP))
			h.deny.Store(false)
		}
		if scenario == "proof_lost" && status.Phase == models.OldPrimaryFenced && blockedAt.IsZero() {
			h.lost.Store(true)
		}
		if scenario == "proof_lost" && status.Blocked == "fenced_but_not_promoted" || scenario == "unknown_replica" && status.Blocked == "submission_unknown" {
			if blockedAt.IsZero() {
				blockedAt = status.Sampled
				h.lost.Store(false)
			}
			if status.Sampled.Sub(blockedAt) < 2*time.Second {
				continue
			}
			info, err := replica.Info()
			mustNode(t, err)
			expected := int32(0)
			if h.dropCommand {
				expected = 1
			}
			if info["role"] == "master" || !h.isolated.Load() || !p.Slots()[0].Locked || h.calls.Load() != expected {
				t.Fatal("reopened, retried or changed candidate", status)
			}
			if _, err = bypass.Do("SET", "bypass", "bad"); err == nil {
				t.Fatal("old connection could still write")
			}
			return
		}
		if takeover && sent && !retired && status.Phase == models.PromotionPossiblySubmitted {
			current.cancel(errors.New("simulated owner loss after submission"))
			retired = true
		}
		if status.Phase == models.Completed && current.ready() {
			if scenario == "proof_lost" || scenario == "unknown_replica" {
				t.Fatal("unexpected completion", scenario)
			}
			if !sent || !h.isolated.Load() || h.calls.Load() != 1 || !errors.Is(h.old.start(), failover.ErrDenied) {
				t.Fatal("isolation or exactly-once submission missing")
			}
			after := f.ready(t, 0, 0)
			if !takeover && after.Epoch != term.Epoch || takeover && (!retired || after.Epoch <= term.Epoch) {
				t.Fatal("unexpected term change")
			}
			snap, err := f.elections[0].Snapshot(t.Context(), after, 0)
			mustNode(t, err)
			op, err := snap.Failover()
			mustNode(t, err)
			if op == nil || op.Phase != models.Completed || len(op.Times) != 8 || op.FenceGeneration != map[bool]int64{true: 2, false: 1}[takeover] {
				t.Fatalf("incomplete proof %+v", op)
			}
			for _, m := range p.Slots() {
				if m.Locked || m.BackendAddr != h.next.Address {
					t.Fatal("stale route")
				}
			}
			v, err := user.Do("GET", "before")
			mustNode(t, err)
			if v != "replicated" {
				t.Fatal("wrong route")
			}
			_, err = user.Do("SET", "after", "writable")
			mustNode(t, err)
			if _, err = bypass.Do("SET", "bypass", "bad"); err == nil {
				t.Fatal("old connection could still write")
			}
			if conn, err := net.DialTimeout("tcp", h.old.Address, time.Second); err == nil {
				conn.Close()
				t.Fatal("old writer reachable")
			}
			if takeover {
				h.lost.Store(true)
				for until := time.Now().Add(8 * time.Second); time.Now().Before(until); time.Sleep(50 * time.Millisecond) {
					if !current.ready() && p.Slots()[0].Locked && current.blocker.Load() == "old_writer_unknown" {
						v, err := f.elections[0].Observe(t.Context())
						mustNode(t, err)
						snap, err := f.elections[0].Snapshot(t.Context(), v.Term, 0)
						mustNode(t, err)
						held, err := snap.Failover()
						mustNode(t, err)
						if held == nil || held.Hold != "old_writer_unknown" || held.Revision <= op.Revision {
							t.Fatal("missing durable freeze")
						}
						return
					}
				}
				t.Fatal("lost isolation did not freeze routes", current.blocker.Load())
			}
			platform := f.manifest.platform
			proof, err := platform.Query(t.Context(), after, op)
			mustNode(t, err)
			restore, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			defer func() {
				if h.quarantine != nil {
					h.quarantine.Process.Kill()
					h.quarantine.Wait()
				}
			}()
			for _, state := range []string{failover.Quarantine, failover.ReplicaVerified, failover.Released} {
				proof, err = platform.Restore(restore, after, op, proof, state)
				mustNode(t, err)
			}
			for ; restore.Err() == nil; time.Sleep(70 * time.Millisecond) {
				g, err := models.NewStore(f.client, s.Name).LoadGroup(1, true)
				mustNode(t, err)
				if g.Failover == nil && current.view.Load().Term.Phase == models.RecoveryOnly {
					return
				}
			}
			t.Fatal("restore did not archive operation")
		}
	}
	t.Fatal("failover stalled", last)
}

func TestFailoverServerGuard(t *testing.T) {
	s := startGuarded(t, "guard", "source", "")
	db, err := redis.NewClient(s.Address, "backend-guard", time.Second)
	mustNode(t, err)
	defer db.Close()
	for _, args := range [][]any{
		{"SLAVEOF", "NO", "ONE"}, {"REPLICAOF", "127.0.0.1", 6380}, {"FAILOVER"}, {"CONFIG", "SET", "replica-read-only", "no"},
		{"SLOTSDEL", 0}, {"SLOTSMGRTTAGONE", "127.0.0.1", 6380, 200, "k"}, {"SLOTSRESTORE", "k", 0, "v"},
		{"SLOTSRESTORE-ASYNC-ACK", 0, "ok"}, {"SLOTSMGRT-EXEC-WRAPPER", "k", "SET", "k", "v"}, {"PSYNC", "?", -1, "FAILOVER"},
	} {
		_, err := db.Do(args[0].(string), args[1:]...)
		if err == nil || !strings.Contains(err.Error(), "managed control required") {
			t.Fatalf("unprotected %s: %v", args[0], err)
		}
	}
	c := goredis.NewClient(&goredis.Options{Network: "unix", Addr: s.guard.Socket, Username: "kibikv-fence", Password: s.guard.Password, Protocol: 2, DisableIdentity: true, MaxRetries: -1})
	defer c.Close()
	conn := c.Conn()
	defer conn.Close()
	for _, args := range [][]any{{"MULTI"}, {"SET", "must-not-exist", "x"}, {"REPLICAOF", "NO", "ONE"}} {
		mustNode(t, conn.Do(t.Context(), args...).Err())
	}
	if err := conn.Do(t.Context(), "EXEC").Err(); err == nil || !strings.Contains(err.Error(), "EXECABORT") {
		t.Fatal("transaction executed", err)
	}
	v, err := db.Do("EXISTS", "must-not-exist")
	mustNode(t, err)
	if v != int64(0) {
		t.Fatal("partial transaction", v)
	}
	mustNode(t, os.WriteFile(s.guard.Grant, []byte("invalid\n"), 0600))
	if err := conn.Do(t.Context(), "REPLICAOF", "NO", "ONE").Err(); err == nil || !strings.Contains(err.Error(), "missing or stale") {
		t.Fatal("missing grant accepted", err)
	}
}

func TestFailoverObserveNeverPromotes(t *testing.T) {
	var old, next *labServer
	f := newHA(t, 2, func(f *haFixture, s *clusterSpec) {
		if s.Name != "cluster0" {
			return
		}
		s.HA.FailoverPolicy = models.FailoverPolicy{Mode: models.FailoverObserve, Interval: "1s", Probe: "250ms", MaxDown: "15s"}
		old = startGuarded(t, s.Name, "old", "")
		next = startGuarded(t, s.Name, "new", old.Address)
		s.Resources = []models.Resource{old.Resource, next.Resource}
		mustNode(t, models.NewStore(f.client, s.Name).UpdateGroup(&models.Group{Id: 1, Servers: []*models.GroupServer{{Addr: old.Address}, {Addr: next.Address}}}))
	})
	n, err := newCoreNode(f.manifest, f.a)
	mustNode(t, err)
	defer n.close()
	mustNode(t, n.startAll())
	srv := &http.Server{Handler: n}
	go srv.Serve(n.listener)
	defer srv.Close()
	term := f.ready(t, 0, 0)
	other := f.ready(t, 1, 0)
	mustNode(t, old.cmd.Process.Signal(syscall.SIGSTOP))
	var samples int
	var last time.Time
	for until := time.Now().Add(18 * time.Second); time.Now().Before(until); time.Sleep(80 * time.Millisecond) {
		cur := n.clusters[term.Name].election.current.Load()
		if cur == nil {
			continue
		}
		status := cur.ha.Status()
		if status == nil || len(status.Decisions) != 1 || status.Decisions[0].Candidate != next.Address || !status.Sampled.After(last) {
			continue
		}
		last = status.Sampled
		samples++
		if samples == 2 {
			break
		}
	}
	if samples < 2 || f.ready(t, 1, 0) != other {
		t.Fatal("missing candidate or unrelated cluster disrupted", samples)
	}
	v, err := f.elections[0].Observe(t.Context())
	mustNode(t, err)
	snap, err := f.elections[0].Snapshot(t.Context(), v.Term, 0)
	mustNode(t, err)
	op, err := snap.Failover()
	mustNode(t, err)
	c, err := redis.NewClient(next.Address, "backend-"+term.Name, time.Second)
	mustNode(t, err)
	defer c.Close()
	info, err := c.Info()
	mustNode(t, err)
	if op != nil || info["role"] == "master" || v.Term.Phase != models.RecoveryOnly || v.Term.Epoch != term.Epoch {
		t.Fatal("observe changed role or submitted action")
	}
	mustNode(t, old.cmd.Process.Signal(syscall.SIGCONT))
	if f.ready(t, 0, 0).Epoch != term.Epoch {
		t.Fatal("lost management term")
	}
}
