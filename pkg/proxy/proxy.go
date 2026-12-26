// Copyright 2016 CodisLabs. All Rights Reserved.
// Licensed under the MIT (MIT-LICENSE.txt) license.

package proxy

import (
	"context"
	"crypto/rand"
	stderrors "errors"
	"maps"
	"math"
	"net"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/realli07kkk/kibikv/pkg/failover"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/telemetry"
	"github.com/realli07kkk/kibikv/pkg/utils"
	"github.com/realli07kkk/kibikv/pkg/utils/errors"
	"github.com/realli07kkk/kibikv/pkg/utils/log"
	"github.com/realli07kkk/kibikv/pkg/utils/redis"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
	"github.com/realli07kkk/kibikv/pkg/utils/tlsconfig"
	"github.com/realli07kkk/kibikv/pkg/utils/unsafe2"
)

type Proxy struct {
	control   *controlGate
	otel      *telemetry.Provider
	peerTLSMu sync.Mutex
	mu        sync.Mutex

	xauth     string
	model     *models.Proxy
	stopProof string
	core      string

	exit struct {
		C chan struct{}
	}
	online bool
	closed bool

	// ctx is the root context of the proxy. Close cancels it before it closes
	// the listeners, so every background task can observe shutdown without
	// polling. exit.C is closed at the same point and kept for select callers.
	ctx          context.Context
	cancel       context.CancelFunc
	bg           sync.WaitGroup
	closeDone    chan struct{}
	shutdownOnce sync.Once
	shutdownAt   time.Time
	shutdownStep func(string)
	releases     []func()

	artifactSHA    string
	config         *Config
	router         *Router
	ignore         []byte
	authBruteforce *AuthBruteforceGuard

	lproxy net.Listener
	ladmin net.Listener

	// reactor is the sharded event-loop engine, or nil when the legacy engine
	// is selected (the default) or the reactor is unavailable on this platform.
	reactor *reactorEngine

	ha struct {
		monitor *redis.Sentinel
		masters map[int]string
		servers []string
	}

	// onlineRegistry publishes this proxy's online record once its token is
	// known and it is online. The registry may be created lazily, so
	// registryMu guards the read path used by the cluster-nodes provider: that
	// provider runs in its own goroutine and must not take s.mu, which Close
	// holds while it waits for the provider to stop.
	registryMu            sync.Mutex
	onlineRegistry        OnlineRegistry
	onlineRegistryFactory OnlineRegistryFactory
	registryStarted       bool
}

var ErrClosedProxy = errors.New("use of closed proxy")

// Option customizes a Proxy created by New. Options are only used at
// construction time, before setup validates and wires the dependencies.
type Option func(*Proxy)

// WithOnlineRegistry injects the online registration/discovery implementation.
// It is required when etcd_register_online is on, and when
// cluster_nodes_compat=all it is also the discovery source. pkg/proxy only
// program against the interface, never against the etcd client (rule D2).
func WithOnlineRegistry(r OnlineRegistry) Option {
	return func(s *Proxy) {
		s.onlineRegistry = r
	}
}

// WithOnlineRegistryFactory injects a factory that builds the implementation
// once the proxy token is known. Unlike WithOnlineRegistry it needs no
// coordinator connection at construction time: the registry is created by
// SetModel and only connects when Register runs, so a proxy that merely
// enabled the online registration goes online without waiting for etcd
// (contract R2).
func WithOnlineRegistryFactory(f OnlineRegistryFactory) Option {
	return func(s *Proxy) {
		s.onlineRegistryFactory = f
	}
}

func New(config *Config, opts ...Option) (*Proxy, error) {
	if err := config.Validate(); err != nil {
		return nil, errors.Trace(err)
	}
	if err := models.ValidateProduct(config.ProductName); err != nil {
		return nil, errors.Trace(err)
	}

	if config.ProxyMemoryMode == "runtime" {
		// 不改变调用方持有的启动配置。运行中的 Config 和诊断输出展示实际值。
		effective := *config
		effective.ProxyHeapPlaceholder, effective.ProxyMaxOffheapBytes = 0, 0
		config = &effective
	}
	if config.BackendTLS().Enabled() || config.SentinelTLS().Enabled() || config.mirrorTLS().Enabled() {
		copy := *config
		if err := copy.Outbound.Prepare(); err != nil {
			return nil, err
		}
		peer, err := copy.mirrorTLS().Ready()
		if err != nil {
			return nil, err
		}
		copy.mirrorPeer = peer
		config = &copy
	}
	s := &Proxy{}
	if config.ProxyRolloutEnabled {
		digest, err := executableSHA()
		if err != nil {
			return nil, err
		}
		s.artifactSHA = digest
	}
	s.config = config
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	s.exit.C = make(chan struct{})
	s.closeDone = make(chan struct{})
	s.ctx, s.cancel = context.WithCancel(context.Background())
	s.router = NewRouter(config)
	s.ignore = make([]byte, config.ProxyHeapPlaceholder.Int64())
	s.authBruteforce = newAuthBruteforceGuard(config)

	s.stopProof = rand.Text()
	s.model = &models.Proxy{
		StopDigest: stopDigest(s.stopProof),
		StartTime:  time.Now().String(),
	}
	s.model.ProductName = config.ProductName
	s.model.DataCenter = config.ProxyDataCenter
	s.model.Pid = os.Getpid()
	s.model.Pwd, _ = os.Getwd()
	if b, err := exec.Command("uname", "-a").Output(); err != nil {
		log.WarnErrorf(err, "run command uname failed")
	} else {
		s.model.Sys = strings.TrimSpace(string(b))
	}
	s.model.Hostname = utils.Hostname

	if err := s.setup(config); err != nil {
		s.Close()
		return nil, err
	}

	s.router.audit.init(config, s.model.ProxyAddr)
	if err := s.startTelemetry(); err != nil {
		s.Close()
		return nil, err
	}
	log.Warnf("[%p] create new proxy:\n%s", s, s.model.Encode())

	applyProxyMemoryLimit(config)
	unsafe2.SetMaxOffheapBytes(config.ProxyMaxOffheapBytes.Int64())

	s.releases = append(s.releases,
		startStatsReporter(),
		startKeepAliveCallbacks(),
		startProxyClock(),
	)

	go s.serveAdmin()
	go s.serveProxy()

	s.startMetricsJson()
	s.startMetricsInfluxdb()
	s.startMetricsStatsd()

	return s, nil
}

