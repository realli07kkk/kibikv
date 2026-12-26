// Copyright 2016 CodisLabs. All Rights Reserved.
// Licensed under the MIT (MIT-LICENSE.txt) license.

package topom

import (
	"container/list"
	stderrors "errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/realli07kkk/kibikv/pkg/alert"
	"github.com/realli07kkk/kibikv/pkg/audit"
	"github.com/realli07kkk/kibikv/pkg/backup"
	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/internal/masterprobe"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/ops"
	"github.com/realli07kkk/kibikv/pkg/route"
	"github.com/realli07kkk/kibikv/pkg/telemetry"
	"github.com/realli07kkk/kibikv/pkg/utils"
	"github.com/realli07kkk/kibikv/pkg/utils/errors"
	"github.com/realli07kkk/kibikv/pkg/utils/log"
	"github.com/realli07kkk/kibikv/pkg/utils/redis"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
	"github.com/realli07kkk/kibikv/pkg/utils/sync2/atomic2"
	"github.com/realli07kkk/kibikv/pkg/utils/tlsconfig"
)

// Lock ordering (single, acyclic):
//
//	syncWorker (仅复制调度器) → topoWriteMu → mu → cache.hooks
//
// topoWriteMu serializes topology writes only: slot, group, proxy and sentinel
// mutations of the persistent topology, and the sentinel-driven master switch
// (SwitchMasters) that rewrites a group. It is always acquired before mu and is
// never taken by a reader, by a stats collection, by RDB analysis, by PITR, by
// the data-integration console or by the slot-migration loop, so a slow
// topology write never blocks those and they never serialize behind it.
//
// mu is the state mutex of the object: it guards the mutable cache, the stats
// maps, ha.masters, aclSync, online/closed and topology publication. Route
// dispatch keeps topoWriteMu and reserves the affected groups while releasing
// mu for journal writes and network I/O. Recheck the snapshot before commit.
// Sentinel 别名探测期间同时释放 mu 与 topoWriteMu，复核监控实例、组版本和主库事实后再提交。
//
// The per-context ctx.hosts mutex (context.go) is leaf-level and is never held
// while acquiring either Topom mutex.
//
// Readers of the read-only APIs (Stats, Slots, Overview, GetACL,
// hotKeyCacheFanoutTargets, shardTopologySnapshot) take no mutex at all: they
// load the immutable snapshot published in topo/statsView with one atomic load.
type Topom struct {
	managed        *managedRuntime
	proxyTransport rpc.ProxyTransport
	peerTLSMu      sync.Mutex
	verifier       *consoleauth.Verifier
	audit          *audit.Log
	alerts         atomic.Pointer[alert.Engine]
	history        historyCollector
	otel           *telemetry.Provider
	observations   coreMetrics
	tasks          atomic.Pointer[ops.Queue]
	backups        atomic.Pointer[backup.Manager]
	taskSlots      slotObservation
	// topoWriteMu serializes topology writes; see the lock ordering above.
	topoWriteMu sync.Mutex
	// 复制调度器一次只处理一个动作。补写结果与执行新动作互斥，
	// 该锁只在进入调度器时获取，先于 topoWriteMu 和 mu。
	syncWorker struct {
		sync.Mutex
		pending *syncResult
	}
	// 登记与检查均持有 mu，迁移批次退出时可无锁归还计数。
	groupOps [models.MaxGroupId + 1]struct {
		migrating  atomic.Int32
		syncing    bool
		publishing bool
		version    uint64
		syncSeq    uint64 // 同组下一次进入 syncing 时递增，独立于路由和排队元数据
	}
	broadcast   broadcastQueue
	trace       traceControl
	traffic     trafficControl
	pace        atomic.Pointer[paceState]
	lastBalance atomic.Pointer[balanceBaseline]

	capabilityMu    sync.Mutex
	failoverMu      sync.Mutex
	failoverTickets map[int]*failoverTicket

	balanceMu      sync.Mutex
	balanceTickets map[string]*balanceTicket
	serverLogMu    sync.Mutex
	slotInspectMu  sync.Mutex
	slotControlMu  sync.Mutex
	valkeyParamMu  sync.Mutex
	functionMu     sync.Mutex
	slotWarnings   atomic.Pointer[slotWarnings]
	cacheRulesMu   sync.Mutex
	cacheTicketKey [32]byte
	latencyMu      sync.Mutex
	qpsWriteMu     sync.Mutex
	policyWriteMu  sync.Mutex
	aclWriteMu     sync.Mutex
	aclInspection  atomic.Pointer[aclInspection]
	qpsProbe       struct {
		sync.Mutex
		snap   *topoSnapshot
		at     time.Time
		status string
	}

	mu sync.Mutex

	// topo is the published immutable topology snapshot read by the lock-free
	// read APIs. It is rebuilt and swapped while mu is held
	// (publishTopoSnapshot), so a reader always observes a complete topology.
	topo atomic.Pointer[topoSnapshot]

	// statsView is the published immutable view of the collected stats;
	// publishStatsView rebuilds it while mu is held.
	statsView atomic.Pointer[statsSnapshot]

	// closedFlag and onlineFlag mirror closed/online for readers that must not
	// take mu (the HTTP layer, IsClosed/IsOnline, the read-only APIs). They are
	// always written under mu, in the same critical section as the field they
	// mirror, so a lock-free reader sees either the old or the new state and
	// can never observe an online topom as closed or vice versa.
	closedFlag atomic.Bool
	onlineFlag atomic.Bool

	xauth string
	model *models.Topom
	store *models.Store
	// lock is the persistent topom lock this process holds, nil while the
	// topom is not online. It is guarded by mu.
	lock *models.LockOwnership
	// dispatchSeq is the per-process D4 dispatch counter. It is incremented
	// once for every new FillSlots dispatch intent (including Prepared, the
	// timeout rollback to Preparing, Migrating, Finished and the group-only
	// GroupPromote resync) and guarded by mu. It starts at 0; the first
	// stamped intent is 1.
	dispatchSeq         int64
	lockRevision        atomic.Int64
	pendingSlotCount    atomic.Int64
	recoveryBusy        atomic.Bool
	operationMu         sync.Mutex
	operations          atomic.Pointer[ops.Ledger]
	operationsUncertain atomic.Bool
	routeJournal        atomic.Pointer[route.Journal]
	stoppedProxies      map[string]string // mu 保护，仅保留本次持锁期间核实过的 token -> 进程凭证摘要
	journalUncertain    atomic.Bool
	pendingSlots        []int
	slotBatchUncertain  bool
	cache               struct {
		hooks list.List
		slots []*models.SlotMapping
		group map[int]*models.Group
		proxy map[string]*models.Proxy

		sentinel *models.Sentinel
		acl      *models.ACL

		proxyQPSLimit *models.ProxyQPSLimit
		policies      policyBook
	}
	aclSync struct {
		pending   pendingACLUsers
		lastApply ACLApplyStatus
		proxies   map[string]aclProxyResult
	}

	exit struct {
		C chan struct{}
	}

	// bg tracks the periodic background tasks. Close cancels them through
	// exit.C and waits before closing the stores they use.
	bg        sync.WaitGroup
	closeDone chan struct{}

	config *Config
	online bool
	closed bool

	ladmin net.Listener

	action struct {
		redisp *redis.Pool

		interval atomic2.Int64
		disabled atomic2.Bool

		progress struct {
			status atomic.Value
		}
		executor atomic2.Int64
	}

	stats struct {
		publishProbes  chan struct{}
		deferredProbes atomic.Uint64
		skippedProbes  atomic.Uint64
		probeBatches   atomic.Uint64
		probeNetworkNS atomic.Uint64
		probePublishNS atomic.Uint64
		poolMu         sync.Mutex
		live           map[string]*statsMember
		retired        map[string]bool
		redisp         *redis.Pool

		servers map[string]*RedisStats
		proxies map[string]*ProxyStats

		// 精简 INFO 省略内存上限时才使用，进程身份和取样时间一起受 poolMu 保护。
		maxmemory map[string]maxmemorySample

		// collecting marks the servers whose collection from an earlier cycle
		// is still running, so a hung node cannot stack one goroutine per
		// refresh cycle. Guarded by stats.poolMu.
		collecting map[string]bool

		// clients keeps the warm per-server connection used by the periodic
		// collection; see collectRedisStats. Guarded by stats.poolMu.
		clients map[string]*redis.Client
	}

	rdbAnalysis *RDBAnalysisManager
	pitr        *PitrManager
	// dataMigration supervises the kibikv-shake worker processes of the data
	// integration console; like the other managers it is process-local.
	dataMigration *DataMigrationManager

	ha sentinelController
}

