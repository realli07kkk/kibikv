// Copyright 2016 CodisLabs. All Rights Reserved.
// Licensed under the MIT (MIT-LICENSE.txt) license.

package topom

import (
	stdcontext "context"
	stderrors "errors"
	"maps"
	"net"
	"reflect"
	"slices"
	"strconv"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/utils/errors"
	"github.com/realli07kkk/kibikv/pkg/utils/log"
	"github.com/realli07kkk/kibikv/pkg/utils/redis"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
	"github.com/realli07kkk/kibikv/pkg/utils/sync2"
)

// 同一进程通常每 30 秒用 CONFIG GET 核对一次上限，期间只读 INFO。
const statsMaxmemoryPeriod = 30 * time.Second

type maxmemorySample struct {
	at    time.Time
	runID string
	value string
}

// statsProbeTimeout bounds the on-demand liveness re-probe kibikv-ha triggers
// through /api/topom/health?probe=1, so a confirmed-down master can be
// promoted without waiting for the next periodic refresh.
const statsProbeTimeout = 200 * time.Millisecond

type RedisStats struct {
	commandError bool
	Stats        map[string]string `json:"stats,omitempty"`
	Error        *rpc.RemoteError  `json:"error,omitempty"`

	// RedisVersion mirrors INFO server redis_version for compatibility. Only
	// ValkeyVersion is authoritative on the Valkey kibikv-server, which keeps
	// reporting redis_version:7.2.4 for old clients.
	RedisVersion  string `json:"redis_version,omitempty"`
	ValkeyVersion string `json:"valkey_version,omitempty"`

	Sentinel map[string]*redis.SentinelGroup `json:"sentinel,omitempty"`

	sampled  time.Time
	UnixTime int64 `json:"unixtime"`
	Timeout  bool  `json:"timeout,omitempty"`
}

type statsMember struct{ gid int }

// statsRequest carries the deadline and the per-node budget of one stats
// collection. The budget is also the per-command deadline of the client used
// for the call, so a hung request is canceled by the same deadline instead of
// outliving it.
type statsRequest struct {
	member *statsMember
	ctx    stdcontext.Context
	budget time.Duration
}

// 连接自己的截止时间可能先于外层计时器触发。按错误类型分类，
// 避免把含有 timeout 字样的服务端命令错误当成节点失联。
func statsTimedOut(ctx stdcontext.Context, err error) bool {
	var e net.Error
	return stderrors.As(err, &e) && e.Timeout() ||
		ctx.Err() != nil && stderrors.Is(err, net.ErrClosed)
}

// newRedisStats runs one redis stats collection under a hard deadline. The
// same budget bounds every command of the client the collection uses, so a hung
// request is canceled by the deadline instead of outliving it.
func (s *Topom) newRedisStats(parent stdcontext.Context, addr string, timeout time.Duration, do func(*statsRequest, string) (*RedisStats, error)) *RedisStats {
	// INFO 之后可能还要等 CONFIG 或其他节点，不能用迟到的完成时间刷新样本。
	started := time.Now()
	ctx, cancel := stdcontext.WithTimeout(parent, timeout)
	defer cancel()
	req := &statsRequest{ctx: ctx, budget: timeout}
	ch := make(chan *RedisStats, 1)

	go func() {
		stats := &RedisStats{}
		p, err := do(req, addr)
		switch {
		case err == nil:
			stats.Stats, stats.Sentinel = p.Stats, p.Sentinel
			stats.RedisVersion, stats.ValkeyVersion = p.RedisVersion, p.ValkeyVersion
		case err == errStatsCollectionInFlight || statsTimedOut(ctx, err):
			stats.Timeout = true
		default:
			stats.commandError = redis.IsRedisCommandError(err)
			stats.Error = rpc.NewRemoteError(err)
		}
		ch <- stats
	}()

	var stats *RedisStats
	select {
	case stats = <-ch:
	case <-ctx.Done():
		stats = &RedisStats{Timeout: true}
	}
	stats.sampled = started
	stats.UnixTime = started.Unix()
	return stats
}

