// Copyright 2016 CodisLabs. All Rights Reserved.
// Licensed under the MIT (MIT-LICENSE.txt) license.

package topom

import (
	stderrors "errors"
	"fmt"
	"maps"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/utils/errors"
	"github.com/realli07kkk/kibikv/pkg/utils/log"
	"github.com/realli07kkk/kibikv/pkg/utils/redis"
)

// 仅主库缺失和节点准入失败可以隔离到本轮的源组与目标组。
// 协调存储、路由下发等错误仍然中止整轮准备。
type slotAdmissionError struct {
	sid, from, target int
	error
}

func (e *slotAdmissionError) Unwrap() error { return e.error }

func (s *Topom) ProcessSlotAction() error {
	if s.managed != nil && s.managed.lease {
		return errors.New("managed migration permit required")
	}
	for s.IsOnline() {
		marks := make(map[int]bool)
		seen := make(map[int]bool)
		accept := func(m *models.SlotMapping) bool {
			return !seen[m.Id] && !marks[m.GroupId] && !marks[m.Action.TargetId]
		}
		reserve := func(sid, from, target int) {
			seen[sid] = true
			if from != 0 {
				marks[from] = true
			}
			if target != 0 {
				marks[target] = true
			}
		}
		update := func(m *models.SlotMapping) bool {
			reserve(m.Id, m.GroupId, m.Action.TargetId)
			return true
		}
		var plans []int
		var failures []error
		firstFailed := -1
		recordFailure := func(sid int, err error) {
			if firstFailed == -1 {
				firstFailed = sid
			}
			failures = append(failures, err)
		}
		_, parallel, _, _ := s.paceDecision(s.pace.Load(), time.Now())
		for range parallel {
			sid, ok, err := s.SlotActionPrepareFilter(accept, update)
			if err != nil {
				if failure, local := err.(*slotAdmissionError); local {
					// 失败也占用本轮名额，避免异常时无界探测其他节点。
					reserve(failure.sid, failure.from, failure.target)
					recordFailure(failure.sid, failure)
					continue
				}
				return err
			}
			if !ok {
				break
			}
			plans = append(plans, sid)
		}
		var wg sync.WaitGroup
		results := make([]error, len(plans))
		for i, sid := range plans {
			wg.Go(func() {
				log.Warnf("slot-[%d] process action", sid)
				results[i] = s.processSlotAction(sid)
			})
		}
		wg.Wait()
		// 等所有执行器退出后再汇总，避免最后结束的成功任务抹掉同批错误。
		for i, err := range results {
			if err != nil {
				recordFailure(plans[i], err)
			}
		}
		if len(failures) != 0 {
			s.action.progress.status.Store(fmt.Sprintf("[ERROR] Slot[%04d]: %s", firstFailed, failures[0]))
			return stderrors.Join(failures...)
		}
		if len(plans) == 0 {
			return nil
		}
		s.action.progress.status.Store("")
		if !s.sleepFor(10 * time.Millisecond) {
			return nil
		}
	}
	return nil
}

func (s *Topom) processSlotAction(sid int) error {
	for s.IsOnline() {
		// Entering the action builds the per-migration state (mapping, masters,
		// batch options, admission verdict). That is the only part that touches
		// Topom.mu, and the admission network I/O runs after it is released.
		m, err := s.newSlotActionMigration(sid)
		if err != nil {
			return err
		}
		if m == nil {
			if !s.sleepFor(time.Second) {
				return nil
			}
			continue
		}
		// 仅同一轮、同一源连接内可以沿用 DB 游标。暂停或拓扑变化后
		// 主库可能已更换，旧主扫过的库在新主上仍可能有数据或待补删记录。
		db := 0
		complete, err := m.run(&db)
		if err != nil && strings.Contains(err.Error(), unconfirmedTargetError) {
			err = m.suspend(db, err)
		}
		if complete && err == nil {
			err = s.SlotActionComplete(sid)
		}
		m.close()
		if err != nil || complete {
			return err
		}
	}
	return nil
}