var ErrClosedTopom = errors.New("use of closed topom")

func New(client models.Client, config *Config) (*Topom, error) {
	return newTopom(client, config, nil)
}

func newTopom(client models.Client, config *Config, managed *managedRuntime) (*Topom, error) {
	if err := config.Validate(); err != nil {
		return nil, errors.Trace(err)
	}
	if err := models.ValidateProduct(config.ProductName); err != nil {
		return nil, errors.Trace(err)
	}
	if config.BackendTLS().Enabled() || config.SentinelTLS().Enabled() {
		copy := *config
		if err := copy.Outbound.Prepare(); err != nil {
			return nil, err
		}
		config = &copy
	}
	s := &Topom{managed: managed}
	if config.ConsoleGatewayKeyFile != "" {
		key, e := consoleauth.LoadKey(config.ConsoleGatewayKeyFile)
		if e != nil {
			return nil, e
		}
		s.verifier = &consoleauth.Verifier{Root: key, Product: config.ProductName}
		if managed != nil {
			s.verifier.Root = key.ForCluster(managed.ID, managed.Generation)
			s.verifier.Product = managed.ID
			s.proxyTransport = rpc.NewProxyTransport(managed.ProxyTLS)
		}
	}
	s.config = config
	s.exit.C = make(chan struct{})
	s.closeDone = make(chan struct{})
	s.action.redisp = redis.NewPoolWithAuthIdentity(config.BackendAuthIdentity(), config.MigrationTimeout.Duration())
	s.action.progress.status.Store("")

	s.ha.probe = masterprobe.New()
	s.ha.redisp = redis.NewPoolWithAuthIdentity(redis.RedisAuthIdentity{TLS: config.SentinelTLS()}, time.Second*5)

	s.model = &models.Topom{
		StartTime: time.Now().String(),
		// One owner id per process start: retries of Start on this instance
		// must recover the same lock, while a restart is a new owner.
		OwnerID: uuid.NewString(),
	}
	s.model.ProductName = config.ProductName
	s.model.Pid = os.Getpid()
	s.model.Pwd, _ = os.Getwd()
	if b, err := exec.Command("uname", "-a").Output(); err != nil {
		log.WarnErrorf(err, "run command uname failed")
	} else {
		s.model.Sys = strings.TrimSpace(string(b))
	}
	s.store = models.NewStore(client, config.ProductName)

	s.stats.redisp = redis.NewPoolWithAuthIdentity(config.BackendAuthIdentity(), time.Second*5)
	s.stats.servers = make(map[string]*RedisStats)
	s.stats.proxies = make(map[string]*ProxyStats)
	s.stats.maxmemory = make(map[string]maxmemorySample)
	s.stats.collecting = make(map[string]bool)
	s.stats.retired = make(map[string]bool)
	s.stats.clients = make(map[string]*redis.Client)
	s.stats.publishProbes = make(chan struct{}, 4)
	// Publish the empty stats view so Stats() never has to fall back to a nil
	// view (its JSON shape must stay "{}" instead of "null").
	s.publishStatsView()
	s.rdbAnalysis = NewRDBAnalysisManager(config)
	s.pitr = NewPitrManager(config)
	s.pitr.topom = s
	s.dataMigration = newDataMigrationManager(config, s)

	if managed != nil {
		s.model.ClusterID = managed.ID
		s.model.Generation = managed.Generation
		s.model.AdminAddr = managed.AdminAddr + "/clusters/" + managed.Name
		s.model.TLS = managed.TLS
		s.model.Token = rpc.NewToken(managed.Name, managed.AdminAddr)
		s.xauth = rpc.NewXAuth(managed.Name)
	} else if err := s.setup(config); err != nil {
		s.Close()
		return nil, err
	}

	s.audit = audit.Open(config.Settings, config.ProductName, "dashboard/"+s.model.AdminAddr)
	var provider *telemetry.Provider
	var err error
	if managed == nil {
		provider, err = telemetry.Open("core", config.ProductName, s.collectTelemetry)
	} else {
		provider, err = managed.NodeTelemetry.OpenCluster(managed.Name, managed.ID, managed.Generation, s.collectTelemetry)
	}
	if err != nil {
		s.Close()
		return nil, err
	}
	s.otel = provider
	if c, ok := s.store.Client().(telemetry.RPCObserver); ok && provider.MetricsEnabled() {
		c.SetRPCObserver(s.observations.rpc.Observe)
	}
	log.Warnf("create new topom:\n%s", s.model.Encode())

	if managed == nil {
		go s.serveAdmin()
	}

	return s, nil
}