// errStatsCollectionInFlight reports that the previous collection of the same
// server is still running. newRedisStats surfaces it as a timeout so a node
// that is already stuck is not additionally reported as an error.
var errStatsCollectionInFlight = errors.New("stats collection is already in flight")

func (s *Topom) beginStatsCollection(addr string, member *statsMember) bool {
	s.stats.poolMu.Lock()
	defer s.stats.poolMu.Unlock()
	if s.stats.collecting[addr] || s.closedFlag.Load() || member != nil && s.stats.live[addr] != member {
		return false
	}
	s.stats.collecting[addr] = true
	return true
}

func (s *Topom) endStatsCollection(addr string) {
	s.stats.poolMu.Lock()
	delete(s.stats.collecting, addr)
	delete(s.stats.retired, addr)
	s.stats.poolMu.Unlock()
}

// 采集单节点统计。普通周期只发 INFO，首次采集、缓存到期或进程变更
// 后的下一轮通过 InfoFull 同时查询 CONFIG GET maxmemory。
func (s *Topom) collectRedisStats(req *statsRequest, addr string) (*RedisStats, error) {
	if !s.beginStatsCollection(addr, req.member) {
		return nil, errStatsCollectionInFlight
	}
	defer s.endStatsCollection(addr)

	c := s.takeStatsClient(addr, req.budget)
	reused := c != nil
	if c == nil {
		var err error
		c, err = s.newStatsClient(req, addr)
		if err != nil {
			return nil, err
		}
	}
	stats, err := s.readRedisStats(req, addr, c)
	if err != nil && reused && req.ctx.Err() == nil {
		// A warm connection can die while idle. Retry once on a fresh one so a
		// healthy node is not reported faulty for a whole refresh cycle.
		_ = c.Close()
		if c, err = s.newStatsClient(req, addr); err != nil {
			return nil, err
		}
		stats, err = s.readRedisStats(req, addr, c)
	}
	s.putStatsClient(addr, c, err)
	return stats, err
}

// newStatsClient dials addr with the collection budget as its per-command
// deadline, including the PING of the handshake.
func (s *Topom) newStatsClient(req *statsRequest, addr string) (*redis.Client, error) {
	if err := req.ctx.Err(); err != nil {
		return nil, err
	}
	return redis.NewClientWithAuthIdentity(addr, s.config.BackendAuthIdentity(), req.budget)
}

// takeStatsClient hands out the warm connection of addr, if any. A connection
// opened with a different budget is dropped so every request keeps exactly the
// deadline it asked for.
func (s *Topom) takeStatsClient(addr string, budget time.Duration) *redis.Client {
	s.stats.poolMu.Lock()
	c := s.stats.clients[addr]
	delete(s.stats.clients, addr)
	s.stats.poolMu.Unlock()
	if c != nil && c.Timeout != budget {
		_ = c.Close()
		return nil
	}
	return c
}

// putStatsClient keeps a healthy connection for the next cycle. The collection
// path keeps its own connections instead of borrowing the control-plane pool:
// that pool's 5s budget belongs to PITR and group admission, and closing one of
// its clients to abort a hung stats call would race with its own command.
func (s *Topom) putStatsClient(addr string, c *redis.Client, err error) {
	if c == nil {
		return
	}
	if err != nil {
		_ = c.Close()
		return
	}
	s.stats.poolMu.Lock()
	if s.closedFlag.Load() || s.stats.retired[addr] {
		s.stats.poolMu.Unlock()
		_ = c.Close()
		return
	}
	s.stats.clients[addr] = c
	s.stats.poolMu.Unlock()
}