// 只有从未分配的 slot 允许没有源组。缺失的主库不能当成已搬空的库。
// finished 已经完成数据搬迁，补发路由只依赖目标组。
func (ctx *context) checkMigrationEndpoints(m *models.SlotMapping) error {
	dest := ctx.getGroupMaster(m.Action.TargetId)
	if m.Action.TargetId <= 0 || dest == "" {
		return errors.Errorf("slot-[%d] target group-[%d] has no master", m.Id, m.Action.TargetId)
	}
	if m.GroupId == 0 || m.Action.State == models.ActionFinished {
		return nil
	}
	from := ctx.getGroupMaster(m.GroupId)
	if from == "" {
		return errors.Errorf("slot-[%d] source group-[%d] has no master", m.Id, m.GroupId)
	}
	if from == dest {
		return errors.Errorf("slot-[%d] source and target have the same master", m.Id)
	}
	return nil
}

// slotActionMigration is one entry into a slot migration. It carries everything
// a batch needs so the batch loop never takes Topom.mu: the source and target
// masters, the parsed method and options, and the topology snapshot the
// migration was entered against.
type slotActionMigration struct {
	s      *Topom
	sid    int
	from   string
	dest   string
	groups [2]int

	method int
	option *redis.MigrateSlotAsyncOption

	// 由单个执行器持有。仅快照指针变化时核对本动作的依赖。
	topo *topoSnapshot

	finished bool
	counted  bool
	closed   bool
}

// newSlotActionMigration enters the slot action once. It reads the mapping and
// captures every batch parameter under Topom.mu, then runs the D12 admission
// check (a cache hit issues no RPC) after the lock is released. It returns
// (nil, nil) when the action cannot run right now: the slot action is disabled,
// or one of the groups is promoting.
func (s *Topom) newSlotActionMigration(sid int) (*slotActionMigration, error) {
	if s.managed != nil && s.managed.lease {
		return nil, errors.New("managed migration permit required")
	}
	var (
		from, dest string
		method     int
		option     *redis.MigrateSlotAsyncOption
		finished   bool
	)

	s.mu.Lock()
	ctx, err := s.newContext()
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}

	m, err := ctx.getSlotMapping(sid)
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}

	if err := ctx.checkProxyRouting(); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	if m.Action.State == models.ActionMigrating || m.Action.State == models.ActionFinished {
		if err := ctx.checkMigrationEndpoints(m); err != nil {
			s.mu.Unlock()
			return nil, err
		}
	}
	switch m.Action.State {

	case models.ActionMigrating:

		if migrationSuspended(ctx, m) {
			s.mu.Unlock()
			return nil, errors.New(m.Action.Blocked)
		}
		if s.action.disabled.IsTrue() || s.autoPaused() || s.checkGroupAvailable(m.GroupId) != nil || s.checkGroupAvailable(m.Action.TargetId) != nil {
			s.mu.Unlock()
			return nil, nil
		}
		if ctx.isGroupPromoting(m.GroupId) {
			s.mu.Unlock()
			return nil, nil
		}
		if ctx.isGroupPromoting(m.Action.TargetId) {
			s.mu.Unlock()
			return nil, nil
		}

		from = ctx.getGroupMaster(m.GroupId)
		dest = ctx.getGroupMaster(m.Action.TargetId)

		method, _ = models.ParseForwardMethod(s.config.MigrationMethod)
		if method == models.ForwardSemiAsync {
			params := s.migrationParameters()
			option = &redis.MigrateSlotAsyncOption{
				MaxBulks: params.bulks,
				MaxBytes: params.bytes,
				NumKeys:  params.keys,
				Timeout: min(time.Second*5,
					s.config.MigrationTimeout.Duration()),
			}
		}

	case models.ActionFinished:

		finished = true

	default:

		s.mu.Unlock()
		return nil, errors.Errorf("slot-[%d] action state is invalid", m.Id)

	}
	mig := &slotActionMigration{
		s: s, sid: sid, from: from, dest: dest,
		method: method, option: option, topo: s.topo.Load(), finished: finished,
		groups: [2]int{m.GroupId, m.Action.TargetId},
	}
	if !finished {
		for _, gid := range mig.groups {
			if gid != 0 {
				s.groupOps[gid].migrating.Add(1)
			}
		}
		s.action.executor.Incr()
		mig.counted = true
	}
	s.mu.Unlock()
	if !finished {
		if err := s.checkSlotActionServers(sid, from, dest, false); err != nil {
			mig.close()
			return nil, err
		}
	}
	return mig, nil
}

