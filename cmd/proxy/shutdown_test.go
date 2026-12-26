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
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/audit"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
)

// 重跑真实入口，挂起业务回复和停服回执。第二次信号必须在第一次清理仍未结束时生效。
func TestProxySignalShutdown(t *testing.T) {
	for _, action := range []string{"normal", "lost", "empty", "null", "wrong", "timeout", "second"} {
		t.Run(action, func(t *testing.T) {
			l, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			admin := l.Addr().String()
			l.Close()
			dir := t.TempDir()
			cfg := filepath.Join(dir, "proxy.toml")
			if err := os.WriteFile(cfg, []byte(fmt.Sprintf(`admin_addr = %q
proxy_addr = "127.0.0.1:0"
product_name = "stop-local"
proxy_max_offheap_size = "0"
proxy_heap_placeholder = "0"
proxy_rollout_enabled = true
blocking_commands_enabled = true
audit_enabled = true
audit_directory = "audit"
backend_recv_timeout = "0"
`, admin)), 0600); err != nil {
				t.Fatal(err)
			}
			unblock := make(chan struct{})
			defer close(unblock)
			backend := redistest.NewServer(t, func(args []string) *redis.Resp {
				if args[0] == "GET" || args[0] == "BLPOP" {
					<-unblock
				}
				return redistest.OK()
			})
			receipt := make(chan proxy.StopReceipt, 2)
			var calls atomic.Int32
			resume := make(chan struct{})
			core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "PUT" || !strings.Contains(r.URL.Path, "/proxy/stopped/") {
					t.Error("unexpected notification")
					w.WriteHeader(404)
					return
				}
				var v proxy.StopReceipt
				if err := json.NewDecoder(r.Body).Decode(&v); err != nil {
					t.Error(err)
					return
				}
				calls.Add(1)
				receipt <- v
				switch action {
				case "empty":
					return
				case "null":
					io.WriteString(w, "null")
					return
				case "wrong":
					io.WriteString(w, `"unknown"`)
					return
				}
				if action == "lost" {
					c, _, err := w.(http.Hijacker).Hijack()
					if err != nil {
						t.Error(err)
						return
					}
					c.Close()
					return
				}
				select {
				case <-resume:
				case <-r.Context().Done():
					return
				}
				io.WriteString(w, `"OK"`)
			}))
			defer core.Close()
			defer close(resume)
			ctx, cancel := context.WithTimeout(t.Context(), 18*time.Second)
			defer cancel()
			var logs bytes.Buffer
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run="+proxyStartupHelperRun, "-test.count=1")
			cmd.Env = append(os.Environ(), "KIBIKV_OTEL_ENABLED=false", proxyStartupHelperEnv+"=1", proxyStartupArgsEnv+"=--config="+cfg)
			cmd.Dir, cmd.Stdout, cmd.Stderr = dir, &logs, &logs
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			done := make(chan struct{})
			var result error
			go func() { result = cmd.Wait(); close(done) }()
			defer func() {
				cancel()
				<-done
				if t.Failed() {
					t.Log(logs.String())
				}
			}()
			api := proxy.NewApiClient(admin)
			api.SetTimeout(2 * time.Second)
			var model *models.Proxy
			for until := time.Now().Add(5 * time.Second); time.Now().Before(until); time.Sleep(20 * time.Millisecond) {
				model, err = api.Model()
				if err == nil && model.Token != "" {
					break
				}
				select {
				case <-done:
					t.Fatalf("process startup: %v", result)
				default:
				}
			}
			if err != nil || model == nil || model.Token == "" {
				t.Fatal("proxy did not start", err)
			}
			api.SetXAuth("stop-local", "", model.Token)
			id := int(proxy.Hash([]byte("k")) % models.MaxSlotNum)
			if err := api.FillSlots(&models.Slot{Id: id, BackendAddr: backend.Addr()}); err != nil {
				t.Fatal(err)
			}
			if err := api.StartWithCore(strings.TrimPrefix(core.URL, "http://")); err != nil {
				t.Fatal(err)
			}
			connect := func(wire string) net.Conn {
				c, err := net.DialTimeout("tcp", model.ProxyAddr, time.Second)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { c.Close() })
				if _, err = io.WriteString(c, wire); err != nil {
					t.Fatal(err)
				}
				return c
			}
			// 用已经得到成功响应的一次写核对正常退出后的审计。强制终止仅能判定未正常收尾。
			written := connect("*3\r\n$3\r\nSET\r\n$1\r\nk\r\n$11\r\naudit-value\r\n")
			written.SetReadDeadline(time.Now().Add(2 * time.Second))
			var ok [5]byte
			if _, err := io.ReadFull(written, ok[:]); err != nil || string(ok[:]) != "+OK\r\n" {
				t.Fatal("pre-shutdown write", err)
			}
			written.Close()
			slow := connect("*2\r\n$3\r\nGET\r\n$5\r\nk")
			block := connect("*3\r\n$5\r\nBLPOP\r\n$1\r\nk\r\n$1\r\n0\r\n")
			get := connect("*2\r\n$3\r\nGET\r\n$1\r\nk\r\n")
			for until := time.Now().Add(4 * time.Second); time.Now().Before(until); time.Sleep(10 * time.Millisecond) {
				if backend.CountCommand("BLPOP") == 1 && backend.CountCommand("GET") == 1 {
					break
				}
			}
			v, err := api.Rollout(nil)
			if err != nil || v.Clients != 3 || v.Blocked != 1 || v.InFlight == 0 || v.Dedicated == 0 || backend.CountCommand("BLPOP") != 1 || backend.CountCommand("GET") != 1 {
				t.Fatalf("work before shutdown clients=%d blocked=%d slots=%d err=%v", v.Clients, v.Dedicated, v.InFlight, err)
			}
			// 与正在等待旧 slot 引用归零的管理请求交错。
			filled := make(chan error, 1)
			go func() { filled <- api.FillSlots(&models.Slot{Id: id}) }()
			select {
			case err := <-filled:
				t.Fatalf("routing did not wait: %v", err)
			case <-time.After(80 * time.Millisecond):
			}
			if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
			select {
			case r := <-receipt:
				if !r.Matches(model) {
					t.Fatal("stop receipt did not identify original instance")
				}
			case <-done:
				t.Fatal("exited without receipt", result)
			case <-time.After(5 * time.Second):
				t.Fatal("did not interrupt backend or blocked registration")
			}
			for _, addr := range []string{admin, model.ProxyAddr} {
				c, err := net.DialTimeout("tcp", addr, 150*time.Millisecond)
				if err == nil {
					c.Close()
					t.Fatal("listener active before receipt")
				}
			}
			for _, c := range []net.Conn{slow, block, get} {
				c.SetReadDeadline(time.Now().Add(250 * time.Millisecond))
				_, err := io.Copy(io.Discard, c)
				if e, ok := err.(net.Error); ok && e.Timeout() {
					t.Fatal("old connection survived receipt")
				}
			}
			if action == "second" {
				if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
					t.Fatal(err)
				}
			} else if action == "normal" {
				select {
				case resume <- struct{}{}:
				case <-done:
					t.Fatal("did not wait for receipt")
				}
			}
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("process hung")
			}
			select {
			case <-filled:
			case <-time.After(3 * time.Second):
				t.Fatal("slot change hung")
			}
			if calls.Load() != 1 {
				t.Fatal("stop notification repeated", calls.Load())
			}
			out := logs.String()
			if action == "second" {
				var e *exec.ExitError
				if !errors.As(result, &e) || e.Sys().(syscall.WaitStatus).Signal() != syscall.SIGTERM || strings.Contains(out, "phase=resources_closed") {
					t.Fatal("second signal ignored", result)
				}
			} else {
				if result != nil {
					t.Fatal(result)
				}
				checkStoppedAudit(t, dir, id)
				phase := "receipt_confirmed"
				if action != "normal" {
					phase = "receipt_unconfirmed"
				}
				for _, line := range strings.Split(out, "\n") {
					if strings.Contains(line, "phase=sessions_closed") && !strings.Contains(line, "sessions=0 in_flight=0 pending_bytes=0 reply_bytes=0 dedicated=0 waiting=0 blocked=0") {
						t.Fatal("outstanding work at close")
					}
				}
				for _, event := range []string{"admission_closed", "listeners_closed", "sessions_closed", phase, "resources_closed"} {
					if strings.Count(out, "phase="+event) != 1 || strings.Contains(out, "phase=shutdown_unconfirmed") {
						t.Fatal("missing or duplicate phase", event)
					}
				}
			}
		})
	}
}

func checkStoppedAudit(t *testing.T, dir string, slot int) {
	t.Helper()
	names, err := filepath.Glob(filepath.Join(dir, "audit", "*", "*.jsonl"))
	if err != nil || len(names) == 0 {
		t.Fatal("no audit segment after normal exit", err)
	}
	writes := 0
	for _, name := range names {
		data, err := os.ReadFile(name)
		if err != nil || bytes.Contains(data, []byte("audit-value")) {
			t.Fatal("invalid audit segment", err)
		}
		decoder := json.NewDecoder(bytes.NewReader(data))
		for {
			var entry audit.Record
			err := decoder.Decode(&entry)
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal("incomplete audit segment", err)
			}
			if entry.Kind == "request" && entry.Operation == "SET" {
				if entry.Outcome != "ok" || entry.Slot != slot || entry.KeyID == "" || entry.ID == "" || !entry.Write {
					t.Fatal("incomplete write record")
				}
				writes++
			}
		}
	}
	if writes != 1 {
		t.Fatal("missing or duplicate write audit", writes)
	}
}
