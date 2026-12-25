// Copyright 2016 CodisLabs. All Rights Reserved.
// Licensed under the MIT (MIT-LICENSE.txt) license.

package main

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/telemetry"
	"github.com/realli07kkk/kibikv/pkg/topom"
	"github.com/realli07kkk/kibikv/pkg/utils"
	"github.com/realli07kkk/kibikv/pkg/utils/log"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

// haUsage documents the kibikv-ha command-line contract. It is kept as the
// single source of truth for --help output and for the flag names pinned by
// the parser tests.
const haUsage = `
Usage:
	kibikv-ha [--log=FILE] [--log-level=LEVEL] [--interval=SECONDS] --core=ADDR [--no-maintains]
	kibikv-ha  --version

Options:
	--core=ADDR                 connect to the Core management API.
	-l FILE, --log=FILE         set path/name of daliy rotated log file.
	--log-level=LEVEL           set the log-level, should be INFO,WARN,DEBUG or ERROR, default is INFO.
	--interval=SECONDS          set the health check interval: bare seconds (5) or a
	                            duration (250ms, 1s) for sub-second failover.
`

func main() {
	cfg, help, err := parseHAArgs(os.Args[1:])
	if err != nil {
		log.PanicError(err, "parse arguments failed")
	}
	if help {
		fmt.Print(haUsage)
		return
	}

	if cfg.Version.Value {
		fmt.Println("version:", utils.Version)
		fmt.Println("compile:", utils.Compile)
		fmt.Println("component: kibikv-ha")
		return
	}

	if cfg.Log.Provided {
		w, err := log.NewRollingFile(cfg.Log.Value, log.DailyRolling)
		if err != nil {
			log.PanicErrorf(err, "open log file %s failed", cfg.Log.Value)
		} else {
			log.SetStdLog(log.New(w, ""))
		}
	}
	log.SetLevel(log.LevelInfo)

	if cfg.LogLevel.Provided {
		if !log.SetLevelString(cfg.LogLevel.Value) {
			log.Panicf("option --log-level = %s", cfg.LogLevel.Value)
		}
	}

	var interval = 5 * time.Second
	if cfg.Interval.Provided {
		d, err := parseHAInterval(cfg.Interval.Value)
		if err != nil {
			log.PanicErrorf(err, "option --interval isn't a valid interval")
		}
		interval = d
	}

	core := cfg.Core.Value
	log.Warnf("set core = %s", core)
	log.Warnf("set interval = %s", interval)

	var maintains = true
	if cfg.NoMaintains.Value {
		maintains = false
	}

	if err := rpc.ConfigureCoreClient(consoleauth.HA); err != nil {
		log.PanicError(err, "configure core identity")
	}
	client := topom.NewApiClient(core)
	var latest atomic.Pointer[healthSample]
	var timing haTiming
	otel, err := telemetry.Open("ha", "", func(m *telemetry.Snapshot) { latest.Load().collect(m); timing.collect(m) })
	if err != nil {
		log.PanicError(err, "configure telemetry")
	}
	defer otel.Close()
	ctx := context.Background()
	if otel != nil {
		var cancel context.CancelFunc
		ctx, cancel = signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
		defer cancel()
	}

	var backoff time.Duration
	ready := false
	for ctx.Err() == nil {
		if backoff > 0 {
			select {
			case <-time.After(backoff + rand.N(backoff/4)):
			case <-ctx.Done():
				return
			}
		}
		if !ready {
			done := otel.Begin(ctx, "ha.model")
			t, err := client.Model()
			done(err == nil)
			if err != nil {
				log.WarnErrorf(err, "rpc fetch model failed")
				backoff = nextBackoff(backoff)
				continue
			}
			client.SetXAuth(t.ProductName)
			ready = true
		}
		done := otel.Begin(ctx, "ha.health")
		hc := newHealthyChecker(client)
		done(hc != nil)
		if hc == nil {
			latest.Store(nil)
			backoff = nextBackoff(backoff)
			ready = false
			continue
		}
		backoff = 0
		hc.otel = otel
		if otel.MetricsEnabled() {
			hc.timing = &timing
		}
		hc.LogProxyStats()
		hc.LogGroupStats()
		if maintains && ctx.Err() == nil {
			hc.Maintains(client, maxdownSeconds(interval))
		}
		if otel.MetricsEnabled() {
			latest.Store(hc.sampleHealth())
		}
		select {
		case <-time.After(interval):
		case <-ctx.Done():
		}
	}
}

