// Copyright 2016 CodisLabs. All Rights Reserved.
// Licensed under the MIT (MIT-LICENSE.txt) license.

package topom

import (
	stdcontext "context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
	"github.com/realli07kkk/kibikv/pkg/utils/errors"
)

func TestStatsTimeoutFromTransport(t *testing.T) {
	// 强制 I/O 先于外层计时器返回，避免依赖两个截止时间的调度顺序。
	tm := &Topom{}
	for _, tc := range []struct {
		err     error
		timeout bool
	}{
		{errors.Trace(&net.OpError{Op: "read", Net: "tcp", Err: os.ErrDeadlineExceeded}), true},
		{fmt.Errorf("dial: %w", stdcontext.DeadlineExceeded), true},
		{errors.Trace(net.ErrClosed), false},
		{errors.New("ERR i/o timeout"), false},
	} {
		got := tm.newRedisStats(t.Context(), "node", time.Second, func(*statsRequest, string) (*RedisStats, error) {
			return nil, tc.err
		})
		if got.Timeout != tc.timeout || (got.Error == nil) != tc.timeout {
			t.Errorf("%v produced timeout=%t error=%v, want timeout=%t", tc.err, got.Timeout, got.Error, tc.timeout)
		}
	}
}

func TestHealthProbeCancelClosesInFlightInfo(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	server := redistest.NewServer(t, func(args []string) *redistest.Resp {
		if strings.EqualFold(args[0], "INFO") {
			close(started)
			<-release
		}
		return statsTestHandler(args)
	})
	tm := &Topom{config: newStatsTestConfig()}
	ctx, cancel := stdcontext.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := tm.probeRedisStats(&statsRequest{ctx: ctx, budget: 10 * time.Second}, server.Addr())
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("probe did not reach INFO")
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("canceled probe unexpectedly succeeded")
		}
	case <-time.After(time.Second):
		t.Fatal("probe still waiting for its own network deadline after cancellation")
	}
}