func (s *Topom) readRedisStats(req *statsRequest, addr string, c *redis.Client) (*RedisStats, error) {
	if err := req.ctx.Err(); err != nil {
		return nil, err
	}
	if s.statsMaxmemoryDue(addr) {
		m, err := c.InfoFull()
		if err != nil {
			return nil, err
		}
		s.statsStoreMaxmemory(addr, m)
		return newRedisStatsFromInfo(m), nil
	}
	m, err := c.InfoOnly()
	if err != nil {
		return nil, err
	}
	if host, port := m["master_host"], m["master_port"]; host != "" || port != "" {
		m["master_addr"] = net.JoinHostPort(host, port)
	}
	s.mergeCachedMaxmemory(addr, m)
	return newRedisStatsFromInfo(m), nil
}

func newRedisStatsFromInfo(m map[string]string) *RedisStats {
	return &RedisStats{
		Stats:         m,
		RedisVersion:  m["redis_version"],
		ValkeyVersion: m["valkey_version"],
	}
}

// 周期采集与再次探测按发起时间合并，避免慢 CONFIG 或同批其他节点拖晚发布。
// 再次探测没有 CONFIG。只补同一实例缺少的 maxmemory，不修改已发布的快照。
func mergeRedisStats(prev, sample *RedisStats) *RedisStats {
	if prev == nil {
		return sample
	}
	if prev.sampled.After(sample.sampled) {
		prev, sample = sample, prev
	}
	if sample.Stats == nil || prev.Stats == nil || sample.Stats["run_id"] != prev.Stats["run_id"] {
		return sample
	}
	if _, exists := sample.Stats["maxmemory"]; exists {
		return sample
	}
	if value, ok := prev.Stats["maxmemory"]; ok {
		merged := *sample
		merged.Stats = maps.Clone(sample.Stats)
		merged.Stats["maxmemory"] = value
		return &merged
	}
	return sample
}

func (s *Topom) statsMaxmemoryDue(addr string) bool {
	s.stats.poolMu.Lock()
	defer s.stats.poolMu.Unlock()
	prev, ok := s.stats.maxmemory[addr]
	return !ok || time.Since(prev.at) >= statsMaxmemoryPeriod
}

func (s *Topom) statsStoreMaxmemory(addr string, info map[string]string) {
	v, ok := info["maxmemory"]
	if !ok {
		return
	}
	s.stats.poolMu.Lock()
	defer s.stats.poolMu.Unlock()
	if s.stats.retired[addr] || s.closedFlag.Load() {
		return
	}
	if s.stats.maxmemory == nil {
		s.stats.maxmemory = make(map[string]maxmemorySample)
	}
	s.stats.maxmemory[addr] = maxmemorySample{at: time.Now(), runID: info["run_id"], value: v}
}

func (s *Topom) mergeCachedMaxmemory(addr string, info map[string]string) {
	s.stats.poolMu.Lock()
	defer s.stats.poolMu.Unlock()
	prev, ok := s.stats.maxmemory[addr]
	if !ok {
		return
	}
	if prev.runID != info["run_id"] {
		delete(s.stats.maxmemory, addr)
		return
	}
	if current, present := info["maxmemory"]; present {
		// 0 也是有效的配置变更。保留上次 CONFIG 的时间，避免推迟定期核对。
		if current != prev.value {
			prev.value = current
			s.stats.maxmemory[addr] = prev
		}
		return
	}
	info["maxmemory"] = prev.value
}

// 退役时在同一把锁下摘除空闲连接、缓存和在途借用资格。
func (s *Topom) retireStats(addr string) {
	s.stats.poolMu.Lock()
	c := s.stats.clients[addr]
	delete(s.stats.clients, addr)
	delete(s.stats.maxmemory, addr)
	if s.stats.collecting[addr] {
		s.stats.retired[addr] = true
	}
	s.stats.poolMu.Unlock()
	if c != nil {
		_ = c.Close()
	}
	delete(s.stats.servers, addr)
}

