//go:build unix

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
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	coordarg "github.com/realli07kkk/kibikv/cmd/internal/coordinator"
)

// 首次信号在 HTTP 慢连接仍在时就撤销控制权。再次终止不能被通知订阅吞掉。
func TestSharedShutdownSignals(t *testing.T) {
	for _, mode := range []string{"normal", "second"} {
		t.Run(mode, func(t *testing.T) {
			f := newHA(t, 1, nil)
			old := f.start(t, "a")
			owner := f.ready(t, 0, 0)
			addr := f.manifest.Nodes["a"]
			if mode == "second" {
				c, err := net.DialTimeout("tcp", addr, time.Second)
				mustNode(t, err)
				defer c.Close()
				_, err = c.Write([]byte("GET /health/live HTTP/1.1\r\nHost: localhost\r\n"))
				mustNode(t, err)
				// 完整请求可用，前一条连接仍缺空行。
				if f.ready(t, 0, 0) != owner {
					t.Fatal("lost owner before stop")
				}
			}
			mustNode(t, old.Process.Signal(syscall.SIGTERM))
			for deadline := time.Now().Add(3 * time.Second); ; {
				c, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
				if err != nil {
					break
				}
				c.Close()
				if time.Now().After(deadline) {
					t.Fatal("listener remained open")
				}
				time.Sleep(10 * time.Millisecond)
			}
			if mode == "second" {
				mustNode(t, old.Process.Signal(syscall.SIGTERM))
			}
			end := time.AfterFunc(6*time.Second, func() { old.Process.Kill() })
			err := old.Wait()
			end.Stop()
			if mode == "second" {
				var x *exec.ExitError
				if !errors.As(err, &x) || x.Sys().(syscall.WaitStatus).Signal() != syscall.SIGTERM {
					t.Fatal("second signal did not terminate slow shutdown", err)
				}
			} else {
				mustNode(t, err)
			}
			f.start(t, "b")
			next := f.ready(t, 0, owner.Epoch)
			if next.NodeID != "b" || f.elections[0].Release(t.Context(), owner) == nil || f.ready(t, 0, 0) != next {
				t.Fatal("late release interfered with successor")
			}
		})
	}
}

