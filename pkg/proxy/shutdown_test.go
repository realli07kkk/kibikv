package proxy

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestProxyShutdownIdleSessions(t *testing.T) {
	cfg := newProxyConfig()
	cfg.ProxyAddr = "127.0.0.1:0"
	p, addr := openStartedProxy(t, cfg)
	defer p.Close()
	client := dialProxy(t, addr)
	defer client.Close()
	if resp := proxyCall(t, client, "SELECT", "0"); resp.IsError() {
		t.Fatal(resp)
	}
	if p.router.sessions.registry.count() != 1 {
		t.Fatal("client missing before close")
	}
	mustNoError(t, p.Close())
	if pending := p.router.sessions.registry.count(); pending != 0 {
		t.Fatalf("shutdown returned with %d live sessions", pending)
	}
	client.Sock.SetReadDeadline(time.Now().Add(time.Second))
	var b [1]byte
	if _, err := client.Sock.Read(b[:]); err == nil {
		t.Fatal("client still open")
	} else if e, ok := err.(net.Error); ok && e.Timeout() {
		t.Fatal("idle socket was not closed")
	}
}

func TestProxyShutdownAdmission(t *testing.T) {
	cfg := newProxyConfig()
	cfg.ProxyRolloutEnabled = true
	cfg.ProxyAddr = "127.0.0.1:0"
	p, addr := openStartedProxy(t, cfg)
	c := dialProxy(t, addr)
	defer c.Close()
	if proxyCall(t, c, "SELECT", "0").IsError() {
		t.Fatal("not serving")
	}
	paused, resume := make(chan struct{}), make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(resume) }) }
	defer release()
	var phases []string
	p.shutdownStep = func(step string) {
		phases = append(phases, step)
		if step == "admission_closed" {
			close(paused)
			<-resume
		}
	}
	var closers sync.WaitGroup
	closers.Go(func() { p.Close() })
	select {
	case <-paused:
	case <-time.After(3 * time.Second):
		t.Fatal("failed to stop admission")
	}
	for range 4 {
		closers.Go(func() { p.Close() })
	}
	api := NewApiClient(p.Model().AdminAddr)
	api.SetXAuth(cfg.ProductName, cfg.ProductAuth, p.Model().Token)
	if _, err := api.Rollout(nil); err == nil {
		t.Fatal("published a ready rollout during shutdown")
	}
	if p.Start() != ErrClosedProxy {
		t.Fatal("restart during close")
	}
	late := dialProxy(t, addr)
	defer late.Close()
	late.Sock.SetDeadline(time.Now().Add(time.Second))
	late.Sock.Write([]byte("*1\r\n$4\r\nPING\r\n"))
	var data [1]byte
	if n, err := late.Sock.Read(data[:]); n != 0 || err == nil {
		t.Fatal("new session was served")
	}
	release()
	closers.Wait()
	if !slices.Equal(phases, []string{"admission_closed", "listeners_closed", "sessions_closed", "resources_closed"}) {
		t.Fatal("invalid shutdown phase order", phases)
	}
	if p.confirmDrained(time.Now().Add(-time.Second)) {
		t.Fatal("late confirmation accepted")
	}
	if p.router.sessions.registry.count() != 0 || p.router.remainingWork() != (RemainingWork{}) {
		t.Fatal("resources not released")
	}
}

func TestRolloutLeaseOwnership(t *testing.T) {
	cfg := newProxyConfig()
	cfg.ProxyRolloutEnabled = true
	p, _ := openStartedProxy(t, cfg)
	defer p.Close()
	now := time.Now()
	change := Drain{Boot: p.router.sessions.boot, Lease: rand.Text()}
	first, err := p.drain(&change, now)
	mustNoError(t, err)
	if first.DrainProof != change.Proof() || len(first.DrainProof) != 64 || strings.Contains(first.DrainProof, change.Lease) {
		t.Fatal("incorrect proof")
	}
	next, err := p.drain(&change, now.Add(time.Second))
	mustNoError(t, err)
	if first.DrainProof != next.DrainProof || first.Expires >= next.Expires {
		t.Fatal("lost renewal")
	}
	later := now.Add(4 * time.Minute)
	if _, err = p.drain(&change, later); err == nil {
		t.Fatal("expired lease was reused")
	}
	other := Drain{Boot: change.Boot, Lease: rand.Text()}
	newRow, err := p.drain(&other, later)
	mustNoError(t, err)
	if newRow.DrainProof == first.DrainProof {
		t.Fatal("different operations shared proof")
	}
	change.Release = true
	if _, err = p.drain(&change, later); err == nil {
		t.Fatal("old operation released another drain")
	}
	other.Release = true
	for range 2 {
		v, err := p.drain(&other, later)
		if err != nil || v.Draining || v.DrainProof != "" {
			t.Fatal("release", v, err)
		}
	}
	other.Release = false
	if _, err = p.drain(&other, later); err == nil {
		t.Fatal("released lease reopened")
	}
	change.Release = false
	if _, err = p.drain(&change, later); err == nil {
		t.Fatal("an expired lease reappeared after another ended")
	}
}