func (s *Topom) RefreshRedisStats(timeout time.Duration) (*sync2.Future, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, err := s.newContext()
	if err != nil {
		return nil, err
	}
	snap := s.topo.Load()
	var fut sync2.Future
	goStats := func(addr string, do func(*statsRequest, string) (*RedisStats, error)) {
		fut.Add()
		go func() {
			stats := s.newRedisStats(stdcontext.Background(), addr, timeout, do)
			fut.Done(addr, stats)
		}()
	}
	for _, g := range ctx.group {
		for _, x := range g.Servers {
			member := snap.members[x.Addr]
			goStats(x.Addr, func(req *statsRequest, addr string) (*RedisStats, error) {
				req.member = member
				return s.collectRedisStats(req, addr)
			})
		}
	}
	for _, server := range ctx.sentinel.Servers {
		goStats(server, func(req *statsRequest, addr string) (*RedisStats, error) {
			c, err := s.ha.redisp.GetClient(addr)
			if err != nil {
				return nil, err
			}
			defer s.ha.redisp.PutClient(c)
			m, err := c.Info()
			if err != nil {
				return nil, err
			}
			sentinel := redis.NewSentinelWithAuthIdentity(s.config.ProductName, s.config.BackendAuthIdentity()).WithTLS(s.config.SentinelTLS())
			p, err := sentinel.MastersAndSlavesClient(c)
			if err != nil {
				return nil, err
			}
			return &RedisStats{Stats: m, Sentinel: p}, nil
		})
	}
	return fut.Then(func(values map[string]any) {
		s.mu.Lock()
		defer s.mu.Unlock()
		cur := s.topo.Load()
		// 旧批次只合并同一成员的更新样本，不能清掉采集中途新加入成员的再次探测结果。
		// 组成员退役由 retireStats 处理，另清理已移除的 Sentinel。
		for addr := range s.stats.servers {
			if cur.members[addr] == nil && !slices.Contains(cur.sentinel.Servers, addr) {
				delete(s.stats.servers, addr)
			}
		}
		for addr, value := range values {
			member := snap.members[addr]
			if member != cur.members[addr] || member == nil && !slices.Contains(cur.sentinel.Servers, addr) {
				continue
			}
			s.stats.servers[addr] = mergeRedisStats(s.stats.servers[addr], value.(*RedisStats))
		}
		s.publishStatsView()
	}), nil
}

type ProxyStats struct {
	Stats *proxy.Stats     `json:"stats,omitempty"`
	Error *rpc.RemoteError `json:"error,omitempty"`

	sampled  time.Time
	UnixTime int64 `json:"unixtime"`
	Timeout  bool  `json:"timeout,omitempty"`
}

// newProxyStats is kept for callers that do not carry a context.
func (s *Topom) newProxyStats(p *models.Proxy, timeout time.Duration) *ProxyStats {
	return s.newProxyStatsContext(stdcontext.Background(), p, timeout)
}

func (s *Topom) newProxyStatsContext(parent stdcontext.Context, p *models.Proxy, timeout time.Duration) *ProxyStats {
	ctx, cancel := stdcontext.WithTimeout(parent, timeout)
	defer cancel()
	ch := make(chan *ProxyStats, 1)

	go func() {
		stats := &ProxyStats{}
		x, err := s.fetchProxyStats(ctx, p)
		switch {
		case err == nil:
			stats.Stats = x
		case statsTimedOut(ctx, err):
			stats.Timeout = true
		default:
			stats.Error = rpc.NewRemoteError(err)
		}
		ch <- stats
	}()

	select {
	case stats := <-ch:
		return stats
	case <-ctx.Done():
		return &ProxyStats{Timeout: true}
	}
}