func (s *Proxy) setup(config *Config) error {
	if config.ClusterNodesCompat == ClusterNodesCompatAll &&
		s.onlineRegistry == nil && s.onlineRegistryFactory == nil {
		return errors.New("cluster_nodes_compat=all requires etcd_register_online and an injected online registry or registry factory")
	}
	if config.EtcdRegisterOnline &&
		s.onlineRegistry == nil && s.onlineRegistryFactory == nil {
		return errors.New("etcd_register_online requires an injected online registry or registry factory")
	}

	secure, status, err := config.Files.Server()
	if err != nil {
		return err
	}
	s.model.TLS = status
	if secure != nil {
		s.router.handshakes = &handshakeGate{ctx: s.ctx, pending: make(chan struct{}, 128)}
	}
	proto := config.ProtoType
	if l, err := listenProxy(proto, config.ProxyAddr); err != nil {
		return errors.Trace(err)
	} else {
		s.lproxy = tlsconfig.Listener(l, secure)

		x, err := utils.ReplaceUnspecifiedIP(proto, l.Addr().String(), config.HostProxy)
		if err != nil {
			return err
		}
		s.model.ProtoType = proto
		s.model.ProxyAddr = x
	}

	if err := s.validateMirrorTarget(config); err != nil {
		return err
	}

	admin, adminStatus, err := config.adminTLSFiles().Server()
	if err != nil {
		return err
	}
	s.model.AdminTLS = adminStatus
	proto = "tcp"
	if s.control != nil {
		if config.HotKeyCacheBroadcastEnabled {
			return errors.New("managed lease does not support hot key cache broadcast")
		}
		if s.control.id.Validate() != nil || s.control.id.Name != config.ProductName || s.control.reader == nil || s.control.endpoints == "" || s.control.key == ([32]byte{}) {
			return errors.New("invalid Proxy control identity")
		}
		s.model.ControlProtocol = models.LeaseProtocol
		if _, ok := s.control.reader.(models.SlotMoveReader); ok {
			s.model.SlotMoveProtocol = models.SlotMoveProtocol
			s.router.scripts = new([MaxSlotNum]slotScripts)
		}
		if _, ok := s.control.reader.(models.PermitReader); ok {
			s.model.FailoverProtocol = 1
		}
	}
	if l, err := net.Listen(proto, config.AdminAddr); err != nil {
		return errors.Trace(err)
	} else {
		s.ladmin = tlsconfig.Listener(l, admin)

		x, err := utils.ReplaceUnspecifiedIP(proto, l.Addr().String(), config.HostAdmin)
		if err != nil {
			return err
		}
		s.model.AdminAddr = x
	}

	if config.ProxyToken != "" {
		s.model.Token = config.ProxyToken
		s.model.TokenPinned = true
	} else {
		s.model.Token = rpc.NewToken(config.ProductName, s.lproxy.Addr().String(), s.ladmin.Addr().String())
	}
	s.xauth = rpc.NewXAuth(
		config.ProductName,
		config.ProductAuth,
		s.model.Token,
	)
	if s.router != nil && s.router.hotKeyCacheBroadcast != nil {
		s.router.hotKeyCacheBroadcast.SetSource(s.model.Token, rpc.NewXAuth(config.ProductName))
	}

	var lister OnlineLister
	switch {
	case s.onlineRegistry != nil:
		lister = s.onlineRegistry
	case s.onlineRegistryFactory != nil:
		// The registry itself is created once the proxy token is known; until
		// then discovery reads an empty list, so the provider is wired now.
		lister = &registryLister{proxy: s}
	}
	s.router.clusterNodes = newClusterNodesProvider(config, s.model, lister)

	s.setupEngine()
	return nil
}

// setupEngine resolves proxy_engine. The default (legacy) and every non-Linux
// platform leave s.reactor nil, which is exactly the pre-M4 proxy. The reactor
// is constructed here but binds its listeners only once serving starts, so a
// proxy that is never brought online opens no extra socket.
func (s *Proxy) setupEngine() {
	if s.config.ProxyEngine != EngineReactor {
		return
	}
	// reactor 直接读写文件描述符，还会打开额外端口。TLS 全程使用 net.Conn。
	if s.model.TLS != nil || s.config.BackendTLS().Enabled() {
		log.Warnf("[%p] proxy TLS uses %q, raw epoll engine disabled", s, EngineLegacy)
		return
	}
	if !reactorEngineSupported() {
		log.Warnf("[%p] proxy_engine = %q needs epoll and is only supported on linux, falling back to %q",
			s, EngineReactor, EngineLegacy)
		return
	}
	engine, err := newReactorEngine(s.config, s.router, s.authBruteforce, reactorOptions{primary: s.lproxy})
	if err != nil {
		log.WarnErrorf(err, "[%p] create reactor engine failed, falling back to %q", s, EngineLegacy)
		return
	}
	s.reactor = engine
	s.router.reactorActive.Store(true)
	log.Warnf("[%p] proxy_engine = %q, %d reactors", s, EngineReactor, len(engine.reactors))
}

// validateMirrorTarget refuses a mirror target that is this proxy itself: the
// proxy would mirror its own traffic back into itself and amplify every write
// until the queues saturate.
func (s *Proxy) validateMirrorTarget(config *Config) error {
	if !config.MirrorEnabled {
		return nil
	}
	return s.router.mirror.protectListener(s.lproxy.Addr().String(), config.ProxyAddr, config.HostProxy, s.model.ProxyAddr)
}

func (s *Proxy) Start() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.router.sessions.registry.stopping() {
		return ErrClosedProxy
	}
	if s.online {
		return nil
	}
	s.online = true
	s.router.Start()
	// The record is published only after the proxy is online (contract §4),
	// and going online must not wait for the registry: Register blocks until
	// the proxy context is canceled.
	s.startRegisterLocked()
	return nil
}

