package proxy

import (
	"context"
	"crypto/sha256"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/realli07kkk/kibikv/pkg/failover"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
	backend "github.com/realli07kkk/kibikv/pkg/utils/redis"
)

// MoveAuthority 仅由独立的串行执行者实现。需要从当前有效的状态中核对精确的路由和许可，
// 不能把调用方传来的版本当作授权。未提供执行者时没有在线迁移入口。
type MoveAuthority interface {
	models.TermReader
	CheckMove(context.Context, models.Term, failover.MigrationPermit) error
	PublishMove(context.Context, models.Term, failover.MigrationRecord) error
}

// GuardedMove 只在隔离的单入口环境通过程序接口装配。没有 HTTP 或配置开关。
// 同一实例串行处理请求、扫尾和冻结，未确认的源、目标或入口变更禁止继续移动。
type GuardedMove struct {
	proxy          *Proxy
	term           models.Term
	permit         failover.MigrationPermit
	source, target models.Resource
	authority      MoveAuthority
	journal        *failover.Migration
	serial         sync.Mutex
	blocked        atomic.Bool
	changed        atomic.Pointer[failover.PrimaryChange]
	current        *moveValue
}

type moveValue struct {
	Key, Dump string
	ExpireAt  int64
	DB        int
	// 当前前台请求触发的辅助帧。仅同步调用期间存在，不写入批次或摘要。
	aux *Request
}

func (v moveValue) digest() string {
	// 直接摘要二进制原文，不能让 JSON 的 UTF-8 替换合并不同的键。
	h := sha256.New()
	fmt.Fprintf(h, "%d/%d/%d/", v.DB, v.ExpireAt, len(v.Key))
	h.Write([]byte(v.Key))
	h.Write([]byte(v.Dump))
	return fmt.Sprintf("%x", h.Sum(nil))
}

type movePeers struct{ m *GuardedMove }

func (a movePeers) CheckTerm(ctx context.Context, t models.Term) error {
	m := a.m
	if t != m.term || ctx.Err() != nil {
		return failover.ErrDenied
	}
	if err := m.proxy.control.reader.CheckTerm(ctx, t); err != nil {
		return err
	}
	return m.authority.CheckTerm(ctx, t)
}

func (m *GuardedMove) verify(ctx context.Context) error {
	if m.blocked.Load() {
		return failover.ErrDenied
	}
	if err := (movePeers{m}).CheckTerm(ctx, m.term); err != nil {
		return err
	}
	if err := m.authority.CheckMove(ctx, m.term, m.permit); err != nil {
		return err
	}
	if m.blocked.Load() {
		return failover.ErrDenied
	}
	select {
	case <-m.proxy.Done():
		return failover.ErrDenied
	default:
		return ctx.Err()
	}
}

// 同一条服务端命令校验进程和主库角色。重连到同一地址的新进程不能接收旧操作。
// 不使用 REPLACE。目标如有其他值，只能进入人工核对。
const moveCheck = `
local info=redis.call('INFO','server')
local repl=redis.call('INFO','replication')
if not string.find(info,'run_id:'..ARGV[1]..'\r\n',1,true) or not string.find(repl,'role:master\r\n',1,true) then
    return redis.error_reply('STALE primary changed')
end
`