// fetchProxyStats reads the same /api/proxy/stats endpoint (flags=0, i.e.
// StatsSimple) through a context-aware request.
func (s *Topom) fetchProxyStats(ctx stdcontext.Context, p *models.Proxy) (*proxy.Stats, error) {
	url := rpc.EncodeURL(p.AdminAddr, "/api/proxy/stats/%s",
		rpc.NewXAuth(s.config.ProductName, s.config.ProductAuth, p.Token))
	stats := &proxy.Stats{}
	if err := rpc.ApiGetJsonWithContext(ctx, url, stats); err != nil {
		return nil, err
	}
	return stats, nil
}

func (s *Topom) RefreshProxyStats(timeout time.Duration) (*sync2.Future, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.newContext()
	if err != nil {
		return nil, err
	}
	snap := s.topo.Load()
	var fut sync2.Future
	for _, p := range snap.proxy {
		fut.Add()
		go func(p *models.Proxy) {
			// 跨越一次发布的请求只能代表发起采样时的状态。
			started := time.Now()
			stats := s.newProxyStatsContext(stdcontext.Background(), p, timeout)
			stats.sampled = started
			stats.UnixTime = stats.sampled.Unix()

			switch x := stats.Stats; {
			case x == nil:
			case x.Closed:
			case x.Online && !p.ReinitRequired:
				s.reconcileProxyConfig(p, x)
			default:
				if err := s.onlineProxy(p.AdminAddr, p.Token); err != nil {
					log.WarnErrorf(err, "auto online proxy-[%s] failed", p.Token)
				}
			}
			// Done must be the last step: the future already signals that the
			// goroutine no longer touches shared cache state.
			fut.Done(p.Token, stats)
		}(p)
	}
	return fut.Then(func(values map[string]any) {
		s.mu.Lock()
		defer s.mu.Unlock()
		// 拓扑发布时会摘除退役实例。此处只更新本轮采集的实例。
		current := s.topo.Load().proxy
		for token, value := range values {
			if cur := current[token]; cur == nil || cur.AdminAddr != snap.proxy[token].AdminAddr || cur.StartTime != snap.proxy[token].StartTime {
				continue
			}
			st := value.(*ProxyStats)
			if old := s.stats.proxies[token]; old != nil && old.sampled.After(st.sampled) {
				continue
			}
			s.stats.proxies[token] = st
		}
		s.publishStatsView()
	}), nil
}

// Health is the compact liveness view used by kibikv-ha for sub-second
// failover. It deliberately carries only the fields the failover decision
// needs, which makes it far smaller than Stats(): the per-server liveness
// details, the ordered group topology (master first, plus the promoting state
// the no-double-promote rule reads) and the proxy topology with its liveness
// class.
type Health struct {
	// Proxy maps a proxy token to its online state (legacy shape).
	Proxy map[string]bool `json:"proxy"`
	// Servers maps a kibikv-server address to its liveness details.
	Servers map[string]*ServerHealth `json:"servers"`
	// Groups is the ordered group topology; a server without a collected
	// sample keeps a Missing ServerHealth so the failover decision never
	// mistakes absent data for a healthy node.
	Groups []*GroupHealth `json:"groups"`
	// Proxies carries the proxy topology and its liveness class.
	Proxies []*ProxyHealth `json:"proxies"`
}

// GroupHealth is one group's failover-relevant topology.
type GroupHealth struct {
	Maintenance bool `json:"maintenance,omitempty"`
	Syncing     bool `json:"syncing,omitempty"`
	Sentinel    bool `json:"sentinel,omitempty"`

	Id      int      `json:"id"`
	Servers []string `json:"servers"`
	// Promoting mirrors models.Group.Promoting.State so a group the core
	// is already promoting is left alone.
	Promoting string `json:"promoting,omitempty"`
}

// ProxyHealth is one proxy's topology plus its liveness class.
type ProxyHealth struct {
	SampledAt int64 `json:"sampled_at,omitempty"`

	Token     string `json:"token"`
	Id        int    `json:"id"`
	AdminAddr string `json:"admin_addr"`
	ProxyAddr string `json:"proxy_addr"`
	// Status is one of the HealthStatus* constants.
	Status string `json:"status"`
}