func TestPeriodicStatsCannotDropNewProxy(t *testing.T) {
	tm := openTopomWithConfig(t, newStatsTestConfig())
	defer tm.Close()
	started, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	serve := func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"closed":true}`)
	}
	var startedOnce atomic.Bool
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !startedOnce.Swap(true) {
			close(started)
			<-release
		}
		serve(w, r)
	}))
	defer slow.Close()
	defer unblock()
	contextCreateProxy(t, tm, &models.Proxy{Token: "slow", AdminAddr: strings.TrimPrefix(slow.URL, "http://")})
	w, err := tm.RefreshProxyStats(3 * time.Second)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("old proxy request did not start")
	}
	added := httptest.NewServer(http.HandlerFunc(serve))
	defer added.Close()
	contextCreateProxy(t, tm, &models.Proxy{Token: "added", AdminAddr: strings.TrimPrefix(added.URL, "http://")})
	refreshProxyStats(t, tm)
	sample := tm.readStatsView().proxies["added"]
	if sample == nil || sample.Stats == nil || !sample.Stats.Closed {
		t.Fatalf("new proxy was not sampled: %+v", sample)
	}
	unblock()
	w.Wait()
	if got := tm.readStatsView().proxies["added"]; got != sample {
		t.Fatalf("late batch removed new proxy stats: %+v", got)
	}
}

func TestHealthProbeDoesNotOverwriteNewerSample(t *testing.T) {
	tm := openTopomWithConfig(t, newStatsTestConfig())
	defer tm.Close()
	server := redistest.NewServer(t, statsTestHandler)
	addr := server.Addr()
	contextCreateGroup(t, tm, statsTestGroup(1, addr))
	// 同一地址的复探已超时，整批等待其他节点期间，周期采样确认该节点已恢复。
	late := &RedisStats{sampled: time.Now(), Timeout: true}
	newer := refreshRedisStats(t, tm, addr)
	if newer.Stats == nil || !newer.sampled.After(late.sampled) {
		t.Fatalf("expected a healthy, newer sample, got %+v", newer)
	}
	if err := tm.publishProbeStats(tm.topo.Load(), map[string]*RedisStats{addr: late}); err != nil {
		t.Fatal(err)
	}
	if got := tm.readStatsView().servers[addr]; got != newer {
		t.Fatalf("late probe replaced the recovery sample: %+v", got)
	}
}

func TestMergeRedisStatsDoesNotMixInstances(t *testing.T) {
	prev := &RedisStats{Stats: map[string]string{"run_id": "old", "maxmemory": "1048576"}}
	now := &RedisStats{sampled: time.Now(), Stats: map[string]string{"run_id": "new"}}
	for _, got := range []*RedisStats{mergeRedisStats(prev, now), mergeRedisStats(now, prev)} {
		if got != now || got.Stats["maxmemory"] != "" {
			t.Fatalf("mixed configuration across a restart: %+v", got)
		}
	}
}

func TestPeriodicStatsCannotOverwriteNewerProbe(t *testing.T) {
	tm := openTopomWithConfig(t, newStatsTestConfig())
	defer tm.Close()
	started, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	state := &probeTestServer{role: "master"}
	server := redistest.NewServer(t, func(args []string) *redistest.Resp {
		if strings.EqualFold(args[0], "CONFIG") {
			// INFO 已返回旧角色，但周期采样还在等同一管线里的 CONFIG。
			close(started)
			<-release
		}
		return state.handler(args)
	})
	addr := server.Addr()
	contextCreateGroup(t, tm, statsTestGroup(1, addr))
	w, err := tm.RefreshRedisStats(3 * time.Second)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("periodic INFO did not finish")
	}
	added := redistest.NewServer(t, statsTestHandler).Addr()
	contextCreateGroup(t, tm, statsTestGroup(2, added))
	tm.mu.Lock()
	_, err = tm.newContext()
	tm.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	state.set("slave", "127.0.0.1", "6390")
	h, err := tm.HealthProbe([]int{1, 2})
	if err != nil || h.Servers[addr] == nil || !h.Servers[addr].Probe || h.Servers[addr].Role != "slave" {
		t.Fatalf("expected new replica role in the probe: %+v, %v", h, err)
	}
	if st := h.Servers[added]; st == nil || !st.Probe || st.Role != "slave" {
		t.Fatalf("expected a fresh sample for the new group: %+v", st)
	}
	probed := tm.readStatsView().servers[addr]
	unblock()
	if got := w.Wait()[addr].(*RedisStats); got.Stats["role"] != "master" {
		t.Fatalf("expected old primary in the delayed reply: %+v", got)
	}
	if got := tm.readStatsView().servers[addr]; got == nil || got.Stats["role"] != "slave" {
		t.Errorf("late periodic reply replaced the probed role: %+v", got)
	} else if got.Stats["maxmemory"] != "1048576" || got.sampled != probed.sampled {
		t.Errorf("expected CONFIG to fill maxmemory without refreshing INFO: %+v", got)
	}
	if _, ok := probed.Stats["maxmemory"]; ok {
		t.Error("published probe snapshot was modified in place")
	}
	if got := tm.readStatsView().servers[added]; got == nil || got.Stats["role"] != "slave" {
		t.Errorf("late periodic batch lost the new group's sample: %+v", got)
	}
}

// probeTestServer is a mutable fake kibikv-server: the INFO text it returns
// follows the role / master fields the test sets afterwards, so a probe can be
// shown to return fresher data than the cached sample.
type probeTestServer struct {
	mu         sync.Mutex
	role       string
	masterHost string
	masterPort string
}

func (p *probeTestServer) set(role, masterHost, masterPort string) {
	p.mu.Lock()
	p.role, p.masterHost, p.masterPort = role, masterHost, masterPort
	p.mu.Unlock()
}

func (p *probeTestServer) handler(args []string) *redistest.Resp {
	switch strings.ToUpper(args[0]) {
	case "AUTH", "SELECT":
		return redistest.OK()
	case "INFO":
		p.mu.Lock()
		defer p.mu.Unlock()
		var b strings.Builder
		b.WriteString("# Replication\r\nrole:" + p.role + "\r\n")
		if p.masterHost != "" {
			b.WriteString("master_host:" + p.masterHost + "\r\n")
			b.WriteString("master_port:" + p.masterPort + "\r\n")
			b.WriteString("master_link_status:up\r\n")
			b.WriteString("master_link_down_since_seconds:0\r\n")
		}
		b.WriteString("# Server\r\nredis_version:7.2.4\r\nvalkey_version:9.2.1\r\n")
		return redistest.Bulk(b.String())
	case "CONFIG":
		return redistest.Array(redistest.Bulk("maxmemory"), redistest.Int("1048576"))
	}
	return redistest.OK()
}

// waitForStatsView waits until the asynchronous refresh has published addr in
// the immutable stats view. RefreshRedisStats returns as soon as the per-server
// collection finishes; the publication itself runs in a separate goroutine.
func waitForStatsView(t *testing.T, tm *Topom, addr string) *RedisStats {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if st := tm.readStatsView().servers[addr]; st != nil {
			return st
		}
		if time.Now().After(deadline) {
			t.Fatalf("the stats view never published %s", addr)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// TestHealthProbeSendsInfoOnly pins ITEM 1: a ?probe=1 recheck is exactly one
// INFO round trip. It must not fall through readRedisStats, which pays a second
// CONFIG GET maxmemory round trip whenever that cache is due.
func TestHealthProbeSendsInfoOnly(t *testing.T) {
	state := &probeTestServer{role: "master"}
	server := redistest.NewServer(t, state.handler)

	tm := openTopomWithConfig(t, newStatsTestConfig())
	defer tm.Close()
	contextCreateGroup(t, tm, statsTestGroup(1, server.Addr()))

	// One full refresh: INFO plus the CONFIG GET that seeds the maxmemory cache.
	refreshRedisStats(t, tm, server.Addr())
	waitForStatsView(t, tm, server.Addr())
	if got := server.CountCommand("CONFIG"); got != 1 {
		t.Fatalf("initial refresh sent %d CONFIG GET commands, want 1", got)
	}

	// Change what the server reports after the sample was cached.
	state.set("slave", "127.0.0.1", "6390")

	// Force the maxmemory cache due: this is the state in which the periodic
	// path (readRedisStats, the probe path before ITEM 1) sends INFO plus
	// CONFIG GET. The probe must not pay that second round trip.
	tm.mu.Lock()
	tm.stats.maxmemory.at[server.Addr()] = time.Now().Add(-2 * statsMaxmemoryPeriod)
	tm.mu.Unlock()

	infoBefore := server.CountCommand("INFO")
	configBefore := server.CountCommand("CONFIG")

	h, err := tm.Health([]int{1}, true)
	if err != nil {
		t.Fatalf("Health(probe): %v", err)
	}

	if got := server.CountCommand("INFO") - infoBefore; got != 1 {
		t.Fatalf("probe sent %d INFO commands, want exactly 1", got)
	}
	if got := server.CountCommand("CONFIG") - configBefore; got != 0 {
		t.Fatalf("probe sent %d CONFIG GET commands, want 0 (a probe must send INFO only)", got)
	}

	health := h.Servers[server.Addr()]
	if health == nil {
		t.Fatalf("health has no entry for %s: %+v", server.Addr(), h.Servers)
	}
	if health.Role != "slave" || health.MasterAddr != "127.0.0.1:6390" ||
		health.Timeout || health.Missing {
		t.Fatalf("probe result = %+v, want the freshly reported slave state", health)
	}

	// maxmemory must survive the INFO-only probe: it is merged from the cache
	// when the probe result is published.
	stats := tm.readStatsView().servers[server.Addr()]
	if stats == nil || stats.Stats == nil {
		t.Fatal("no published stats after the probe")
	}
	if got := stats.Stats["maxmemory"]; got != "1048576" {
		t.Fatalf("maxmemory after the probe = %q, want the cached 1048576", got)
	}
	if got := stats.Stats["master_addr"]; got != "127.0.0.1:6390" {
		t.Fatalf("published master_addr = %q, want the probed 127.0.0.1:6390", got)
	}
}

// TestHealthProbeRecheckIsLockFree pins the lock half of ITEM 1: the network
// recheck (dial + INFO) of ?probe=1 must not wait for Topom.mu. Only the
// in-memory publication (publishProbeStats) takes the lock, which is why the
// Health call itself is still pending while the lock is held.
func TestHealthProbeRecheckIsLockFree(t *testing.T) {
	state := &probeTestServer{role: "master"}
	server := redistest.NewServer(t, state.handler)

	tm := openTopomWithConfig(t, newStatsTestConfig())
	defer tm.Close()
	contextCreateGroup(t, tm, statsTestGroup(1, server.Addr()))
	refreshRedisStats(t, tm, server.Addr())
	waitForStatsView(t, tm, server.Addr())
	if _, err := tm.Stats(); err != nil {
		t.Fatalf("Stats: %v", err)
	}
	if tm.topo.Load() == nil {
		t.Fatal("no topology snapshot was published")
	}

	infoBefore := server.CountCommand("INFO")

	tm.mu.Lock()
	locked := true
	defer func() {
		if locked {
			tm.mu.Unlock()
		}
	}()

	done := make(chan error, 1)
	go func() {
		_, err := tm.Health(nil, true)
		done <- err
	}()

	deadline := time.Now().Add(2 * time.Second)
	for server.CountCommand("INFO") == infoBefore {
		if time.Now().After(deadline) {
			t.Fatal("the probe did not reach the server while Topom.mu was held: the recheck is not lock-free")
		}
		time.Sleep(2 * time.Millisecond)
	}
	select {
	case err := <-done:
		t.Fatalf("Health(probe) returned while Topom.mu was held (err=%v): publication must stay under the write serialization", err)
	default:
	}

	tm.mu.Unlock()
	locked = false

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Health(probe): %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Health(probe) did not finish after Topom.mu was released")
	}

	if got := server.CountCommand("CONFIG"); got != 1 {
		t.Fatalf("CONFIG GET count = %d, want only the initial refresh's 1", got)
	}
}