func (s *Topom) setup(config *Config) error {
	secure, status, err := config.Files.Server()
	if err != nil {
		return err
	}
	s.model.TLS = status
	if l, err := net.Listen("tcp", config.AdminAddr); err != nil {
		return errors.Trace(err)
	} else {
		s.ladmin = tlsconfig.Listener(l, secure)

		x, err := utils.ReplaceUnspecifiedIP("tcp", l.Addr().String(), s.config.HostAdmin)
		if err != nil {
			return err
		}
		s.model.AdminAddr = x
	}

	s.model.Token = rpc.NewToken(
		config.ProductName,
		s.ladmin.Addr().String(),
	)
	s.xauth = rpc.NewXAuth(config.ProductName)

	return nil
}

// BeginShutdown 在共享节点退出时先撤销新操作与外部发令资格。
// 不等待拓扑锁或网络，调用者仍须用 Close 释放持久锁、连接与本地资源。
func (s *Topom) BeginShutdown() { s.closedFlag.Store(true) }

// Close stops the topom. It is idempotent and must not be called from a
// registered background task. Periodic tasks stop before their Redis pools and
// coordinator store are closed; concurrent Close callers wait for the same
// cleanup to finish.
func (s *Topom) Close() error {
	s.mu.Lock()
	if s.closed {
		done := s.closeDone
		s.mu.Unlock()
		<-done
		return nil
	}
	s.closed = true
	s.BeginShutdown()
	defer close(s.closeDone)
	defer s.otel.Close()
	defer s.proxyTransport.CloseIdleConnections()
	close(s.exit.C)

	if s.ladmin != nil {
		s.ladmin.Close()
	}
	s.ha.stop()
	if s.ha.probe != nil {
		s.ha.probe.Close()
	}
	if s.rdbAnalysis != nil {
		s.rdbAnalysis.Close()
	}
	if s.pitr != nil {
		s.pitr.Close()
	}
	if s.dataMigration != nil {
		s.dataMigration.Close()
	}
	s.mu.Unlock()

	// Periodic functions may need s.mu and their stores while an in-flight
	// tick finishes, so release both only after they have exited.
	if q := s.tasks.Load(); q != nil {
		q.Stop()
	}
	if m := s.backups.Load(); m != nil {
		m.Close()
	}
	s.bg.Wait()
	s.audit.Close()

	s.mu.Lock()
	defer s.mu.Unlock()
	s.stats.poolMu.Lock()
	for addr, c := range s.stats.clients {
		c.Close()
		delete(s.stats.clients, addr)
	}
	s.stats.poolMu.Unlock()
	for _, p := range []*redis.Pool{
		s.action.redisp, s.stats.redisp, s.ha.redisp,
	} {
		if p != nil {
			p.Close()
		}
	}

	var err error
	if e := s.releaseLock(); e != nil {
		switch {
		case stderrors.Is(e, models.ErrLockGone), stderrors.Is(e, models.ErrLockOwnershipChanged):
			// The lock was already removed by the operator or replaced by a
			// successor; the shutdown itself is complete.
			log.WarnErrorf(e, "store: release lock of %s skipped", s.config.ProductName)
		default:
			log.ErrorErrorf(e, "store: release lock of %s failed", s.config.ProductName)
			err = errors.Errorf("store: release lock of %s failed: %w", s.config.ProductName, e)
		}
	}
	if c, ok := s.store.Client().(telemetry.RPCObserver); ok && s.otel.MetricsEnabled() {
		c.SetRPCObserver(nil)
	}
	s.store.Close()
	return err
}