// Proxy liveness classes, mirroring kibikv-ha's Code* classification.
const (
	HealthStatusAlive   = "alive"
	HealthStatusMissing = "missing"
	HealthStatusError   = "error"
	HealthStatusTimeout = "timeout"
)

type ServerHealth struct {
	CommandError bool   `json:"command_error,omitempty"`
	SampledAt    int64  `json:"sampled_at,omitempty"`
	RunID        string `json:"run_id,omitempty"`
	ReplID       string `json:"repl_id,omitempty"`
	Offset       int64  `json:"repl_offset,omitempty"`
	Loading      bool   `json:"loading,omitempty"`
	Syncing      bool   `json:"syncing,omitempty"`
	Probe        bool   `json:"probe,omitempty"`

	Role                       string `json:"role"`
	MasterAddr                 string `json:"master_addr"`
	MasterLinkStatus           string `json:"master_link_status"`
	MasterLinkDownSinceSeconds int64  `json:"master_link_down_since_seconds"`
	Error                      string `json:"error"`
	Timeout                    bool   `json:"timeout"`
	// Missing marks a server for which no sample was collected. The old
	// all-zero ServerHealth was indistinguishable from a healthy master.
	Missing bool `json:"missing,omitempty"`
}

func newServerHealth(stats *RedisStats) *ServerHealth {
	if stats == nil {
		return &ServerHealth{Missing: true}
	}
	h := &ServerHealth{MasterLinkDownSinceSeconds: -1, Offset: -1}
	if !stats.sampled.IsZero() {
		h.SampledAt = stats.sampled.UnixNano()
	}
	if stats.Error != nil {
		h.Error = stats.Error.Cause
	}
	h.CommandError = stats.commandError
	h.Timeout = stats.Timeout
	if stats.Stats == nil && stats.Error == nil {
		// No payload and no explicit error: keep the historical classification
		// (a nil stats map was reported as a timeout, not as healthy).
		h.Timeout = true
	}
	if m := stats.Stats; m != nil {
		h.Role = m["role"]
		h.RunID, h.ReplID = m["run_id"], m["master_replid"]
		h.Loading = m["loading"] != "0"
		h.Syncing = m["master_sync_in_progress"] != "0"
		if n, err := strconv.ParseInt(m["slave_repl_offset"], 10, 64); err == nil {
			h.Offset = n
		}
		h.MasterAddr = m["master_addr"]
		h.MasterLinkStatus = m["master_link_status"]
		if n, err := strconv.ParseInt(m["master_link_down_since_seconds"], 10, 64); err == nil {
			h.MasterLinkDownSinceSeconds = n
		}
	}
	return h
}

// Health returns the lightweight liveness view. It is derived from the
// published topology and stats snapshots, so the steady-state poll is
// lock-free. With probe set it first re-checks the requested groups (all
// groups when gids is empty) with a short 200ms budget and republishes the
// result into the stats cache, so a caller that suspects a failure gets a
// confirmed answer in this call. The recheck itself is INFO-only and takes no
// lock; only the in-memory republication does. Servers it did not probe keep
// their cached data.
func (s *Topom) Health(gids []int, probe bool) (*Health, error) {
	return s.health(stdcontext.Background(), gids, probe)
}