func nextBackoff(prev time.Duration) time.Duration {
	return min(max(250*time.Millisecond, 2*prev), 10*time.Second)
}

// parseHAInterval accepts the historical bare-seconds form ("5") as well as a
// Go duration ("500ms", "1s"), so a deployment can tighten the poll cadence for
// sub-second failover without changing the existing flag.
func parseHAInterval(s string) (time.Duration, error) {
	if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
		if n <= 0 {
			return 0, fmt.Errorf("option --interval = %d", n)
		}
		return time.Duration(n) * time.Second, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("option --interval = %s", s)
	}
	return d, nil
}

// maxdownSeconds keeps the historical "ten poll cycles" freshness window of
// the slave selection, derived from the (possibly sub-second) cadence.
func maxdownSeconds(interval time.Duration) int {
	return max(int(interval*10/time.Second), 1)
}

const (
	CodeAlive = iota + 100
	CodeError
	CodeMissing
	CodeTimeout
)

const (
	CodeSyncReady = iota + 200
	CodeSyncError
	CodeSyncBroken
)

// HealthyChecker is one poll cycle of the failover decision, built from the
// compact /api/topom/health view so the steady-state poll never pulls the full
// stats payload. It keeps the group/proxy topology plus the derived per-server
// and per-proxy status codes.
type HealthyChecker struct {
	timing  *haTiming
	otel    *telemetry.Provider
	groups  []*topom.GroupHealth
	proxies []*topom.ProxyHealth
	pstatus map[string]int
	sstatus map[string]int
	// serverHealth is the steady-state per-server view of this cycle; health
	// holds the servers re-probed in this cycle, which take precedence over the
	// (up to one refresh period old) sample of the same address.
	serverHealth map[string]*topom.ServerHealth
	health       map[string]*topom.ServerHealth
}

// 只保留本轮分类后的总数。定向复测会修改 sstatus，不能将原 map 交给异步导出器。
type healthSample struct {
	proxies, servers, proxiesAlive, serversReady int
}

func (hc *HealthyChecker) sampleHealth() *healthSample {
	v := &healthSample{proxies: len(hc.pstatus), servers: len(hc.sstatus)}
	for _, code := range hc.pstatus {
		if code == CodeAlive {
			v.proxiesAlive++
		}
	}
	for _, code := range hc.sstatus {
		if code == CodeSyncReady {
			v.serversReady++
		}
	}
	return v
}

func (v *healthSample) collect(m *telemetry.Snapshot) {
	if v == nil {
		m.Gauge("kibikv_ha_health_available", 0)
		return
	}
	m.Gauge("kibikv_ha_health_available", 1)
	m.Gauge("kibikv_ha_proxies", float64(v.proxies))
	m.Gauge("kibikv_ha_proxies_alive", float64(v.proxiesAlive))
	m.Gauge("kibikv_ha_servers", float64(v.servers))
	m.Gauge("kibikv_ha_servers_ready", float64(v.serversReady))
}

func newHealthyChecker(client *topom.ApiClient) *HealthyChecker {
	h, err := client.Health(nil, false)
	if err != nil {
		log.WarnErrorf(err, "rpc health failed")
		return nil
	}
	return newHealthyCheckerFromHealth(h)
}

// newHealthyCheckerFromHealth classifies one health payload. A server or proxy
// without a collected sample maps to CodeMissing, never to a "healthy" code.
func newHealthyCheckerFromHealth(h *topom.Health) *HealthyChecker {
	if h == nil {
		h = &topom.Health{}
	}
	hc := &HealthyChecker{
		groups:       h.Groups,
		proxies:      h.Proxies,
		serverHealth: h.Servers,
		pstatus:      make(map[string]int),
		sstatus:      make(map[string]int),
	}
	for _, p := range h.Proxies {
		hc.pstatus[p.Token] = proxyHealthCode(p.Status)
	}
	for _, g := range h.Groups {
		if len(g.Servers) == 0 {
			continue
		}
		for i, addr := range g.Servers {
			hc.sstatus[addr] = healthServerStatus(h.Servers[addr], i, g.Servers[0])
		}
	}
	return hc
}