// startRegisterLocked starts the registration loop at most once. The caller
// holds s.mu; s.online must already be true.
func (s *Proxy) startRegisterLocked() bool {
	if s.closed || !s.online || s.registryStarted || s.onlineRegistry == nil {
		return false
	}
	s.registryStarted = true
	registry := s.onlineRegistry
	if r, ok := registry.(telemetry.RPCObserver); ok && s.router.metrics != nil {
		r.SetRPCObserver(s.router.metrics.rpc.Observe)
	}
	s.startBackgroundLocked("online registry", func() {
		registry.Register(s.ctx)
	})
	return true
}

// registry returns the current registration implementation, or nil while the
// proxy token is unknown. It is safe to call from any goroutine: it never
// takes s.mu, so the cluster-nodes refresh can use it while Close holds s.mu.
func (s *Proxy) registry() OnlineRegistry {
	s.registryMu.Lock()
	defer s.registryMu.Unlock()
	return s.onlineRegistry
}

// onlineRecordAddr returns the address clients use to reach this proxy, which
// is what the online record publishes (contract §4). The model the coordinator
// issued wins: the core onboards a proxy by reading that model from its
// admin API, so it already carries the client-facing address — the bound
// proxy_addr with the unspecified IP resolved, or the --host-proxy override
// when one was given. The options and the configured listen address are only
// fallbacks, and an empty result means the record must not be written.
func onlineRecordAddr(modelAddr, hostProxy, proxyAddr string) string {
	if modelAddr != "" {
		return modelAddr
	}
	if hostProxy != "" {
		return hostProxy
	}
	return proxyAddr
}

// SetModel records the model issued by the coordinator for this proxy. Its
// token identifies the online record, so registration only starts here and
// never before: a proxy whose token is not known yet publishes nothing. When
// the proxy is already online the registration loop starts immediately;
// otherwise Start does it. The addr of the record is the client-facing
// address of the issued model (see onlineRecordAddr).
func (s *Proxy) SetModel(m *models.Proxy) {
	if m == nil || m.Token == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	if s.model.Token != "" && m.Token != s.model.Token {
		// The record is keyed by token: publishing another proxy's token
		// would claim its identity, so it is refused.
		log.Warnf("[%p] ignore model token %s: this proxy token is %s", s, m.Token, s.model.Token)
		return
	}
	if s.onlineRegistry != nil || s.onlineRegistryFactory == nil {
		return
	}
	addr := onlineRecordAddr(m.ProxyAddr, s.config.HostProxy, s.config.ProxyAddr)
	if addr == "" {
		// Nothing can be discovered without an address; publishing a record
		// with an empty addr would only be skipped by every reader.
		log.Warnf("[%p] online registration skipped for token %s: no client-facing addr", s, m.Token)
		return
	}
	registry := s.onlineRegistryFactory(s.config.ProductName, m.Token, addr)
	s.registryMu.Lock()
	s.onlineRegistry = registry
	s.registryMu.Unlock()
	log.Warnf("[%p] online registration enabled for token %s addr %q", s, m.Token, addr)
	s.startRegisterLocked()
}

// Close shuts the proxy down. It is idempotent and safe to call from an API
// handler (the admin server calls it) or from a serving goroutine: it never
// waits for the callers of Close. The order is
//
//  1. mark closed and cancel the root context / close exit.C,
//  2. close the listeners and the router so blocked accept/read users wake up,
//  3. wait for the registered background tasks and release the process-wide
//     workers.
//
// Step 3 only waits for tasks with a definite exit (tickers, accept loop,
// sentinel watchers, metrics reporters); no task is allowed to call Close.
func (s *Proxy) Close() error {
	// FillSlots 可能持有 s.mu 等待旧路由的请求。关停时须先中断后端 I/O，
	// 否则禁用后端超时后连关闭操作本身也无法取得锁。
	s.beginShutdown()
	s.mu.Lock()
	if s.closed {
		done := s.closeDone
		s.mu.Unlock()
		<-done
		return nil
	}
	s.closed = true
	core := s.core
	reportStop := s.online && core != "" && s.stopProof != ""
	// Wake concurrent and future Close callers even if a downstream Close
	// hook panics and the panic is recovered by an HTTP or serving boundary.
	defer close(s.closeDone)
	// The online registry goes first: it stops the registration loop, revokes
	// its own lease with a bound and closes its client (contract R3). It also
	// happens before the proxy context is canceled so a shutdown is never
	// reported as a registry failure by the registration loop.
	if registry := s.registry(); registry != nil {
		if err := registry.Close(); err != nil {
			log.WarnErrorf(err, "[%p] close online registry failed", s)
		}
	}
	if s.cancel != nil {
		s.cancel()
	}
	close(s.exit.C)

	if s.ladmin != nil {
		s.ladmin.Close()
	}
	if s.lproxy != nil {
		s.lproxy.Close()
	}
	if s.router != nil {
		s.router.dedicated.shutdown()
	}
	if s.reactor != nil {
		// Stops the acceptor goroutines and every reactor, releasing all
		// client and backend descriptors and the slow-path pool. It runs
		// before the router is torn down because in-flight requests still
		// release their routing snapshots through it.
		s.reactor.Close()
	}
	if s.router != nil {
		s.router.Close()
	}
	if s.ha.monitor != nil {
		s.ha.monitor.Cancel()
		s.ha.monitor = nil
	}
	s.mu.Unlock()

	s.bg.Wait()
	s.stopEvent("listeners_closed")
	// 不能从 Done、在线登记消失或没有活跃路由推断全部会话都已退出。
	deadline := s.shutdownAt.Add(proxyStopWindow)
	if !s.confirmDrained(deadline) {
		s.stopEvent("shutdown_unconfirmed")
	} else {
		s.stopEvent("sessions_closed")
		if reportStop {
			if s.reportStopped(core, deadline) {
				s.stopEvent("receipt_confirmed")
			} else {
				s.stopEvent("receipt_unconfirmed")
			}
		}
	}
	s.otel.Close()
	if s.router != nil {
		s.router.audit.close()
	}

	for _, release := range s.releases {
		release()
	}
	s.stopEvent("resources_closed")
	return nil
}