func (s *Topom) health(ctx stdcontext.Context, gids []int, probe bool) (*Health, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	snap, err := s.readTopoSnapshot()
	if err != nil {
		return nil, err
	}
	if !probe {
		return buildHealth(snap, s.readStatsView()), nil
	}
	addrs := healthProbeAddrs(snap.newContext(), gids)
	// 再次探测异常节点时，只统计调用方实际等待的时间。后台迟到的统计合并不重复计算。
	started := time.Now()
	results := s.collectProbeStats(ctx, addrs)
	received := time.Now()
	s.stats.probeNetworkNS.Add(uint64(received.Sub(started)))
	s.stats.probeBatches.Add(1)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	err = s.submitProbeStats(ctx, snap, results)
	s.stats.probePublishNS.Add(uint64(time.Since(received)))
	if err != nil {
		return nil, err
	}
	h := buildHealth(snap, s.readStatsView())
	for addr, st := range results {
		sh := newServerHealth(st)
		sh.Probe = true
		h.Servers[addr] = sh
	}
	return h, nil
}

// buildHealth renders the immutable snapshot and stats view into the compact
// liveness payload. It takes no lock; the two inputs are never mutated.
func buildHealth(snap *topoSnapshot, view *statsSnapshot) *Health {
	h := &Health{
		Proxy:   make(map[string]bool, len(snap.proxy)),
		Servers: make(map[string]*ServerHealth),
		Groups:  make([]*GroupHealth, 0, len(snap.group)),
		Proxies: make([]*ProxyHealth, 0, len(snap.proxy)),
	}
	for _, g := range models.SortGroup(snap.group) {
		gh := &GroupHealth{Id: g.Id, Promoting: g.Promoting.State, Maintenance: g.PitrJobID != "", Sentinel: snap.sentinel != nil && len(snap.sentinel.Servers) > 0}
		gh.Servers = make([]string, 0, len(g.Servers))
		for _, x := range g.Servers {
			if x == nil {
				continue
			}
			if x.Action.State == models.ActionSyncing || x.Action.State == models.ActionPending {
				gh.Syncing = true
			}
			gh.Servers = append(gh.Servers, x.Addr)
			h.Servers[x.Addr] = newServerHealth(view.servers[x.Addr])
		}
		h.Groups = append(h.Groups, gh)
	}
	for _, p := range models.SortProxy(snap.proxy) {
		st := view.proxies[p.Token]
		ph := &ProxyHealth{
			Token:     p.Token,
			Id:        p.Id,
			AdminAddr: p.AdminAddr,
			ProxyAddr: p.ProxyAddr,
		}
		if st != nil && !st.sampled.IsZero() {
			ph.SampledAt = st.sampled.UnixNano()
		}
		switch {
		case st == nil:
			ph.Status = HealthStatusMissing
		case st.Error != nil:
			ph.Status = HealthStatusError
		case st.Timeout || st.Stats == nil:
			ph.Status = HealthStatusTimeout
		default:
			ph.Status = HealthStatusAlive
		}
		h.Proxy[p.Token] = st != nil && st.Stats != nil && st.Stats.Online && !st.Stats.Closed
		h.Proxies = append(h.Proxies, ph)
	}
	return h
}

// HealthProbe is Health with an immediate targeted probe of the given groups.
func (s *Topom) HealthProbe(gids []int) (*Health, error) {
	return s.Health(gids, true)
}

func healthProbeAddrs(ctx *context, gids []int) []string {
	var filter map[int]bool
	if len(gids) != 0 {
		filter = make(map[int]bool, len(gids))
		for _, gid := range gids {
			filter[gid] = true
		}
	}
	seen := make(map[string]bool)
	var addrs []string
	for gid, g := range ctx.group {
		if g == nil || (filter != nil && !filter[gid]) {
			continue
		}
		for _, x := range g.Servers {
			if x == nil || seen[x.Addr] {
				continue
			}
			seen[x.Addr] = true
			addrs = append(addrs, x.Addr)
		}
	}
	slices.Sort(addrs)
	return addrs
}