func (m *GuardedMove) connect(ctx context.Context, r models.Resource, db int) (*backend.Client, error) {
	c, err := backend.NewClientWithContext(ctx, r.Address, m.proxy.config.BackendAuthIdentity(), time.Second)
	if err != nil {
		return nil, err
	}
	if err = c.Select(db); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

func (m *GuardedMove) eval(ctx context.Context, r models.Resource, v moveValue, script string, args ...any) (any, error) {
	return m.evalRequest(ctx, v.aux, r, v, script, args...)
}

func (m *GuardedMove) evalRequest(ctx context.Context, request *Request, r models.Resource, v moveValue, script string, args ...any) (any, error) {
	if v.DB < 0 || v.DB >= m.permit.Databases || int(Hash([]byte(v.Key))%MaxSlotNum) != m.permit.Slot {
		return nil, failover.ErrDenied
	}
	c, err := m.connect(ctx, r, v.DB)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	if err = m.verify(ctx); err != nil {
		return nil, err
	}
	if request != nil && request.cost != nil {
		request.acceptCost(c)
		defer request.finishCost()
	}
	values := []any{moveCheck + script, 1, v.Key, r.BootID}
	return c.Do("EVAL", append(values, args...)...)
}

func (m *GuardedMove) checkServer(ctx context.Context, server models.Resource, empty bool) error {
	for db := 0; db < m.permit.Databases; db++ {
		err := func() error {
			c, err := m.connect(ctx, server, db)
			if err != nil {
				return err
			}
			defer c.Close()
			if _, err = c.Do("EVAL", moveCheck+"return 1", 0, server.BootID); err != nil {
				return err
			}
			if db == 0 {
				raw, err := c.Do("CONFIG", "GET", "databases")
				fields, ok := raw.([]any)
				if err != nil || !ok || len(fields) != 2 || fields[0] != "databases" || fields[1] != strconv.Itoa(m.permit.Databases) {
					return failover.ErrDenied
				}
			}
			if empty {
				counts, err := c.SlotsInfo()
				if err != nil || counts[m.permit.Slot] != 0 {
					return failover.ErrDenied
				}
			}
			return nil
		}()
		if err != nil {
			return err
		}
		if !empty {
			break
		}
	}
	return nil
}

func (a movePeers) Confirm(ctx context.Context, p failover.MigrationPermit, who, phase string) error {
	m := a.m
	if p.MigrationID != m.permit.MigrationID || p.Version != m.permit.Version {
		return failover.ErrDenied
	}
	if phase == failover.MoveMoving || phase == failover.MovePrepare {
		if x := m.changed.Load(); x != nil {
			return x
		}
		if err := m.verify(ctx); err != nil {
			return err
		}
	}
	if who == m.source.BootID {
		return m.checkServer(ctx, m.source, phase == failover.MoveVerifying || phase == failover.MoveCommitted)
	}
	if who == m.target.BootID {
		return m.checkServer(ctx, m.target, phase == failover.MovePrepare)
	}
	if who != m.proxy.model.StartTime {
		return failover.ErrDenied
	}
	select {
	case <-m.proxy.Done():
		return failover.ErrDenied
	default:
	}
	state := m.proxy.router.slots[p.Slot].state.Load()
	if phase == failover.MovePrepare {
		if !state.locked || state.backendBC.Addr() != m.source.Address || state.migrateBC != nil {
			return failover.ErrDenied
		}
	} else if state.move != m || state.locked != (phase != failover.MoveMoving) || state.backendBC.Addr() != m.target.Address || state.migrateBC.Addr() != m.source.Address {
		return failover.ErrDenied
	}
	return nil
}

func (a movePeers) Restore(ctx context.Context, b failover.MigrationBatch) error {
	m, v := a.m, a.m.current
	if v == nil || b.DB != v.DB || b.Digest != v.digest() {
		return failover.ErrDenied
	}
	result, err := m.eval(ctx, m.target, *v, `
if ARGV[2]=='-1' then return redis.call('RESTORE',KEYS[1],0,ARGV[3]) end
return redis.call('RESTORE',KEYS[1],ARGV[2],ARGV[3],'ABSTTL')`, v.ExpireAt, v.Dump)
	if err != nil {
		return err
	}
	if result != "OK" {
		return failover.ErrDenied
	}
	return nil
}

func (a movePeers) RemoveAcknowledged(ctx context.Context, b failover.MigrationBatch) error {
	m, v := a.m, a.m.current
	if v == nil || b.DB != v.DB || b.Digest != v.digest() {
		return failover.ErrDenied
	}
	const equal = `
if redis.call('DUMP',KEYS[1])~=ARGV[2] or redis.call('PEXPIRETIME',KEYS[1])~=tonumber(ARGV[3]) then return 0 end
`
	result, err := m.eval(ctx, m.target, *v, equal+"return 1", v.Dump, v.ExpireAt)
	if err != nil || result != int64(1) {
		return failover.ErrDenied
	}
	result, err = m.eval(ctx, m.source, *v, equal+"return redis.call('DEL',KEYS[1])", v.Dump, v.ExpireAt)
	if err != nil || result != int64(1) {
		return failover.ErrDenied
	}
	return nil
}

func (m *GuardedMove) transfer(ctx context.Context, key string, db int, cost *requestCost) error {
	v := moveValue{Key: key, DB: db}
	if cost != nil {
		v.aux = &Request{cost: cost, costAux: true}
	}
	snapshot, err := m.eval(ctx, m.source, v, `
local data=redis.call('DUMP',KEYS[1])
if not data then return false end
return {data,redis.call('PEXPIRETIME',KEYS[1])}`)
	if err != nil {
		return err
	}
	if snapshot == nil {
		return m.verify(ctx)
	}
	pair, ok := snapshot.([]any)
	if !ok || len(pair) != 2 {
		return failover.ErrDenied
	}
	v.Dump, ok = pair[0].(string)
	if !ok {
		return failover.ErrDenied
	}
	v.ExpireAt, ok = pair[1].(int64)
	if !ok || v.ExpireAt == 0 || v.ExpireAt < -1 {
		return failover.ErrDenied
	}
	r, err := m.journal.Record()
	if err != nil {
		return err
	}
	m.current = &v
	defer func() { m.current = nil }()
	b := failover.MigrationBatch{MigrationPermit: m.permit, Sequence: r.Cursor + 1, DB: db, Digest: v.digest()}
	if err = m.journal.Restore(ctx, m.term, b); err != nil {
		return err
	}
	return m.journal.Acknowledge(ctx, m.term, b)
}

// 移动过程中仅允许单键读写。半异步读可以在源端直接完成，写入始终先等目标确认。
func (m *GuardedMove) forward(s *Slot, st *slotState, r *Request, key []byte) (bool, error) {
	if r.ACLIdentity != nil || r.requiresReplica() || r.tracking != nil || r.writes != nil || key == nil || r.Database < 0 || int(r.Database) >= m.permit.Databases ||
		!(r.OpStr == "GET" && len(r.Multi) == 2 || r.OpStr == "SET" && len(r.Multi) == 3) || string(r.Multi[1].Value) != string(key) {
		return false, errSlotLocked
	}
	m.serial.Lock()
	defer m.serial.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), slotLockWait)
	defer cancel()
	if m.blocked.Load() || s.state.Load() != st {
		return false, errSlotLocked
	}
	v := moveValue{Key: string(key), DB: int(r.Database)}
	if m.permit.Method == models.ForwardSemiAsync && r.OpStr == "GET" {
		result, err := m.evalRequest(ctx, r, m.source, v, "return redis.call('GET',KEYS[1])")
		if err != nil {
			m.blocked.Store(true)
			s.tryBlockMove(m)
			return false, errSlotLocked
		}
		if data, ok := result.(string); ok {
			resp := redis.NewBulkBytes([]byte(data))
			if !r.accountResponse(resp) {
				return false, errPipelineBytes
			}
			r.Resp = resp
			return false, nil
		}
		// 源端未命中后还要访问目标，前一次是迁移探测。
		if r.cost != nil {
			r.cost.commands--
			r.cost.auxiliary++
		}
	}
	if err := m.transfer(ctx, v.Key, v.DB, r.cost); err != nil || m.verify(ctx) != nil || s.state.Load() != st {
		m.blocked.Store(true)
		s.tryBlockMove(m)
		return false, errSlotLocked
	}
	// 源端无键时也必须在目标执行点校验身份。一次执行完成校验和实际读写，
	// 不把已通过探测的地址交给可能重连到下一进程的普通连接池。
	var result any
	var err error
	if r.OpStr == "GET" {
		result, err = m.evalRequest(ctx, r, m.target, v, "return redis.call('GET',KEYS[1])")
	} else {
		result, err = m.evalRequest(ctx, r, m.target, v, "return redis.call('SET',KEYS[1],ARGV[2])", r.Multi[2].Value)
	}
	if err != nil {
		m.blocked.Store(true)
		s.tryBlockMove(m)
		if r.OpStr == "SET" {
			return false, models.ErrResultUnknown
		}
		return false, errSlotLocked
	}
	var resp *redis.Resp
	data, ok := result.(string)
	switch {
	case r.OpStr == "GET" && result == nil:
		resp = redis.NewBulkBytes(nil)
	case r.OpStr == "GET" && ok:
		resp = redis.NewBulkBytes([]byte(data))
	case r.OpStr == "SET" && data == "OK":
		resp = redis.NewString([]byte("OK"))
	default:
		m.blocked.Store(true)
		return false, models.ErrResultUnknown
	}
	if !r.accountResponse(resp) {
		return false, errPipelineBytes
	}
	r.Resp = resp
	return false, nil
}