// releaseLock deletes the persistent lock this process holds and forgets the
// ownership. Callers must hold s.mu; Close calls it after the background tasks
// have exited and before the store is closed.
func (s *Topom) releaseLock() error {
	owner := s.lock
	if owner == nil {
		return nil
	}
	s.lock = nil
	s.online = false
	s.onlineFlag.Store(false)
	s.lockRevision.Store(0)
	s.observations.lockConfirmed.Store(0)
	return s.store.ReleaseLock(owner)
}

var ErrInitialization = errors.New("topology initialization failed after acquiring lock")

func (s *Topom) Start(routines bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closedFlag.Load() {
		return ErrClosedTopom
	}
	if s.online {
		return nil
	} else {
		owner, err := s.store.AcquireLock(s.model)
		if err != nil {
			s.observations.lockAcquireFailures.Add(1)
			log.ErrorErrorf(err, "store: acquire lock of %s failed", s.config.ProductName)
			return errors.Errorf("store: acquire lock of %s failed: %w", s.config.ProductName, err)
		}
		// Ownership is recorded before anything becomes reachable, so a
		// failure below can always clean up with this revision.
		s.lock = owner
		s.online = true
		s.lockRevision.Store(owner.CreateRevision)
		s.observations.lockConfirmed.Store(1)
		if c, ok := s.store.Client().(models.CoreWriter); ok {
			c.BindCore(s.config.ProductName, owner.CreateRevision)
		} else if c, ok := s.store.Client().(models.DashboardWriter); ok {
			c.BindDashboard(s.config.ProductName, owner.CreateRevision)
		}
		// 每个持锁期从空缓存开始。初始化成功前，只允许锁内加载数据。
		s.dirtyCacheAll()
		s.topo.Store(nil)
	}

	// 建锁和加载状态可能跨过共享节点的停止边界。只凭刚取得的版本释放本轮锁。
	var err error
	if s.closedFlag.Load() {
		err = ErrClosedTopom
	} else {
		err = s.loadPendingSlots()
	}
	if err == nil {
		err = s.loadRouteJournal()
	}
	if err == nil {
		err = s.loadOperations()
	}
	if err == nil {
		err = s.loadPendingACL()
	}
	if err == nil {
		err = s.loadPace()
	}
	var ctx *context
	if err == nil && routines {
		ctx, err = s.newContext()
		if err == nil {
			err = s.failInterruptedSyncActions(ctx)
		}
	}
	if err == nil && s.closedFlag.Load() {
		err = ErrClosedTopom
	}
	if err != nil {
		s.topo.Store(nil)
		releaseErr := s.releaseLock()
		return errors.Errorf("%w: %w", ErrInitialization, stderrors.Join(err, releaseErr))
	}
	if s.config.AlertsEnabled && !s.closedFlag.Load() {
		engine, e := alert.OpenWithLinks(s.config.AlertDirectory, s.config.ProductName, s.config.HistoryPeriod.Duration(), s.config.AlertChannels, s.config.alertLinks())
		if e != nil {
			log.Warnf("alert store unavailable, check local storage and configuration")
		} else {
			s.alerts.Store(engine)
			if routines && !s.closedFlag.Load() {
				s.bg.Go(func() { engine.Run(s.exit.C) })
			}
		}
	}
	if s.config.TasksEnabled && !s.closedFlag.Load() {
		var q *ops.Queue
		var e error
		if s.managed != nil {
			owner := ops.OwnerKey{ID: s.managed.ClusterIdentity, Key: s.verifier.Root}
			q, e = ops.OpenOwned(s.config.TasksDirectory, s.config.TasksParallel, s.runTask, s.taskNotification, owner)
		} else {
			q, e = ops.Open(s.config.TasksDirectory, s.config.ProductName, s.config.TasksParallel, s.runTask, s.taskNotification)
		}
		if e != nil {
			log.Warnf("task store unavailable, check local storage and configuration")
		} else {
			q.SetRecorder(s.recordTask)
			s.tasks.Store(q)
		}
	}
	if s.config.BackupEnabled && !s.closedFlag.Load() {
		s.openBackups()
	}
	// 文件加载过程中若已停止，由 Close 在后台资源退出后释放锁。
	if s.closedFlag.Load() {
		return ErrClosedTopom
	}
	s.onlineFlag.Store(true)
	if !routines {
		return nil
	}
	if s.config.HistoryEnabled || s.config.AlertsEnabled || s.otel.MetricsEnabled() {
		s.startPeriodic("monitoring history", s.monitorPeriod(), func() { s.captureHistory(time.Now()) })
	}
	if q := s.tasks.Load(); q != nil {
		s.startPeriodic("operations tasks", time.Second, func() { now := time.Now().Unix(); q.Observe(s.taskObservations(now), now); q.Tick(now) })
	}
	if m := s.backups.Load(); m != nil {
		s.startPeriodic("backup schedule", 15*time.Second, func() { m.Tick(time.Now().Unix()) })
	}
	s.rewatchSentinels(ctx.sentinel.Servers)
	s.startPeriodic("managed ACL inspection", time.Minute, s.refreshACLInspection)
	s.startPeriodic("resume promotions", 5*time.Second, s.resumePromotions)
	s.startPeriodic("migration pacing", 5*time.Second, s.refreshPace)
	s.startPeriodic("replica routing samples", 3*time.Second, s.sendReplicaSamples)
	s.startPeriodic("automatic cache leases", 3*time.Second, s.renewAutoCache)
	s.startPeriodic("reconcile slot assignments", time.Second, s.retryPendingSlots)
	s.startPeriodic("reconcile stable routes", 5*time.Second, s.reconcileRoutes)

	period := s.statsRefreshPeriod()
	timeout := s.statsCollectTimeout()

	s.startPeriodic("topom redis stats refresh", period, func() {
		w, _ := s.RefreshRedisStats(timeout)
		if w != nil {
			w.Wait()
		}
	})

	s.startPeriodic("topom proxy stats refresh", period, func() {
		w, _ := s.RefreshProxyStats(timeout)
		if w != nil {
			w.Wait()
		}
	})

	s.startPeriodic("topom slot action", time.Second, func() {
		if err := s.ProcessSlotAction(); err != nil {
			log.WarnErrorf(err, "process slot action failed")
			s.sleepFor(time.Second * 5)
		}
	})

	s.startPeriodic("topom sync action", time.Second, func() {
		if err := s.ProcessSyncAction(); err != nil {
			log.WarnErrorf(err, "process sync action failed")
			s.sleepFor(time.Second * 5)
		}
	})

	return nil
}