// collectProbeStats runs one real-time recheck per address concurrently with a
// fresh short-lived connection each, so a black-holed node costs
// statsProbeTimeout and never a pooled connection other callers depend on.
//
// It takes no Topom.mu: the probe path must not queue behind a topology write,
// and it needs nothing from the mutable cache. maxmemory is merged from the
// cache when the result is published, not read here.
func (s *Topom) collectProbeStats(ctx stdcontext.Context, addrs []string) map[string]*RedisStats {
	var fut sync2.Future
	for _, addr := range addrs {
		fut.Add()
		go func(addr string) {
			stats := s.newRedisStats(ctx, addr, statsProbeTimeout, s.probeRedisStats)
			fut.Done(addr, stats)
		}(addr)
	}
	results := make(map[string]*RedisStats, len(addrs))
	for addr, v := range fut.Wait() {
		results[addr] = v.(*RedisStats)
	}
	return results
}

// 正常情况下同步发布。长写操作占用 mu 时，再次探测返回自身核对过的样本，
// 共享视图按采样时间异步合并。等待发布最多四批，占满只跳过缓存写回。
func (s *Topom) submitProbeStats(ctx stdcontext.Context, snap *topoSnapshot, results map[string]*RedisStats) error {
	if s.mu.TryLock() {
		defer s.mu.Unlock()
		return s.mergeProbeStats(snap, results)
	}
	select {
	case s.stats.publishProbes <- struct{}{}:
	default:
		s.stats.skippedProbes.Add(1)
		return s.validateProbe(snap, results)
	}
	done := make(chan error, 1)
	go func() {
		defer func() { <-s.stats.publishProbes }()
		done <- s.publishProbeStats(snap, results)
	}()
	timer := time.NewTimer(50 * time.Millisecond)
	defer timer.Stop()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	case <-s.exit.C:
		return ErrClosedTopom
	case <-timer.C:
		s.stats.deferredProbes.Add(1)
		return s.validateProbe(snap, results)
	}
}

func (s *Topom) publishProbeStats(snap *topoSnapshot, results map[string]*RedisStats) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mergeProbeStats(snap, results)
}

func (s *Topom) validateProbe(snap *topoSnapshot, results map[string]*RedisStats) error {
	// 用已发布的成员身份核对结果。延后发布时在锁内重做这一步，避免旧地址污染新实例。
	cur := s.topo.Load()
	if s.closedFlag.Load() || cur == nil || !reflect.DeepEqual(cur.sentinel, snap.sentinel) {
		return errors.New("topology changed during health probe")
	}
	for addr := range results {
		if prev := snap.members[addr]; prev == nil || cur.members[addr] != prev || !reflect.DeepEqual(cur.group[prev.gid], snap.group[prev.gid]) {
			return errors.New("group changed during health probe")
		}
	}
	return nil
}
func (s *Topom) mergeProbeStats(snap *topoSnapshot, results map[string]*RedisStats) error {
	if err := s.validateProbe(snap, results); err != nil {
		return err
	}
	for addr, stats := range results {
		// 本次请求只返回本次探测的结果，不能把周期采样标成 Probe。
		s.stats.servers[addr] = mergeRedisStats(s.stats.servers[addr], stats)
	}
	s.publishStatsView()
	return nil
}

// probeRedisStats re-checks one server for the probe path. It sends INFO only:
// a probe must never pay the periodic path's CONFIG GET maxmemory round trip,
// and it takes no Topom.mu, so a probe is exactly one round trip that can be
// bounded by statsProbeTimeout.
func (s *Topom) probeRedisStats(req *statsRequest, addr string) (*RedisStats, error) {
	if err := req.ctx.Err(); err != nil {
		return nil, err
	}
	// 再次探测连接不入池。握手和 INFO 必须共享同一个总预算。
	c, err := redis.NewClientWithContext(req.ctx, addr, s.config.BackendAuthIdentity(), req.budget)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	m, err := c.InfoOnly()
	if err != nil {
		return nil, err
	}
	if host, port := m["master_host"], m["master_port"]; host != "" || port != "" {
		m["master_addr"] = net.JoinHostPort(host, port)
	}
	return newRedisStatsFromInfo(m), nil
}