func (m *GuardedMove) Record() (failover.MigrationRecord, error) { return m.journal.Record() }

// MoveKey 供执行者扫尾使用，与在线访问共用相同的批次、撤销和持久化规则。
func (m *GuardedMove) MoveKey(ctx context.Context, key string, db int) error {
	// 与在线请求使用相同的排空计数。锁定后不等待新路由，也不重新获取批次。
	slot := &m.proxy.router.slots[m.permit.Slot]
	stripe := &slot.stripes[0]
	stripe.inflight.Add(1)
	defer stripe.inflight.Add(-1)
	if st := slot.state.Load(); st.locked || st.move != m {
		return failover.ErrDenied
	}
	m.serial.Lock()
	defer m.serial.Unlock()
	if m.blocked.Load() {
		return failover.ErrDenied
	}
	if err := m.transfer(ctx, key, db, nil); err != nil {
		m.blocked.Store(true)
		m.proxy.router.slots[m.permit.Slot].tryBlockMove(m)
		return err
	}
	return nil
}

// BeginGuardedMove 先排空旧入口，只有所有身份与当前稳定路由匹配才开放迁移快照。
// 许可必须来自独立执行者，重启后不得用同一批次继续写。
func (p *Proxy) BeginGuardedMove(ctx context.Context, dir string, t models.Term, permit failover.MigrationPermit, source, target models.Resource, authority MoveAuthority) (*GuardedMove, error) {
	g := p.control
	if g == nil || authority == nil || t.Phase != models.Ready || permit.ClusterIdentity != g.id || permit.Epoch != t.Epoch || permit.Databases < 1 || permit.Databases != int(p.config.BackendNumberDatabases) ||
		source.Kind != "server" || target.Kind != "server" || source.ID == target.ID || source.Address == target.Address ||
		source.BootID != permit.SourceBoot || target.BootID != permit.TargetBoot || !slices.Equal(permit.Entries, []string{p.model.StartTime}) {
		return nil, failover.ErrDenied
	}
	if _, err := source.Addresses(); err != nil {
		return nil, err
	}
	if _, err := target.Addresses(); err != nil {
		return nil, err
	}
	permit.Entries = slices.Clone(permit.Entries)
	x := &GuardedMove{proxy: p, term: t, permit: permit, source: source, target: target, authority: authority}
	record, err := failover.NewMigration(dir, t.ClusterIdentity, permit.Slot, movePeers{x})
	if err != nil {
		return nil, err
	}
	x.journal = record
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.move != nil || len(g.frozen) != 0 || !g.installed.SameOwner(t) || g.applied == "" || g.applied != permit.RouteDigest || x.verify(ctx) != nil {
		return nil, failover.ErrDenied
	}
	old, err := record.Record()
	if err != nil || old.Permit.MigrationID != "" && old.Phase != failover.MoveCommitted {
		return nil, failover.ErrMigrationPending
	}
	d := p.router
	d.mu.Lock()
	defer d.mu.Unlock()
	slot := &d.slots[permit.Slot]
	prior := slot.snapshot()
	if d.closed || !d.online || d.masters[permit.SourceGroup].Conflict != "" || slot.state.Load().switched || prior.Locked || prior.MigrateFrom != "" || prior.BackendAddr != source.Address || prior.BackendAddrGroupId != permit.SourceGroup || prior.BackendMaster != permit.SourceMaster || prior.ForwardMethod != permit.Method {
		return nil, failover.ErrDenied
	}
	if state, ok := d.masters[permit.TargetGroup]; ok && (state.Addr != target.Address || state.Evidence != permit.TargetMaster || state.Conflict != "" || state.PendingEpoch > state.Evidence.Epoch) {
		return nil, failover.ErrDenied
	}
	g.move = x
	d.move = x
	slot.publishBlocked()
	reserved := *slot.state.Load()
	reserved.move = x
	slot.state.Store(&reserved)
	if err = drainMove(ctx, slot); err != nil {
		x.blocked.Store(true)
		return x, err
	}
	if err = record.Prepare(ctx, t, permit); err != nil {
		x.blocked.Store(true)
		return x, err
	}
	if err = x.verify(ctx); err != nil {
		x.blocked.Store(true)
		return x, err
	}
	route := &models.Slot{Id: permit.Slot, BackendAddr: target.Address, BackendAddrGroupId: permit.TargetGroup, MigrateFrom: source.Address, MigrateFromGroupId: permit.SourceGroup, Locked: true, ForwardMethod: permit.Method}
	if d.masters == nil {
		d.masters = make(map[int]MasterRoute)
	}
	d.masters[permit.TargetGroup] = MasterRoute{Addr: target.Address, Evidence: permit.TargetMaster}
	d.fillSlot(route, false, slot.state.Load().method)
	next := *slot.state.Load()
	next.locked = false
	next.move = x
	slot.unblock(&next)
	return x, nil
}