// startBackground registers a background task with the proxy lifecycle. The
// task must return once Close cancels the root context and closes the
// listeners; Close waits for every registered task, so a task must never need
// Close to make progress. Registering after Close is a no-op, which keeps
// sync.WaitGroup free of Add-during-Wait misuse.
func (s *Proxy) startBackground(scope string, fn func()) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.startBackgroundLocked(scope, fn)
}

// startBackgroundLocked is startBackground for callers that already hold s.mu.
func (s *Proxy) startBackgroundLocked(scope string, fn func()) bool {
	if s.closed {
		return false
	}
	s.bg.Add(1)
	go func() {
		defer s.bg.Done()
		// A recovered panic ends this task for good: the panic is logged with
		// its stack and the task is not restarted behind the owner's back.
		defer utils.Recover(scope)
		fn()
	}()
	return true
}

// sleepFor waits for d, returning false if the proxy starts shutting down
// first. It replaces time.Sleep in backoff paths so Close does not have to wait
// for a full backoff window. exit.C is closed together with the root context.
func (s *Proxy) sleepFor(d time.Duration) bool {
	if d <= 0 {
		return !s.IsClosed()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-s.exit.C:
		return false
	case <-timer.C:
		return true
	}
}

func (s *Proxy) XAuth() string {
	return s.xauth
}

func (s *Proxy) Model() *models.Proxy {
	return s.model
}

func (s *Proxy) SetQPSLimit(config *QPSLimitConfig) error {
	if config == nil {
		return errors.New("missing qps limit config")
	}
	return s.router.qpsLimiter.SetLimit(config.Revision, config.Limit, time.Now())
}

func (s *Proxy) ResetStats() {
	ResetStats()
	if s.router != nil {
		s.router.sessions.registry.resetTotal()
		s.router.qpsLimiter.ResetStats()
		if s.router.mirror != nil {
			s.router.mirror.ResetStats()
		}
	}
}

func (s *Proxy) Config() *Config {
	return s.config
}

func (s *Proxy) SetTopomAdminAddr(addr string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.core = addr
	if s.router != nil && s.router.hotKeyCacheBroadcast != nil {
		s.router.hotKeyCacheBroadcast.SetTopomAdminAddr(addr)
	}
}

func (s *Proxy) InvalidateHotKeyCache(database int32, keys [][]byte) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return 0, ErrClosedProxy
	}
	return s.router.hotKeyCacheInvalidateRemote(database, keys), nil
}

func (s *Proxy) IsOnline() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.online && !s.closed
}

func (s *Proxy) IsClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// Done returns a channel that is closed when the proxy starts shutting down.
func (s *Proxy) Done() <-chan struct{} {
	return s.exit.C
}

func (s *Proxy) HasSwitched() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.router.HasSwitched()
}

func (s *Proxy) Slots() []*models.Slot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.router.GetSlots()
}

func (s *Proxy) FillSlot(m *models.Slot) error {
	return s.FillSlots([]*models.Slot{m})
}

func (s *Proxy) FillSlots(slots []*models.Slot) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosedProxy
	}
	// 稳定配置、切换协议和旧管理函数都不能引入无代次的迁移快照。
	if s.control != nil {
		for _, m := range slots {
			if m == nil || m.MigrateFrom != "" || m.MigrateFromGroupId != 0 {
				return errRouteConflict
			}
		}
	}
	// Router.FillSlots folds the whole push into one hot key cache scan, so
	// every caller (this one, Proxy.FillSlot, Router.FillSlot) shares the same
	// batch path without nesting a second batch here.
	return s.router.fillSlots(slots, s)
}

func (s *Proxy) SwitchMasters(masters map[int]string) error {
	return s.switchObservedMasters(masters, nil)
}

func (s *Proxy) switchObservedMasters(masters map[int]string, source *redis.Sentinel) error {
	return s.switchMasterEpochs(masters, nil, source)
}

var errStaleMasterProbe = errors.New("master observation changed during identity probe")

func (s *Proxy) switchMasterEpochs(masters map[int]string, epochs map[int]int64, source *redis.Sentinel) error {
	if s.control != nil {
		s.control.mu.Lock()
		defer s.control.mu.Unlock()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosedProxy
	}
	if source != nil && (source != s.ha.monitor || source.IsCanceled()) {
		return nil
	}
	d := s.router
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return ErrClosedRouter
	}
	if len(masters) == 0 {
		s.ha.masters = make(map[int]string)
		return nil
	}
	if s.control != nil && s.control.move != nil {
		m := s.control.move
		masters = maps.Clone(masters)
		for gid, server := range map[int]models.Resource{m.permit.SourceGroup: m.source, m.permit.TargetGroup: m.target} {
			if addr := masters[gid]; addr != "" {
				state := d.masters[gid]
				if addr != server.Address || epochs[gid] > state.Evidence.Epoch {
					ctx, stop := context.WithTimeout(context.Background(), slotLockWait)
					err := m.holdPrimary(ctx, failover.PrimaryChange{Group: gid})
					stop()
					if err != nil {
						return err
					}
					if epochs[gid] >= state.PendingEpoch {
						state.Conflict, state.PendingEpoch = addr, epochs[gid]
						d.masters[gid] = state
					}
				}
				delete(masters, gid)
			}
		}
	}
	// 管理冻结期间仍保留较新的选举证据。锁、旧地址和派发水位不得被订阅绕过。
	if s.control != nil && len(s.control.frozen) > 0 {
		masters = maps.Clone(masters)
		for gid := range s.control.frozen {
			state := d.masters[gid]
			addr := masters[gid]
			if d.transfer != "" && addr != "" && addr != state.Addr {
				state.Conflict = addr
				d.masters[gid] = state
			}
			if epoch, ok := epochs[gid]; ok && addr != "" && epoch > state.PendingEpoch && epoch > state.Evidence.Epoch {
				state.Conflict, state.PendingEpoch = addr, epoch
				d.masters[gid] = state
			}
			delete(masters, gid)
		}
		if len(masters) == 0 {
			return nil
		}
	}
	p := d.planMasters(masters, epochs)
	merge := false
	if len(p.addresses) > 0 {
		monitor, previous := s.ha.monitor, s.ha.masters
		p.resolve(d, &s.mu, source)
		if s.closed {
			return ErrClosedProxy
		}
		if d.closed || d.backendCtx.Err() != nil {
			return ErrClosedRouter
		}
		if monitor != s.ha.monitor || source != nil && source.IsCanceled() {
			d.masterProbe.Discard()
			return nil
		}
		merge = !maps.Equal(previous, s.ha.masters)
	}
	err := d.commitMasters(p, masters, epochs)
	accepted := make(map[int]string, len(masters))
	// 完整的新一轮替换旧列表。探测时另有更新或部分组过期时，只合并复核通过的组。
	merge = merge || err != nil
	if merge {
		maps.Copy(accepted, s.ha.masters)
	}
	for gid, addr := range masters {
		if merge && p.previous[gid] == nil {
			continue
		}
		if r, ok := d.masters[gid]; ok {
			addr = r.Addr
		}
		accepted[gid] = addr
	}
	s.ha.masters = accepted
	return err
}