// startPeriodic registers a periodic task with the topom lifecycle. Callers
// must hold s.mu or run before the topom is closed, so no task is added while
// Close is waiting.
func (s *Topom) startPeriodic(scope string, period time.Duration, fn func()) {
	if s.closedFlag.Load() {
		return
	}
	s.bg.Add(1)
	go func() {
		defer s.bg.Done()
		defer utils.Recover(scope)
		s.runPeriodic(scope, period, fn)
	}()
}

// runPeriodic runs fn on a ticker until the topom is closed. The ticker is
// stopped on exit; a panic inside fn stops this loop (the state machine may be
// half applied) instead of retrying it every tick.
func (s *Topom) runPeriodic(scope string, period time.Duration, fn func()) {
	ticker := time.NewTicker(period)
	defer ticker.Stop()
	for {
		select {
		case <-s.exit.C:
			return
		case <-ticker.C:
			if s.IsOnline() && !s.runPeriodicOnce(scope, fn) {
				return
			}
		}
	}
}

// runPeriodicOnce reports false when fn panicked and the loop must stop.
func (s *Topom) runPeriodicOnce(scope string, fn func()) (ok bool) {
	defer func() {
		if x := recover(); x != nil {
			log.Errorf("%s panic: %v\n%s", scope, x, debug.Stack())
			ok = false
		}
	}()
	fn()
	return true
}