// proxyHealthCode maps the core's proxy liveness class to the HA code.
// Anything unexpected is treated as missing, i.e. not healthy.
func proxyHealthCode(status string) int {
	switch status {
	case topom.HealthStatusAlive:
		return CodeAlive
	case topom.HealthStatusError:
		return CodeError
	case topom.HealthStatusTimeout:
		return CodeTimeout
	default:
		return CodeMissing
	}
}

func (hc *HealthyChecker) LogProxyStats() {
	var format string
	var wpid int
	for _, p := range hc.proxies {
		wpid = max(wpid, len(strconv.Itoa(p.Id)))
	}
	format += fmt.Sprintf("proxy-%%0%dd [T] %%s", wpid)

	var waddr1, waddr2 int
	for _, p := range hc.proxies {
		waddr1 = max(waddr1, len(p.AdminAddr))
		waddr2 = max(waddr2, len(p.ProxyAddr))
	}
	format += fmt.Sprintf(" [A] %%-%ds", waddr1)
	format += fmt.Sprintf(" [P] %%-%ds", waddr2)

	for _, p := range hc.proxies {
		switch hc.pstatus[p.Token] {
		case CodeMissing:
			log.Warnf("[?] "+format, p.Id, p.Token, p.AdminAddr, p.ProxyAddr)
		case CodeError:
			log.Warnf("[E] "+format, p.Id, p.Token, p.AdminAddr, p.ProxyAddr)
		case CodeTimeout:
			log.Warnf("[T] "+format, p.Id, p.Token, p.AdminAddr, p.ProxyAddr)
		default:
			log.Infof("[ ] "+format, p.Id, p.Token, p.AdminAddr, p.ProxyAddr)
		}
	}
}

func (hc *HealthyChecker) LogGroupStats() {
	var format string
	var wgid, widx int
	for _, g := range hc.groups {
		wgid = max(wgid, len(strconv.Itoa(g.Id)))
		for i := range g.Servers {
			widx = max(widx, len(strconv.Itoa(i)))
		}
	}
	format += fmt.Sprintf("group-%%0%dd [%%0%dd]", wgid, widx)

	var waddr int
	for _, g := range hc.groups {
		for _, addr := range g.Servers {
			waddr = max(waddr, len(addr))
		}
	}
	format += fmt.Sprintf(" %%-%ds", waddr)

	for _, g := range hc.groups {
		for i, addr := range g.Servers {
			switch hc.sstatus[addr] {
			case CodeMissing:
				log.Warnf("[?] "+format, g.Id, i, addr)
			case CodeError:
				log.Warnf("[E] "+format, g.Id, i, addr)
			case CodeTimeout:
				log.Warnf("[T] "+format, g.Id, i, addr)
			case CodeSyncReady:
				log.Infof("[ ] "+format, g.Id, i, addr)
			case CodeSyncError, CodeSyncBroken:
				log.Warnf("[X] "+format, g.Id, i, addr)
			}
		}
	}
}

// 缺样只触发再次探测。拓扑过渡中、再次探测失败或前后成员不一致时保留原状。
func (hc *HealthyChecker) probeSuspectedGroups(client *topom.ApiClient) {
	hc.health = nil
	var gids []int
	for _, g := range hc.groups {
		if g.Promoting == "" && !g.Maintenance && !g.Syncing && !g.Sentinel && hc.masterFaulty(g) {
			gids = append(gids, g.Id)
		}
	}
	if len(gids) == 0 {
		return
	}
	done := hc.otel.Begin(context.Background(), "ha.probe")
	h, err := client.Health(gids, true)
	done(err == nil && h != nil && h.Servers != nil)
	if err != nil {
		log.WarnErrorf(err, "targeted health probe failed")
		return
	}
	if h == nil || h.Servers == nil {
		return
	}
	current := make(map[int]*topom.GroupHealth)
	for _, g := range h.Groups {
		current[g.Id] = g
	}
	hc.health = make(map[string]*topom.ServerHealth)
	for _, g := range hc.groups {
		now := current[g.Id]
		if now == nil || now.Promoting != "" || now.Maintenance || now.Syncing || now.Sentinel || !slices.Equal(now.Servers, g.Servers) {
			continue
		}
		for i, addr := range g.Servers {
			sh := h.Servers[addr]
			if sh == nil || !sh.Probe {
				continue
			}
			hc.health[addr] = sh
			hc.sstatus[addr] = healthServerStatus(sh, i, g.Servers[0])
		}
	}
}