func (s *Proxy) GetSentinels() ([]string, map[int]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, nil
	}
	return slices.Clone(s.ha.servers), maps.Clone(s.ha.masters)
}

func (s *Proxy) SetSentinels(servers []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosedProxy
	}
	s.ha.servers = slices.Clone(servers)
	log.Warnf("[%p] set sentinels = %v", s, s.ha.servers)

	s.rewatchSentinels(s.ha.servers)
	return nil
}

func (s *Proxy) RewatchSentinels() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosedProxy
	}
	log.Warnf("[%p] rewatch sentinels = %v", s, s.ha.servers)

	s.rewatchSentinels(s.ha.servers)
	return nil
}

// rewatchSentinels replaces the sentinel monitor and starts one registered
// watcher task for it. Callers must hold s.mu; the previous monitor is canceled
// so its watcher observes a definite exit.
func (s *Proxy) rewatchSentinels(servers []string) {
	if s.ha.monitor != nil {
		s.ha.monitor.Cancel()
		s.ha.monitor = nil
		s.ha.masters = nil
	}
	if len(servers) != 0 {
		s.ha.monitor = redis.NewSentinelWithAuthIdentity(s.config.ProductName, s.config.BackendAuthIdentity()).WithTLS(s.config.SentinelTLS())
		s.ha.monitor.LogFunc = log.Warnf
		s.ha.monitor.ErrFunc = log.WarnErrorf
		monitor := s.ha.monitor
		s.startBackgroundLocked("sentinel watcher", func() {
			monitor.WatchMasters(servers, s.switchMasterEpochs)
		})
	}
}

// serveAdmin owns the admin HTTP server and shuts the proxy down if it fails.
// It is not part of the proxy WaitGroup on purpose: the API "shutdown" handler
// calls Close from inside this server, so Close must never wait for it.
func (s *Proxy) serveAdmin() {
	if s.IsClosed() {
		return
	}
	defer s.Close()
	defer utils.Recover("proxy admin server")

	log.Warnf("[%p] admin start service on %s", s, s.ladmin.Addr())

	eh := make(chan error, 1)
	h := http.NewServeMux()
	h.Handle("/", s.otel.HTTP(newApiServer(s)))
	hs := utils.NewAdminHTTPServer(h)
	go func(l net.Listener) {
		var err error
		defer func() {
			eh <- err
		}()
		defer utils.RecoverAsError("proxy admin http server", &err)
		err = hs.Serve(l)
	}(s.ladmin)

	select {
	case <-s.ctx.Done():
		utils.ShutdownHTTPServer(hs, 5*time.Second)
		log.Warnf("[%p] admin shutdown", s)
	case err := <-eh:
		if !s.IsClosed() {
			log.ErrorErrorf(err, "[%p] admin exit on error", s)
		}
	}
}

// serveProxy owns the client listener and shuts the proxy down if it fails.
// It is not part of the proxy WaitGroup for the same reason as serveAdmin.
func (s *Proxy) serveProxy() {
	if s.IsClosed() {
		return
	}
	defer s.Close()
	defer utils.Recover("proxy server")

	log.Warnf("[%p] proxy start service on %s", s, s.lproxy.Addr())

	eh := make(chan error, 1)

	// The reactor engine owns the client listeners and the whole data plane.
	// It only starts when proxy_engine = "reactor" resolved successfully; a
	// startup failure falls back to the legacy accept loop below.
	if s.reactor != nil {
		if err := s.reactor.serve(); err == nil {
			return
		} else if !s.IsClosed() {
			log.WarnErrorf(err, "[%p] reactor engine failed to start, falling back to %q", s, EngineLegacy)
			s.reactor.Close()
			s.reactor = nil
			s.router.reactorActive.Store(false)
			if s.config.ProxyEngine == EngineReactor {
				log.Warnf("[%p] reusing the bound proxy listener with the legacy accept loop", s)
			}
		} else {
			return
		}
	}

	s.startBackground("proxy accept loop", func() {
		eh <- s.acceptLoop(s.lproxy)
	})

	if idle := s.config.ACLBackendIdleTimeout.Duration(); idle > 0 && s.config.CodisACLEnabled {
		s.startBackground("ACL connection cleanup", func() { s.sweepACLConnections(idle) })
	}
	if d := s.config.BackendPingPeriod.Duration(); d != 0 {
		s.startBackground("backend keepalive", func() {
			s.keepAlive(d)
		})
	}

	select {
	case <-s.ctx.Done():
		log.Warnf("[%p] proxy shutdown", s)
	case err := <-eh:
		if !s.IsClosed() {
			log.ErrorErrorf(err, "[%p] proxy exit on error", s)
		}
	}
}

// acceptLoop accepts client connections until the listener is closed or fails
// with a fatal error. A panic is converted into an error so the owning
// serveProxy shuts the proxy down instead of leaving a listener that looks
// healthy but accepts nothing.
func (s *Proxy) acceptLoop(l net.Listener) (err error) {
	defer utils.RecoverAsError("proxy accept loop", &err)
	for {
		c, err := s.acceptConn(l)
		if err != nil {
			return err
		}
		NewSessionWithAuthBruteforceGuard(c, s.config, s.authBruteforce).Start(s.router)
	}
}