// sleepFor waits for d, returning false if the topom shuts down first so an
// error backoff cannot delay Close.
func (s *Topom) sleepFor(d time.Duration) bool {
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

func (s *Topom) XAuth() string {
	return s.xauth
}

// statsRefreshPeriodMin is the floor of the configured stats refresh cadence,
// so a mistyped value cannot turn the periodic refresh into a busy loop.
const statsRefreshPeriodMin = 100 * time.Millisecond

// statsRefreshPeriod is the configured Core stats refresh cadence. A
// zero value (an older config file without the key) keeps the 1s default.
func (s *Topom) statsRefreshPeriod() time.Duration {
	d := s.config.StatsRefreshPeriod.Duration()
	switch {
	case d <= 0:
		return time.Second
	case d < statsRefreshPeriodMin:
		return statsRefreshPeriodMin
	default:
		return d
	}
}

// statsCollectTimeout is the per-node budget of one stats collection. It never
// drops below one second: lowering the refresh cadence for fast failover must
// not report a transiently slow but healthy node as faulty.
func (s *Topom) statsCollectTimeout() time.Duration {
	return max(s.statsRefreshPeriod(), time.Second)
}

func (s *Topom) Model() *models.Topom {
	return s.model
}

var ErrNotOnline = errors.New("topom is not online")

func (s *Topom) newContext() (*context, error) {
	if s.closedFlag.Load() {
		return nil, ErrClosedTopom
	}
	if s.online {
		if s.slotBatchUncertain {
			if c, ok := s.store.Client().(interface{ SealSlotBatch() error }); ok {
				if err := c.SealSlotBatch(); err != nil {
					return nil, errors.Errorf("seal pending slots before reload: %w", err)
				}
			}
			s.slotBatchUncertain = false
		}
		if changed, err := s.refillCache(); err != nil {
			return nil, err
		} else {
			if changed {
				// The cache just converged with the coordinator (initial load,
				// Reload, or a dirty entry re-read after a failed write):
				// republish so the lock-free readers see what the re-read
				// converged to.
				s.publishTopoSnapshot()
			}
			ctx := &context{}
			ctx.slots = s.cache.slots
			ctx.group = s.cache.group
			ctx.proxy = s.cache.proxy
			ctx.sentinel = s.cache.sentinel
			ctx.acl = s.cache.acl
			ctx.proxyQPSLimit = s.cache.proxyQPSLimit
			ctx.hosts.m = make(map[string]net.IP)
			ctx.method, _ = models.ParseForwardMethod(s.config.MigrationMethod)
			return ctx, nil
		}
	} else {
		return nil, ErrNotOnline
	}
}

// Stats renders the topology and the collected stats. It is lock-free: the
// topology comes from the published immutable snapshot and the stats from the
// published stats view, so a slow topology write cannot delay it.
func (s *Topom) Stats() (*Stats, error) {
	snap, err := s.readTopoSnapshot()
	if err != nil {
		return nil, err
	}
	view := s.readStatsView()

	stats := &Stats{}
	stats.Closed = s.closedFlag.Load()
	stats.Coordinator.LockRevision = s.lockRevision.Load()
	stats.Coordinator.SnapshotUnix = snap.publishedUnix
	stats.Coordinator.PendingSlots = s.pendingSlotCount.Load()
	stats.Coordinator.PendingDispatches = s.routeJournal.Load().PendingCount()
	stats.Coordinator.JournalUncertain = s.journalUncertain.Load()
	stats.Coordinator.DeferredProbes = s.stats.deferredProbes.Load()
	stats.Coordinator.SkippedProbes = s.stats.skippedProbes.Load()
	stats.Coordinator.ProbeBatches = s.stats.probeBatches.Load()
	stats.Coordinator.ProbeNetworkNS = s.stats.probeNetworkNS.Load()
	stats.Coordinator.ProbePublishNS = s.stats.probePublishNS.Load()
	if c, ok := s.store.Client().(models.CoordinatorReporter); ok {
		stats.Coordinator.RPC = c.CoordinatorStats()
	}

	stats.Slots = snap.slots

	stats.Group.Models = models.SortGroup(snap.group)
	stats.Group.Stats = map[string]*RedisStats{}
	for _, g := range snap.group {
		for _, x := range g.Servers {
			if v := view.servers[x.Addr]; v != nil {
				stats.Group.Stats[x.Addr] = v
			}
		}
	}

	stats.Proxy.Models = models.SortProxy(snap.proxy)
	stats.Proxy.Stats = view.proxies

	stats.SlotAction.Interval = s.action.interval.Int64()
	stats.SlotAction.Disabled = s.action.disabled.Bool()
	stats.SlotAction.Progress.Status = s.action.progress.status.Load().(string)
	stats.SlotAction.Executor = s.action.executor.Int64()

	stats.HA.Model = snap.sentinel
	stats.HA.Stats = map[string]*RedisStats{}
	for _, server := range snap.sentinel.Servers {
		if v := view.servers[server]; v != nil {
			stats.HA.Stats[server] = v
		}
	}
	stats.HA.Masters = make(map[string]string)
	for gid, addr := range view.masters {
		stats.HA.Masters[strconv.Itoa(gid)] = addr
	}
	return stats, nil
}

type Stats struct {
	Coordinator struct {
		LockRevision      int64                    `json:"lock_create_revision"`
		SnapshotUnix      int64                    `json:"snapshot_unix"`
		PendingSlots      int64                    `json:"pending_slots"`
		PendingDispatches int                      `json:"pending_dispatches"`
		JournalUncertain  bool                     `json:"journal_uncertain"`
		DeferredProbes    uint64                   `json:"deferred_probes"`
		SkippedProbes     uint64                   `json:"skipped_probes"`
		ProbeBatches      uint64                   `json:"probe_batches"`
		ProbeNetworkNS    uint64                   `json:"probe_network_ns"`
		ProbePublishNS    uint64                   `json:"probe_publish_ns"`
		RPC               *models.CoordinatorStats `json:"rpc,omitempty"`
	} `json:"coordinator"`
	Closed bool `json:"closed"`

	Slots []*models.SlotMapping `json:"slots"`

	Group struct {
		Models []*models.Group        `json:"models"`
		Stats  map[string]*RedisStats `json:"stats"`
	} `json:"group"`

	Proxy struct {
		Models []*models.Proxy        `json:"models"`
		Stats  map[string]*ProxyStats `json:"stats"`
	} `json:"proxy"`

	SlotAction struct {
		Interval int64 `json:"interval"`
		Disabled bool  `json:"disabled"`

		Progress struct {
			Status string `json:"status"`
		} `json:"progress"`

		Executor int64 `json:"executor"`
	} `json:"slot_action"`

	HA struct {
		Model   *models.Sentinel       `json:"model"`
		Stats   map[string]*RedisStats `json:"stats"`
		Masters map[string]string      `json:"masters"`
	} `json:"sentinels"`
}

func (s *Topom) Config() *Config {
	return s.config
}

// IsOnline reports whether the topom holds the product lock. It is lock-free:
// the HTTP layer and the periodic loops call it on every tick, and it must not
// queue behind a slow topology write.
func (s *Topom) IsOnline() bool {
	return s.onlineFlag.Load() && !s.closedFlag.Load()
}

// IsClosed reports whether the topom is shutting down, lock-free; see IsOnline.
func (s *Topom) IsClosed() bool {
	return s.closedFlag.Load()
}

// Done returns a channel that is closed when the topom starts shutting down.
func (s *Topom) Done() <-chan struct{} {
	return s.exit.C
}

func (s *Topom) GetSlotActionInterval() int {
	return s.action.interval.AsInt()
}

func (s *Topom) SetSlotActionInterval(us int) {
	us = min(max(us, 0), 1000*1000)
	s.action.interval.Set(int64(us))
	log.Warnf("set action interval = %d", us)
}

func (s *Topom) GetSlotActionDisabled() bool {
	return s.action.disabled.Bool()
}

// 老版本源端未提供原目标地址。运维核对完成并显式重新启用时，只允许再试一次，
// 是否可以继续仍由源端的待确认记录裁决。
func (s *Topom) recheckLegacyMigrations() error {
	s.topoWriteMu.Lock()
	defer s.topoWriteMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, err := s.newContext()
	if err != nil {
		return err
	}
	var changed []*models.SlotMapping
	for _, m := range ctx.slots {
		if m.Action.State != models.ActionMigrating || m.Action.Blocked == "" || m.Action.OriginalTarget != "" {
			continue
		}
		cp := *m
		cp.Action.Blocked = ""
		changed = append(changed, &cp)
	}
	return s.storeUpdateSlotMappings(changed)
}

func (s *Topom) SetSlotActionDisabled(value bool) {
	s.slotControlMu.Lock()
	defer s.slotControlMu.Unlock()
	if !value && s.action.disabled.IsTrue() {
		if err := s.recheckLegacyMigrations(); err != nil {
			log.WarnErrorf(err, "recheck legacy migrations failed")
		}
	}
	s.action.disabled.Set(value)
	log.Warnf("set action disabled = %t", value)
}

// Slots renders every slot from the published snapshot, lock-free.
func (s *Topom) Slots() ([]*models.Slot, error) {
	snap, err := s.readTopoSnapshot()
	if err != nil {
		return nil, err
	}
	return snap.toSlotSlice(nil), nil
}

// Reload 失败时保留上一次完整快照，下一次重新全量读取。
func (s *Topom) Reload() error {
	s.topoWriteMu.Lock()
	defer s.topoWriteMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosedTopom
	}
	if !s.online {
		return ErrNotOnline
	}
	s.dirtyCacheAll()
	ctx, err := s.newContext()
	if err != nil {
		s.dirtyCacheAll()
		return err
	}
	return s.syncPendingSlots(ctx)
}