// healthServerStatus mirrors the per-server classification on a ServerHealth.
// A nil or Missing sample maps to CodeMissing: absent data must never be
// mistaken for a healthy (or synced, promotable) node.
func healthServerStatus(h *topom.ServerHealth, i int, master string) int {
	switch {
	case h == nil || h.Missing:
		return CodeMissing
	case h.Timeout:
		return CodeTimeout
	case h.Error != "":
		return CodeError
	}
	if i == 0 {
		if h.MasterAddr != "" {
			return CodeSyncError
		}
		return CodeSyncReady
	}
	if h.MasterAddr != master {
		return CodeSyncError
	}
	switch h.MasterLinkStatus {
	case "up":
		return CodeSyncReady
	case "down":
		return CodeSyncBroken
	default:
		return CodeSyncError
	}
}

// masterLinkDownSince prefers the value re-probed in this cycle and falls back
// to the steady-state sample of this cycle.
func (hc *HealthyChecker) masterLinkDownSince(addr string) (int, error) {
	if h := hc.health[addr]; h != nil && !h.Missing {
		return int(h.MasterLinkDownSinceSeconds), nil
	}
	h := hc.serverHealth[addr]
	if h == nil || h.Missing || h.Timeout || h.Error != "" {
		return 0, fmt.Errorf("no stats for %s", addr)
	}
	return int(h.MasterLinkDownSinceSeconds), nil
}

// masterFaulty reports whether a group's master needs attention. Such a group
// is repaired by promoting a slave, never by deleting its slaves in the same
// cycle, so the two repairs of one group cannot race.
func (hc *HealthyChecker) masterFaulty(g *topom.GroupHealth) bool {
	if len(g.Servers) == 0 {
		return false
	}
	switch hc.sstatus[g.Servers[0]] {
	case CodeError, CodeMissing, CodeTimeout, CodeSyncError:
		return true
	default:
		return false
	}
}

// 健康检查不能证明一个实例已经隔离，故障节点仍由 Core 纳管。
// 只在同一轮再次探测明确确认主库故障及副本身份后执行自动升主。
func (hc *HealthyChecker) Maintains(client *topom.ApiClient, maxdown int) {
	if hc.timing != nil {
		hc.timing.suspect(hc, time.Now())
	}
	hc.probeSuspectedGroups(client)
	var wg sync.WaitGroup
	for _, g := range hc.groups {
		confirmed := false
		if hc.timing != nil && len(g.Servers) > 0 {
			confirmed = hc.timing.confirm(g.Id, hc.health[g.Servers[0]], time.Now())
		}
		if g.Promoting != "" || g.Maintenance || g.Syncing || g.Sentinel || !hc.masterFaulty(g) {
			continue
		}
		var start time.Time
		if confirmed {
			start = time.Now()
		}
		addr := topom.PromotionCandidate(g.Servers, hc.health, maxdown)
		if confirmed {
			result := 0
			if addr == "" {
				result = 1
			}
			hc.timing.selection[result].Observe(time.Since(start))
		}
		if addr == "" {
			log.Warnf("no confirmed promotion candidate for group-[%d]", g.Id)
			continue
		}
		wg.Go(func() {
			defer utils.Recover("promote group")
			done := hc.otel.Begin(context.Background(), "ha.promote")
			err := client.PromoteReplica(g.Id, addr, g.Servers[0], hc.health[addr], maxdown)
			done(err == nil)
			if err != nil {
				log.ErrorErrorf(err, "promote group-[%d] failed", g.Id)
			}
		})
	}
	wg.Wait()
}