func (s *Proxy) keepAlive(d time.Duration) {
	var ticker = time.NewTicker(max(d, time.Second))
	defer ticker.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
			s.router.KeepAlive()
		}
	}
}

// acceptErrorRetryable classifies accept failures without the deprecated
// net.Error.Temporary. A closed listener (or a canceled proxy) is fatal so
// serveProxy can exit; resource exhaustion, interrupted accepts, accept
// timeouts and connections aborted before accept completed are transient and
// retried with backoff.
func acceptErrorRetryable(err error) bool {
	switch {
	case err == nil:
		return false
	case stderrors.Is(err, net.ErrClosed), stderrors.Is(err, context.Canceled):
		return false
	case stderrors.Is(err, syscall.EINTR):
		return true
	case stderrors.Is(err, syscall.EMFILE), stderrors.Is(err, syscall.ENFILE),
		stderrors.Is(err, syscall.ENOBUFS), stderrors.Is(err, syscall.ENOMEM):
		return true
	case stderrors.Is(err, syscall.ECONNRESET), stderrors.Is(err, syscall.ECONNABORTED):
		// net.OpError has always reported these as temporary for accept.
		return true
	}
	var ne net.Error
	if stderrors.As(err, &ne) && ne.Timeout() {
		return true
	}
	return false
}

func (s *Proxy) acceptConn(l net.Listener) (net.Conn, error) {
	var delay = &DelayExp2{
		Min: 10, Max: 500,
		Unit: time.Millisecond,
	}
	for {
		c, err := l.Accept()
		if err == nil {
			return c, nil
		}
		if !acceptErrorRetryable(err) || s.IsClosed() {
			return nil, err
		}
		log.WarnErrorf(err, "[%p] proxy accept new connection failed", s)
		if !s.sleepFor(time.Duration(delay.NextValue()) * delay.Unit) {
			return nil, err
		}
	}
}

type Overview struct {
	Version string         `json:"version"`
	Compile string         `json:"compile"`
	Config  *Config        `json:"config,omitempty"`
	Model   *models.Proxy  `json:"model,omitempty"`
	Stats   *Stats         `json:"stats,omitempty"`
	Slots   []*models.Slot `json:"slots,omitempty"`
}

type Stats struct {
	SessionFailures *SessionFailures    `json:"session_failures,omitempty"`
	ACLPool         ACLPoolStats        `json:"acl_pool"`
	Pipeline        PipelineStats       `json:"pipeline"`
	Registration    *models.OnlineStats `json:"etcd_registration,omitempty"`
	Online          bool                `json:"online"`
	Closed          bool                `json:"closed"`

	Sentinels struct {
		Servers  []string            `json:"servers,omitempty"`
		Masters  map[string]string   `json:"masters,omitempty"`
		Switched bool                `json:"switched,omitempty"`
		Routes   map[int]MasterRoute `json:"routes,omitempty"`
	} `json:"sentinels"`

	Ops struct {
		Total int64 `json:"total"`
		Fails int64 `json:"fails"`
		Redis struct {
			Errors int64 `json:"errors"`
		} `json:"redis"`
		Latency *LatencyPercentiles `json:"latency,omitempty"`
		QPS     int64               `json:"qps"`
		Cmd     []*OpStats          `json:"cmd,omitempty"`
	} `json:"ops"`

	Sessions struct {
		Total int64 `json:"total"`
		Alive int64 `json:"alive"`
	} `json:"sessions"`

	Rusage struct {
		Now string       `json:"now"`
		CPU float64      `json:"cpu"`
		Mem int64        `json:"mem"`
		Raw *utils.Usage `json:"raw,omitempty"`
	} `json:"rusage"`

	Backend struct {
		PrimaryOnly bool `json:"primary_only"`
	} `json:"backend"`

	CacheUsage            *CacheUsage              `json:"cache_usage,omitempty"`
	HotKeyCache           *HotKeyCacheStats        `json:"hot_key_cache,omitempty"`
	SessionAuthBruteforce *AuthBruteforceStats     `json:"session_auth_bruteforce,omitempty"`
	ACLAuthEnabled        *bool                    `json:"acl_auth_enabled,omitempty"`
	ACLRevision           *int64                   `json:"acl_revision,omitempty"`
	AutoCacheProcess      string                   `json:"auto_cache_process,omitempty"`
	AutoCacheBlockedUntil int64                    `json:"auto_cache_blocked_until_ms,omitempty"`
	BroadcastDashboard    *string                  `json:"broadcast_dashboard,omitempty"`
	Policies              map[string]PolicyVersion `json:"policies,omitempty"`
	QPSLimit              *QPSLimitStats           `json:"qps_limit,omitempty"`
	Mirror                *MirrorStats             `json:"mirror,omitempty"`

	Runtime *RuntimeStats `json:"runtime,omitempty"`
}

type RuntimeStats struct {
	General struct {
		Alloc   uint64 `json:"alloc"`
		Sys     uint64 `json:"sys"`
		Lookups uint64 `json:"lookups"`
		Mallocs uint64 `json:"mallocs"`
		Frees   uint64 `json:"frees"`
	} `json:"general"`

	Heap struct {
		Alloc   uint64 `json:"alloc"`
		Sys     uint64 `json:"sys"`
		Idle    uint64 `json:"idle"`
		Inuse   uint64 `json:"inuse"`
		Objects uint64 `json:"objects"`
	} `json:"heap"`

	GC struct {
		Num          uint32  `json:"num"`
		CPUFraction  float64 `json:"cpu_fraction"`
		TotalPauseMs uint64  `json:"total_pausems"`
	} `json:"gc"`

	NumProcs      int   `json:"num_procs"`
	NumGoroutines int   `json:"num_goroutines"`
	NumCgoCall    int64 `json:"num_cgo_call"`
	MemOffheap    int64 `json:"mem_offheap"`
}

type StatsFlags uint32