func TestProxyShutdownDeadline(t *testing.T) {
	for _, tc := range []string{"admission_closed", "listeners_closed", "outstanding", "sessions_closed"} {
		t.Run(tc, func(t *testing.T) {
			var sent atomic.Int32
			core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { sent.Add(1); w.Write([]byte(`"OK"`)) }))
			defer core.Close()
			p, _ := openStartedProxy(t, newProxyConfig())
			p.SetTopomAdminAddr(core.Listener.Addr().String())
			var phases []string
			var repeated sync.WaitGroup
			p.shutdownStep = func(phase string) {
				phases = append(phases, phase)
				// 同步重入会让回调自等。每个阶段另起调用者，在首次关闭返回后等待全部退出。
				repeated.Go(func() {
					if err := p.Close(); err != nil {
						t.Error(err)
					}
				})
				if tc == phase && tc != "sessions_closed" {
					// 仅模拟已经消耗的时间，不让并发关闭重新计时。
					p.shutdownAt = time.Now().Add(-proxyStopWindow)
				}
				if tc == "outstanding" && phase == "listeners_closed" {
					p.router.pipeline.live.Add(1)
				}
				if tc == "sessions_closed" && phase == tc && p.reportStopped(core.Listener.Addr().String(), time.Now().Add(-time.Second)) {
					t.Error("late proof accepted")
				}
			}
			mustNoError(t, p.Close())
			repeated.Wait()
			mustNoError(t, p.Close())
			if tc == "outstanding" {
				p.router.pipeline.live.Add(-1)
			}
			if tc == "sessions_closed" {
				if sent.Load() != 1 || !slices.Equal(phases, []string{"admission_closed", "listeners_closed", "sessions_closed", "receipt_confirmed", "resources_closed"}) {
					t.Error("wrong receipt count or phases", sent.Load(), phases)
				}
			} else if sent.Load() != 0 || !slices.Equal(phases, []string{"admission_closed", "listeners_closed", "shutdown_unconfirmed", "resources_closed"}) {
				t.Error("reported an unconfirmed stop", sent.Load(), phases)
			}
		})
	}
}

// 每个阶段都在独立子进程内中断，通过父进程接收端核对最后一条可见通知。
// 生产信号和真实业务 I/O 另由 cmd/proxy 的入口用例覆盖。
func TestProxyShutdownProcessPhases(t *testing.T) {
	const phaseEnv = "KIBIKV_TEST_STOP_AT"
	const peerEnv = "KIBIKV_TEST_STOP_SINK"
	const interrupted = 71
	phases := []string{"registered", "admission_closed", "listeners_closed", "sessions_closed", "receipt_confirmed", "resources_closed"}
	if stop := os.Getenv(phaseEnv); stop != "" {
		addr := os.Getenv(peerEnv)
		if host, _, err := net.SplitHostPort(addr); err != nil || host != "127.0.0.1" || !slices.Contains(phases, stop) {
			t.Fatal("bad stop fixture")
		}
		cfg := newProxyConfig()
		cfg.ProxyAddr = "127.0.0.1:0"
		cfg.ProxyRolloutEnabled = true
		p, _ := openStartedProxy(t, cfg)
		p.SetTopomAdminAddr(addr)
		d := Drain{Boot: p.router.sessions.boot, Lease: rand.Text()}
		p.shutdownStep = func(phase string) {
			// 旧进程及过期证明不能续租，关停开始后合法凭据也不能再改变排空状态。
			stale := d
			stale.Boot = rand.Text()
			if _, err := p.drain(&stale, time.Time{}); err == nil {
				t.Fatal("wrong boot accepted", phase)
			}
			if _, err := p.drain(&d, time.Now().Add(4*time.Minute)); err == nil {
				t.Fatal("expired drain renewed", phase)
			}
			if phase != "registered" {
				release := d
				release.Release = true
				if _, err := p.drain(&release, time.Time{}); err != ErrClosedProxy {
					t.Fatal("closed admission accepted drain release", phase)
				}
			}
			fmt.Println("stop-test", phase)
			if phase == stop {
				os.Exit(interrupted)
			}
		}
		if status, err := p.drain(&d, time.Time{}); err != nil || !status.Draining || status.DrainProof != d.Proof() {
			t.Fatal("failed to register drain")
		}
		p.shutdownStep("registered")
		p.Close()
		t.Fatal("stop stage not reached")
	}
	for i, phase := range phases {
		t.Run(phase, func(t *testing.T) {
			var calls atomic.Int32
			sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "PUT" || !strings.Contains(r.URL.Path, "/proxy/stopped/") {
					t.Error("unexpected request")
				}
				calls.Add(1)
				w.Write([]byte(`"OK"`))
			}))
			defer sink.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestProxyShutdownProcessPhases$", "-test.count=1")
			cmd.Env = append(os.Environ(), phaseEnv+"="+phase, peerEnv+"="+sink.Listener.Addr().String(), "KIBIKV_OTEL_ENABLED=false", "GORACE=halt_on_error=1")
			cmd.Dir = t.TempDir()
			raw, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != interrupted {
				t.Fatal("process did not exit at stage", phase, err)
			}
			var seen []string
			for _, line := range strings.Split(string(raw), "\n") {
				if event, ok := strings.CutPrefix(line, "stop-test "); ok {
					seen = append(seen, event)
				}
			}
			want := int32(0)
			if phase == "receipt_confirmed" || phase == "resources_closed" {
				want = 1
			}
			if !slices.Equal(seen, phases[:i+1]) || calls.Load() != want {
				t.Fatal("unexpected events or stop receipt", seen, calls.Load())
			}
		})
	}
}