// 父进程持有真实 etcd 和初始锁证据。子进程只在父进程确认 Master 就绪后退出，
// 逐阶段验证已撤销的旧执行者、迟到的排空请求和重复关停都不能重新取得资格。
func TestSharedShutdownProcessPhases(t *testing.T) {
	const phaseEnv = "KIBIKV_TEST_CORE_STOP_AT"
	const endpointEnv = "KIBIKV_TEST_CORE_STOP_ETCD"
	const interrupted = 71
	phases := []string{"admission_closed", "http_closed", "http_unconfirmed", "resources_closed"}
	if stop := os.Getenv(phaseEnv); stop != "" {
		endpoint := os.Getenv(endpointEnv)
		host, _, err := net.SplitHostPort(strings.TrimPrefix(endpoint, "http://"))
		if err != nil || host != "127.0.0.1" || !strings.HasPrefix(endpoint, "http://") || !slices.Contains(phases, stop) {
			t.Fatal("invalid test fixture")
		}
		var m nodeManifest
		mustNode(t, readJSON("node.json", &m))
		mustNode(t, m.validate())
		n, err := newCoreNode(m, coordarg.Args{EndpointsFlag: endpoint, HasEndpoints: true})
		mustNode(t, err)
		usingHTTP := make(chan struct{})
		srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/hold" && stop == "http_unconfirmed" {
				close(usingHTTP)
				<-r.Context().Done()
				return
			}
			n.ServeHTTP(w, r)
		})}
		go srv.Serve(n.listener)
		mustNode(t, n.startAll())
		var signal [1]byte
		_, err = io.ReadFull(os.Stdin, signal[:])
		mustNode(t, err)
		ctrl := n.clusters[m.Clusters[0].Name].election
		old := ctrl.current.Load()
		if signal[0] != 1 || old == nil || !old.ready() || !n.routing.Load() {
			t.Fatal("not ready at stop")
		}
		// 用同一空队列作对照。关停前可读取但无任务，关停后必须明确拒绝。
		if ticket, term, err := old.claimTask(0); !ctrl.plan.Work.Enabled || err != nil || ticket != nil || !term.SameOwner(old.view.Load().Term) {
			t.Fatal("empty task queue not readable before stop", err)
		}
		if stop == "http_unconfirmed" {
			go func() {
				if resp, err := http.Get("http://" + m.AdminAddr + "/hold"); err == nil {
					resp.Body.Close()
				}
			}()
			select {
			case <-usingHTTP:
			case <-time.After(3 * time.Second):
				t.Fatal("slow client not active")
			}
		}
		var first time.Time
		n.shutdownStep = func(phase string) {
			if first.IsZero() {
				first = n.shutdownAt
			}
			if first.IsZero() || !n.shutdownAt.Equal(first) || !ctrl.cleanupDeadline().Equal(first.Add(time.Duration(ctrl.plan.DrainTimeout+2)*time.Second)) {
				t.Fatal("changed deadline", phase)
			}
			check := func() {
				n.enableRouting()
				if n.routing.Load() || old.valid() || old.ready() || old.reportReady() || n.retryStopped("node.json") != context.Canceled {
					t.Fatal("closed admission reopened", phase)
				}
				if ticket, _, err := old.claimTask(0); err == nil || ticket != nil || ctrl.workStats.sent.Load() != 0 {
					t.Fatal("old owner issued new work", phase)
				}
			}
			check()
			if phase == stop {
				old.leaseOK.Store(false)
				old.kvOK.Store(false)
				check()
				old.lastProgress.Store(-int64(ctrl.plan.Limit()))
				if old.expired() == "" {
					t.Fatal("deadline was not injected")
				}
				check()
				if phase == "http_unconfirmed" && time.Since(first) < 10*time.Second {
					t.Fatal("HTTP deadline not reached")
				}
			}
			fmt.Println("stop-test", phase)
			if phase == stop {
				os.Exit(interrupted)
			}
		}
		// 所有重复入口共用首次停止时刻。单独的入场阶段在回调内退出。
		n.beginShutdown()
		n.beginShutdown()
		mustNode(t, n.shutdownHTTP(srv))
		n.close()
		t.Fatal("phase not observed")
	}
	for _, phase := range phases {
		t.Run(phase, func(t *testing.T) {
			f := newHA(t, 1, func(_ *haFixture, s *clusterSpec) { s.HA.SharedTasks = true })
			cfg, err := json.Marshal(f.manifest)
			mustNode(t, err)
			ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSharedShutdownProcessPhases$", "-test.count=1")
			cmd.Dir = t.TempDir()
			mustNode(t, os.WriteFile(filepath.Join(cmd.Dir, "node.json"), cfg, 0600))
			cmd.Env = append(os.Environ(), phaseEnv+"="+phase, endpointEnv+"="+f.a.EndpointsFlag, "GORACE=halt_on_error=1")
			var out bytes.Buffer
			cmd.Stdout, cmd.Stderr = &out, os.Stderr
			stdin, err := cmd.StdinPipe()
			mustNode(t, err)
			mustNode(t, cmd.Start())
			defer func() {
				if cmd.ProcessState == nil {
					cmd.Process.Kill()
					cmd.Wait()
				}
			}()
			owner := f.ready(t, 0, 0)
			_, err = stdin.Write([]byte{1})
			mustNode(t, err)
			mustNode(t, stdin.Close())
			err = cmd.Wait()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != interrupted {
				t.Fatal("unexpected child exit", phase, err)
			}
			var seen []string
			for _, line := range strings.Split(out.String(), "\n") {
				if step, ok := strings.CutPrefix(line, "stop-test "); ok {
					seen = append(seen, step)
				}
			}
			want := []string{"admission_closed"}
			if phase != want[0] {
				if phase == "resources_closed" {
					want = append(want, "http_closed")
				}
				want = append(want, phase)
			}
			if !slices.Equal(seen, want) {
				t.Fatal("incorrect phase order", seen)
			}
			f.start(t, "b")
			next := f.ready(t, 0, owner.Epoch)
			if next.NodeID != "b" || f.elections[0].Release(t.Context(), owner) == nil || f.ready(t, 0, 0) != next {
				t.Fatal("late release interfered with successor")
			}
		})
	}
}