func (s StatsFlags) HasBit(m StatsFlags) bool {
	return (s & m) != 0
}

const (
	StatsCmds = StatsFlags(1 << iota)
	StatsSlots
	StatsRuntime

	StatsFull = StatsFlags(^uint32(0))
)

func (s *Proxy) Overview(flags StatsFlags) *Overview {
	o := &Overview{
		Version: utils.Version,
		Compile: utils.Compile,
		Config:  s.Config().Redacted(),
		Model:   s.Model(),
		Stats:   s.Stats(flags),
	}
	if flags.HasBit(StatsSlots) {
		o.Slots = s.Slots()
	}
	return o
}

func (s *Proxy) Stats(flags StatsFlags) *Stats {
	stats := &Stats{}
	stats.Online = s.IsOnline()
	stats.Closed = s.IsClosed()
	if reporter, ok := s.registry().(models.OnlineReporter); ok {
		stats.Registration = reporter.OnlineStats()
	}

	servers, masters := s.GetSentinels()
	if servers != nil {
		stats.Sentinels.Servers = servers
	}
	if masters != nil {
		stats.Sentinels.Masters = make(map[string]string)
		for gid, addr := range masters {
			stats.Sentinels.Masters[strconv.Itoa(gid)] = addr
		}
	}
	stats.Sentinels.Switched = s.HasSwitched()
	stats.Sentinels.Routes = s.router.masterRoutes()
	failures := s.router.failures.snapshot()
	stats.SessionFailures = &failures
	stats.Pipeline = s.router.pipeline.snapshot(s.router.config)
	stats.ACLPool = s.router.aclPools.stats(s.router.config)

	stats.Ops.Total = OpTotal()
	stats.Ops.Fails = OpFails()
	stats.Ops.Redis.Errors = OpRedisErrors()
	stats.Ops.QPS = OpQPS()
	if s.router != nil {
		stats.Ops.Latency = s.router.latency.summary(time.Now())
	}

	if flags.HasBit(StatsCmds) {
		stats.Ops.Cmd = GetOpStatsAll()
	}

	stats.Sessions.Total, stats.Sessions.Alive = s.router.sessions.registry.counts()

	if u := GetSysUsage(); u != nil {
		stats.Rusage.Now = u.Now.String()
		stats.Rusage.CPU = u.CPU
		stats.Rusage.Mem = u.MemTotal()
		stats.Rusage.Raw = u.Usage
	}

	stats.Backend.PrimaryOnly = s.Config().BackendPrimaryOnly
	if hotKeyCache := s.router.hotKeyCache.Stats(); hotKeyCache.Visible() {
		stats.HotKeyCache = &hotKeyCache
		stats.CacheUsage = s.router.hotKeyCache.usage()
	}
	if authBruteforce := s.authBruteforce.Stats(); authBruteforce.Visible() {
		stats.SessionAuthBruteforce = &authBruteforce
	}
	stats.ACLAuthEnabled = new(bool)
	if acl := s.router.ACLSnapshot(); acl != nil {
		*stats.ACLAuthEnabled = s.Config().CodisACLEnabled && acl.Enabled
		revision := acl.Revision
		stats.ACLRevision = &revision
	} else {
		stats.ACLRevision = new(int64)
	}
	if r := s.router.hotKeyCacheBroadcast; r != nil && r.enabled {
		r.mu.RLock()
		addr := r.topomAdminAddr
		r.mu.RUnlock()
		stats.BroadcastDashboard = &addr
	}
	stats.Policies = s.router.policyVersions()
	if s.router.hotKeyCache.auto.Load() != nil {
		stats.AutoCacheProcess = s.model.StartTime
		stats.AutoCacheBlockedUntil = s.router.hotKeyCache.autoBlocked.Load()
	}
	if qpsLimit := s.router.qpsLimiter.Stats(); qpsLimit.Visible() {
		stats.QPSLimit = &qpsLimit
	}
	if s.router.mirror != nil {
		if mirror := s.router.mirror.Stats(flags.HasBit(StatsCmds)); mirror.Visible() {
			stats.Mirror = mirror
		}
	}

	if flags.HasBit(StatsRuntime) {
		stats.Runtime = &RuntimeStats{}
		readRuntimeStats(stats.Runtime)
		stats.Runtime.NumProcs = runtime.GOMAXPROCS(0)
		stats.Runtime.NumGoroutines = runtime.NumGoroutine()
		stats.Runtime.NumCgoCall = runtime.NumCgoCall()
		stats.Runtime.MemOffheap = unsafe2.OffheapBytes()
	}
	return stats
}

// runtimeMetricNames lists the runtime/metrics samples that replace
// runtime.ReadMemStats. ReadMemStats stops the world, and the 1s metrics
// reporters plus the /proxy and /proxy/stats endpoints used to trigger that
// pause periodically; runtime/metrics.Read reads the same counters without a
// stop-the-world.
var runtimeMetricNames = [...]string{
	"/memory/classes/heap/objects:bytes",
	"/memory/classes/heap/free:bytes",
	"/memory/classes/heap/unused:bytes",
	"/memory/classes/heap/released:bytes",
	"/memory/classes/heap/stacks:bytes",
	"/memory/classes/total:bytes",
	"/gc/heap/objects:objects",
	"/gc/heap/allocs:objects",
	"/gc/heap/frees:objects",
	"/gc/cycles/total:gc-cycles",
	"/sched/pauses/total/gc:seconds",
	"/cpu/classes/gc/total:cpu-seconds",
	"/cpu/classes/total:cpu-seconds",
}

// These indices must stay in sync with runtimeMetricNames.
const (
	runtimeMetricHeapObjectsBytes = iota
	runtimeMetricHeapFreeBytes
	runtimeMetricHeapUnusedBytes
	runtimeMetricHeapReleasedBytes
	runtimeMetricHeapStacksBytes
	runtimeMetricTotalBytes
	runtimeMetricHeapObjectCount
	runtimeMetricAllocsObjects
	runtimeMetricFreesObjects
	runtimeMetricGCCycles
	runtimeMetricGCPauseSeconds
	runtimeMetricGCCPUSeconds
	runtimeMetricTotalCPUSeconds
)