// close releases the executor accounting of this entry. It is idempotent so
// both the single-batch executor and the batch loop can defer it.
func (m *slotActionMigration) close() {
	if m.closed {
		return
	}
	m.closed = true
	if m.counted {
		for _, gid := range m.groups {
			if gid != 0 {
				m.s.groupOps[gid].migrating.Add(-1)
			}
		}
		m.s.action.executor.Decr()
	}
}

func (m *slotActionMigration) cancelled() bool {
	if m.s.action.disabled.IsTrue() || m.s.autoPaused() || m.s.closedFlag.Load() {
		return true
	}
	cur, prev := m.s.topo.Load(), m.topo
	if cur == prev {
		return false
	}
	if cur == nil || prev == nil || cur.slots[m.sid] != prev.slots[m.sid] || cur.forwardMethod != prev.forwardMethod ||
		!maps.Equal(cur.coreParameters, prev.coreParameters) || !reflect.DeepEqual(cur.sentinel, prev.sentinel) {
		return true
	}
	for _, gid := range m.groups {
		if cur.groupVersion[gid] != prev.groupVersion[gid] || !reflect.DeepEqual(cur.group[gid], prev.group[gid]) {
			return true
		}
	}
	for _, p := range cur.proxy {
		if p.ReinitRequired {
			return true
		}
	}
	// 无关组、采样和 QPS 更新不重开迁移连接，也不重扫已确认的 DB。
	m.topo = cur
	return false
}

// run executes migration batches until the slot is drained, the action is
// cancelled, or a topology write invalidates the captured version. It holds the
// reused source connection for the whole loop and takes no Topom.mu.
func (m *slotActionMigration) run(db *int) (bool, error) {
	if m.finished {
		return true, nil
	}

	var c *redis.Client
	if m.from != "" {
		var err error
		c, err = m.s.action.redisp.GetClient(m.from)
		if err != nil {
			serverAdmission.invalidate(m.from)
			return false, err
		}
		defer m.s.action.redisp.PutClient(c)
	}

	// 后端不识别 Core 的锁版本。进场和长批次间隔复核持锁者，避免每批都访问协调器。
	var checked time.Time
	for m.s.IsOnline() {
		if time.Since(checked) >= time.Second {
			if err := m.s.confirmOwnership(); err != nil {
				return false, err
			}
			checked = time.Now()
		}
		if m.cancelled() {
			return false, nil
		}

		n, nextdb, err := m.exec(c, *db)
		if err != nil {
			serverAdmission.invalidate(m.from)
			return false, err
		}
		log.Debugf("slot-[%d] action executor %d", m.sid, n)

		if n == 0 && nextdb == -1 {
			if m.cancelled() {
				return false, nil
			}
			if err := m.s.confirmOwnership(); err != nil {
				return false, err
			}
			return true, nil
		}
		status := fmt.Sprintf("[OK] Slot[%04d]@DB[%d]=%d", m.sid, *db, n)
		m.s.action.progress.status.Store(status)

		if us := m.s.paceInterval(); us != 0 && !m.s.sleepFor(time.Microsecond*time.Duration(us)) {
			return false, nil
		}
		*db = nextdb
	}
	return false, nil
}