// serveAdmin owns the topom admin HTTP server and shuts the topom down if it
// fails. It is not part of the background WaitGroup: the API "shutdown" handler
// calls Close from inside this server.
func (s *Topom) serveAdmin() {
	if s.IsClosed() {
		return
	}
	defer s.Close()
	defer utils.Recover("topom admin server")

	log.Warnf("admin start service on %s", s.ladmin.Addr())

	eh := make(chan error, 1)
	h := http.NewServeMux()
	h.Handle("/", s.otel.HTTP(newApiServer(s)))
	hs := utils.NewAdminHTTPServer(h)
	go func(l net.Listener) {
		var err error
		defer func() {
			eh <- err
		}()
		defer utils.RecoverAsError("topom admin http server", &err)
		err = hs.Serve(l)
	}(s.ladmin)

	select {
	case <-s.exit.C:
		utils.ShutdownHTTPServer(hs, 5*time.Second)
		log.Warnf("admin shutdown")
	case err := <-eh:
		if !s.IsClosed() {
			log.ErrorErrorf(err, "admin exit on error")
		}
	}
}

type Overview struct {
	Version string        `json:"version"`
	Compile string        `json:"compile"`
	Config  *Config       `json:"config,omitempty"`
	Model   *models.Topom `json:"model,omitempty"`
	Stats   *Stats        `json:"stats,omitempty"`
}

func (s *Topom) Overview() (*Overview, error) {
	if stats, err := s.Stats(); err != nil {
		return nil, err
	} else {
		return &Overview{
			Version: utils.Version,
			Compile: utils.Compile,
			Config:  s.Config().Redacted(),
			Model:   s.Model(),
			Stats:   stats,
		}, nil
	}
}