// runtimeMetricSamplesPool reuses the sample slice for consecutive Stats
// calls: metrics.Read needs one sample per metric, Stats can be called from
// several goroutines (reporters, admin endpoints) and the same slice must not
// be shared between them.
var runtimeMetricSamplesPool = sync.Pool{
	New: func() any { return make([]metrics.Sample, len(runtimeMetricNames)) },
}

func runtimeMetricUint64(samples []metrics.Sample, index int) uint64 {
	if samples[index].Value.Kind() != metrics.KindUint64 {
		return 0
	}
	return samples[index].Value.Uint64()
}

func runtimeMetricFloat64(samples []metrics.Sample, index int) float64 {
	switch samples[index].Value.Kind() {
	case metrics.KindFloat64:
		return samples[index].Value.Float64()
	case metrics.KindUint64:
		return float64(samples[index].Value.Uint64())
	default:
		return 0
	}
}

// gcPauseSeconds sums the /sched/pauses/total/gc:seconds histogram. The
// runtime only keeps the bucket counts, so the total is recovered from bucket
// midpoints: the result is within the histogram's bucket resolution (1/64
// relative) of the exact cumulative pause time.
//
// The first and last buckets are unbounded. An unbounded bucket must be
// estimated from its single finite bound: multiplying a count by -Inf (the
// lower bound of the underflow bucket) would turn the whole total into -Inf
// and poison GC.TotalPauseMs. Pause durations are non-negative, so the
// underflow bucket contributes its finite upper bound and the overflow bucket
// its finite lower bound; a bucket unbounded on both sides is skipped.
func gcPauseSeconds(h *metrics.Float64Histogram) float64 {
	var total float64
	for i, count := range h.Counts {
		if count == 0 {
			continue
		}
		lo, hi := h.Buckets[i], h.Buckets[i+1]
		loInf, hiInf := math.IsInf(lo, -1), math.IsInf(hi, 1)
		switch {
		case loInf && hiInf:
			continue
		case loInf:
			total += float64(count) * hi
		case hiInf:
			total += float64(count) * lo
		default:
			total += float64(count) * (lo + hi) / 2
		}
	}
	return total
}

// readRuntimeStats fills the memory fields of dst from runtime/metrics. Field
// mapping (see runtimeMetricNames for the sample list):
//
//	General.Alloc, Heap.Alloc  <- /memory/classes/heap/objects:bytes
//	General.Sys                <- /memory/classes/total:bytes
//	Heap.Sys                   <- heap objects+free+unused+released+stacks
//	Heap.Idle                  <- heap free+unused+released
//	Heap.Inuse                 <- heap objects+stacks
//	Heap.Objects               <- /gc/heap/objects:objects
//	General.Mallocs/Frees      <- /gc/heap/{allocs,frees}:objects
//	GC.Num                     <- /gc/cycles/total:gc-cycles
//	GC.TotalPauseMs            <- sum of /sched/pauses/total/gc:seconds
//	GC.CPUFraction             <- gc cpu-seconds / total cpu-seconds
//
// The values are live counters, while ReadMemStats reported the snapshot of
// the last completed GC cycle, so a few fields (Mallocs, Frees, the heap
// class sums) can be a handful of allocations ahead of the old numbers. They
// measure the same thing. General.Lookups has no runtime/metrics equivalent
// (it counts pointer lookups performed while marking) and stays 0.
func readRuntimeStats(dst *RuntimeStats) {
	samples := runtimeMetricSamplesPool.Get().([]metrics.Sample)
	defer runtimeMetricSamplesPool.Put(samples)

	if cap(samples) < len(runtimeMetricNames) {
		samples = make([]metrics.Sample, len(runtimeMetricNames))
	}
	samples = samples[:len(runtimeMetricNames)]
	for i, name := range runtimeMetricNames {
		samples[i].Name = name
	}
	metrics.Read(samples)

	objects := runtimeMetricUint64(samples, runtimeMetricHeapObjectsBytes)
	free := runtimeMetricUint64(samples, runtimeMetricHeapFreeBytes)
	unused := runtimeMetricUint64(samples, runtimeMetricHeapUnusedBytes)
	released := runtimeMetricUint64(samples, runtimeMetricHeapReleasedBytes)
	stacks := runtimeMetricUint64(samples, runtimeMetricHeapStacksBytes)

	dst.General.Alloc = objects
	dst.General.Sys = runtimeMetricUint64(samples, runtimeMetricTotalBytes)
	dst.General.Mallocs = runtimeMetricUint64(samples, runtimeMetricAllocsObjects)
	dst.General.Frees = runtimeMetricUint64(samples, runtimeMetricFreesObjects)

	dst.Heap.Alloc = objects
	dst.Heap.Sys = objects + free + unused + released + stacks
	dst.Heap.Idle = free + unused + released
	dst.Heap.Inuse = objects + stacks
	dst.Heap.Objects = runtimeMetricUint64(samples, runtimeMetricHeapObjectCount)

	dst.GC.Num = uint32(runtimeMetricUint64(samples, runtimeMetricGCCycles))
	if v := samples[runtimeMetricGCPauseSeconds].Value; v.Kind() == metrics.KindFloat64Histogram {
		dst.GC.TotalPauseMs = uint64(gcPauseSeconds(v.Float64Histogram()) * 1000)
	}
	if total := runtimeMetricFloat64(samples, runtimeMetricTotalCPUSeconds); total > 0 {
		dst.GC.CPUFraction = runtimeMetricFloat64(samples, runtimeMetricGCCPUSeconds) / total
	}
}

// applyProxyMemoryLimit wires the optional proxy_memory_limit option to
// debug.SetMemoryLimit. It is a no-op unless the option is configured, so the
// Go runtime keeps its default (unlimited) soft limit and GOGC tuning stays
// with the operator. It returns the previous limit and whether it changed it.
func applyProxyMemoryLimit(config *Config) (int64, bool) {
	if config == nil || config.ProxyMemoryLimit <= 0 {
		return 0, false
	}
	return debug.SetMemoryLimit(config.ProxyMemoryLimit.Int64()), true
}