// exec runs one migration batch, exactly like the historical executor body: it
// selects the database, issues the synchronous or semi-async migration command,
// and walks the keyspace to the next non-empty database once the current one is
// drained.
func (m *slotActionMigration) exec(c *redis.Client, db int) (int, int, error) {
	if m.from == "" {
		return 0, -1, nil
	}
	if err := c.Select(db); err != nil {
		return 0, -1, err
	}
	var do func() (int, error)

	switch m.method {
	case models.ForwardSync:
		do = func() (int, error) {
			return c.MigrateSlot(m.sid, m.dest)
		}
	case models.ForwardSemiAsync:
		do = func() (int, error) {
			return c.MigrateSlotAsync(m.sid, m.dest, m.option)
		}
	default:
		log.Panicf("unknown forward method %d", int(m.method))
	}

	n, err := do()
	if err != nil {
		return 0, -1, err
	} else if n != 0 {
		return n, db, nil
	}

	nextdb := -1
	keyspace, err := c.InfoKeySpace()
	if err != nil {
		return 0, -1, err
	}
	for i := range keyspace {
		if (nextdb == -1 || i < nextdb) && db < i {
			nextdb = i
		}
	}
	return 0, nextdb, nil
}

type syncResult struct {
	addr       string
	generation syncGeneration
	failed     bool
}

func (s *Topom) ProcessSyncAction() error {
	s.syncWorker.Lock()
	defer s.syncWorker.Unlock()
	// 提交失败时下一轮只补写原动作结果。回读发现已经提交、动作被取消
	// 或动作身份变化时，completeSyncAction 不会覆盖当前状态。
	if result := s.syncWorker.pending; result != nil {
		return s.saveSyncResult(result)
	}
	result := &syncResult{failed: true}
	addr, err := s.prepareSyncAction(&result.generation)
	if addr == "" {
		return err
	}
	result.addr = addr
	if err != nil {
		// 写入 syncing 的回执可能丢失，未向后端发送过命令。
		s.syncWorker.pending = result
		return err
	}
	log.Warnf("sync-[%s] process action", addr)

	exec, err := s.syncExecutor(addr, &result.generation)
	if err != nil {
		s.syncWorker.pending = result
		return err
	}
	if exec == nil {
		return nil
	}
	err = exec()
	if err != nil {
		log.WarnErrorf(err, "sync %s failed", addr)
	}
	result.failed = err != nil
	return s.saveSyncResult(result)
}

func (s *Topom) saveSyncResult(result *syncResult) error {
	if err := s.completeSyncAction(result.addr, result.failed, &result.generation); err != nil {
		s.syncWorker.pending = result
		return err
	}
	s.syncWorker.pending = nil
	return nil
}

const unconfirmedTargetError = "unconfirmed migration must be retried with the original target"

func migrationSuspended(ctx *context, m *models.SlotMapping) bool {
	return m.Action.Blocked != "" && (m.Action.OriginalTarget == "" || m.Action.OriginalTarget != ctx.getGroupMaster(m.Action.TargetId))
}

// 不能向新主重放旧主未确认的补删。保留原始目的地，让其他 slot 继续调度。
func (m *slotActionMigration) suspend(db int, cause error) error {
	s := m.s
	s.topoWriteMu.Lock()
	defer s.topoWriteMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, err := s.newContext()
	if err != nil {
		return err
	}
	slot, err := ctx.getSlotMapping(m.sid)
	if err != nil {
		return err
	}
	if slot.Action.State != models.ActionMigrating || slot.GroupId != m.groups[0] || slot.Action.TargetId != m.groups[1] {
		return cause
	}
	_, target, _ := strings.Cut(cause.Error(), unconfirmedTargetError)
	next := *slot
	next.Action.OriginalTarget = strings.TrimSpace(target)
	next.Action.Blocked = fmt.Sprintf("slot %d DB %d destination %s: %s", m.sid, db, m.dest, cause)
	defer s.dirtySlotsCache(m.sid)
	if err := s.storeUpdateSlotMapping(&next); err != nil {
		return err
	}
	return errors.New(next.Action.Blocked)
}