func drainMove(ctx context.Context, s *Slot) error {
	for s.inflightTotal() != 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Millisecond):
		}
	}
	return ctx.Err()
}

// Suspend 只撤销本地入口，不能代替三方确认。拥有者失联也必须停止接收新请求。
func (m *GuardedMove) Suspend() {
	m.blocked.Store(true)
	slot := &m.proxy.router.slots[m.permit.Slot]
	slot.lockMu.Lock()
	defer slot.lockMu.Unlock()
	if slot.state.Load().move == m {
		slot.publishBlockedLocked()
	}
}

// Freeze 不解锁。只有持有同一有效许可且源端所有数据库已空时，才能单独确认提交。
func (m *GuardedMove) Freeze(ctx context.Context) error {
	m.blocked.Store(true)
	p := m.proxy
	p.control.mu.Lock()
	defer p.control.mu.Unlock()
	if p.control.move != m {
		return failover.ErrDenied
	}
	slot := &p.router.slots[m.permit.Slot]
	slot.publishBlocked()
	if err := drainMove(ctx, slot); err != nil {
		return err
	}
	m.serial.Lock()
	defer m.serial.Unlock()
	return m.journal.Freeze(ctx, m.term, m.permit)
}
func (m *GuardedMove) Commit(ctx context.Context) error {
	p, g := m.proxy, m.proxy.control
	g.mu.Lock()
	defer g.mu.Unlock()
	d := p.router
	d.mu.Lock()
	defer d.mu.Unlock()
	slot := &d.slots[m.permit.Slot]
	if !m.blocked.Load() || g.move != m || d.closed || d.masters[m.permit.SourceGroup].Conflict != "" || d.masters[m.permit.TargetGroup].Conflict != "" || m.changed.Load() != nil || !slot.state.Load().locked || slot.state.Load().move != m || slot.inflightTotal() != 0 || m.authority.CheckMove(ctx, m.term, m.permit) != nil {
		return failover.ErrDenied
	}
	err := m.journal.CommitWith(ctx, m.term, m.permit, func(record failover.MigrationRecord) error {
		if m.authority.CheckMove(ctx, m.term, m.permit) != nil || (movePeers{m}).CheckTerm(ctx, m.term) != nil {
			return failover.ErrDenied
		}
		return m.authority.PublishMove(ctx, m.term, record)
	})
	if err != nil {
		return err
	}
	if (movePeers{m}).CheckTerm(ctx, m.term) != nil {
		return failover.ErrDenied
	}
	d.fillSlot(&models.Slot{Id: m.permit.Slot, BackendAddr: m.target.Address, BackendAddrGroupId: m.permit.TargetGroup, ForwardMethod: m.permit.Method}, false, slot.state.Load().method)
	g.move = nil
	d.move = nil
	g.applied = ""
	return nil
}

// 主库证据由 Sentinel 多数观察或已核实的计划提升提供。它只能冻结原动作，不能重定向旧批次。
func (m *GuardedMove) HoldPrimary(ctx context.Context, x failover.PrimaryChange) error {
	g := m.proxy.control
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.move != m || x.Group != m.permit.SourceGroup && x.Group != m.permit.TargetGroup {
		return failover.ErrDenied
	}
	return m.holdPrimary(ctx, x)
}

func (m *GuardedMove) holdPrimary(ctx context.Context, x failover.PrimaryChange) error {
	m.changed.Store(&x)
	m.blocked.Store(true)
	slot := &m.proxy.router.slots[m.permit.Slot]
	slot.publishBlocked()
	if err := drainMove(ctx, slot); err != nil {
		return err
	}
	return m.journal.HoldPrimary(ctx, m.term, m.permit, &x)
}

// 请求仍持有路由引用。关闭路径可能正持有 lockMu 排空，不能反向等待它。
// blocked 已拒绝后续发令，仅在快照仍属于本动作时补发入口锁。
func (s *Slot) tryBlockMove(m *GuardedMove) {
	if !s.lockMu.TryLock() {
		return
	}
	defer s.lockMu.Unlock()
	if s.state.Load().move == m {
		s.publishBlockedLocked()
	}
}

// ObserveSentinel 在迁移期间只核对旧路由是否仍有一致证据。没有多数或出现改址均停止，
// 不在新地址上试写、转发迟到确认或触发第二次提升。
func (m *GuardedMove) ObserveSentinel(ctx context.Context, monitor *backend.Sentinel, voters []string, group int) error {
	if monitor == nil || monitor.Product != m.term.Name {
		return failover.ErrDenied
	}
	server, prior := m.source, m.permit.SourceMaster
	if group == m.permit.TargetGroup {
		server, prior = m.target, m.permit.TargetMaster
	} else if group != m.permit.SourceGroup {
		return failover.ErrDenied
	}
	result, err := monitor.AgreedPrimary(ctx, voters, group)
	if err == nil && result.Addr == server.Address && result.Boot == server.BootID && prior.Source == models.MasterSentinel && result.Epoch == prior.Epoch {
		return nil
	}
	change := failover.PrimaryChange{Group: group}
	if err == nil {
		change.Boot = result.Boot
		change.Master = prior.Election(result.Epoch)
	}
	if hold := m.HoldPrimary(ctx, change); hold != nil {
		return hold
	}
	return failover.ErrMigrationPending
}
