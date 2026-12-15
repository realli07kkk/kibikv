// Copyright 2016 CodisLabs. All Rights Reserved.
// Licensed under the MIT (MIT-LICENSE.txt) license.

package proxy

import (
	"fmt"
	"strings"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
	"github.com/realli07kkk/kibikv/pkg/utils/errors"
	"github.com/realli07kkk/kibikv/pkg/utils/log"
)

var (
	// Read-only command literals shared by the migration and ACL wrappers. The
	// RESP encoder only reads Resp.Value and these requests are never exposed to
	// callers that could write to the bytes, so one copy per process is enough.
	cmdSlotsMgrttagOne      = []byte("SLOTSMGRTTAGONE")
	cmdSlotsMgrttagTimeout  = []byte("3000")
	cmdSlotsMgrtExecWrapper = []byte("SLOTSMGRT-EXEC-WRAPPER")
	cmdACL                  = []byte("ACL")
	cmdACLDryRun            = []byte("DRYRUN")
)

type forwardMethod interface {
	GetId() int
	// forward routes r under the immutable routing snapshot st. It reports
	// queued=true exactly when r was handed to a BackendConn with PushBack;
	// in that case the caller keeps r.SlotStripe armed so setResponse
	// releases the routing snapshot, otherwise the caller releases it.
	forward(s *Slot, st *slotState, r *Request, hkey []byte, order msetOrder) (queued bool, err error)
}

// 同一条 MSET 中重复的键必须按参数顺序执行。即使并行连接在派发期间
// 恢复，也继续使用本次槽快照首次选中的连接。换槽会先排空旧请求，
// 新快照重新选址。这里只记录选择，不额外持有槽的在途计数。
type msetOrder map[*slotState]*BackendConn

func (order msetOrder) bind(st *slotState, bc *BackendConn) *BackendConn {
	if order == nil {
		return bc
	}
	if prev := order[st]; prev != nil {
		return prev
	}
	order[st] = bc
	return bc
}

var (
	ErrSlotIsNotReady = errors.New("slot is not ready, may be offline")
	ErrRespIsRequired = errors.New("resp is required")
)

type forwardSync struct {
	forwardHelper
}

func (d *forwardSync) GetId() int {
	return models.ForwardSync
}

func (d *forwardSync) forward(s *Slot, st *slotState, r *Request, hkey []byte, order msetOrder) (bool, error) {
	if r.latency != nil {
		r.latency.slot = s.id
	}
	bc, err := d.process(s, st, r, hkey)
	if err != nil {
		return false, err
	}
	order.bind(st, bc).PushBack(r)
	return true, nil
}

func (d *forwardSync) process(s *Slot, st *slotState, r *Request, hkey []byte) (*BackendConn, error) {
	if st.backendBC == nil {
		log.Debugf("slot-%04d is not ready: hash key = '%s'",
			s.id, hkey)
		return nil, ErrSlotIsNotReady
	}
	if st.migrateBC != nil && r.requiresReplica() {
		r.readRule.rejected.Add(1)
		return nil, errNoReplica
	}
	if st.migrateBC != nil && hkey != nil {
		if err := d.slotsmgrt(s, st, hkey, r.Database, r.Seed16()); err != nil {
			log.Debugf("slot-%04d migrate from = %s to %s failed: hash key = '%s', database = %d, error = %s",
				s.id, st.migrateBC.Addr(), st.backendBC.Addr(), hkey, r.Database, err)
			return nil, err
		}
	}
	return d.forward2(s, st, r)
}

type forwardSemiAsync struct {
	forwardHelper
}

func (d *forwardSemiAsync) GetId() int {
	return models.ForwardSemiAsync
}

func (d *forwardSemiAsync) forward(s *Slot, st *slotState, r *Request, hkey []byte, order msetOrder) (bool, error) {
	if r.latency != nil {
		r.latency.slot = s.id
	}
	var loop int
	var retryUntil time.Time
	for {
		bc, retry, err := d.process(s, st, r, hkey)

		switch {
		case err != nil:
			return false, err
		case !retry:
			if bc != nil {
				order.bind(st, bc).PushBack(r)
				return true, nil
			}
			return false, nil
		}

		// 只有状态 1 明确表示源端尚未执行写入。换槽正在等本请求释放
		// 旧快照，不能继续占着它重试，更不能自行改投新主。
		if loop == 0 {
			retryUntil = time.Now().Add(slotLockWait)
		}
		var delay time.Duration
		switch {
		case loop < 5:
			delay = 0
		case loop < 20:
			delay = time.Millisecond * time.Duration(loop)
		default:
			delay = time.Millisecond * 20
		}
		time.Sleep(delay)

		if r.IsBroken() {
			return false, ErrRequestIsBroken
		}
		if s.state.Load() != st || !time.Now().Before(retryUntil) {
			return false, errSlotLocked
		}
		loop += 1
	}
}

func (d *forwardSemiAsync) process(s *Slot, st *slotState, r *Request, hkey []byte) (_ *BackendConn, retry bool, _ error) {
	if st.backendBC == nil {
		log.Debugf("slot-%04d is not ready: hash key = '%s'",
			s.id, hkey)
		return nil, false, ErrSlotIsNotReady
	}
	if st.migrateBC != nil && r.requiresReplica() {
		r.readRule.rejected.Add(1)
		return nil, false, errNoReplica
	}
	if st.migrateBC != nil && hkey != nil {
		resp, moved, err := d.slotsmgrtExecWrapperTrace(s, st, hkey, r.Database, r.Seed16(), r.Multi, r.ACLIdentity, r.latency, r.resp3)
		switch {
		case err != nil:
			log.Debugf("slot-%04d migrate from = %s to %s failed: hash key = '%s', error = %s",
				s.id, st.migrateBC.Addr(), st.backendBC.Addr(), hkey, err)
			return nil, false, err
		case !moved:
			switch {
			case resp != nil:
				r.Resp = resp
				return nil, false, nil
			}
			return nil, true, nil
		}
	}
	bc, e := d.forward2(s, st, r)
	return bc, false, e
}

type forwardHelper struct {
}

func (d *forwardHelper) slotsmgrt(s *Slot, st *slotState, hkey []byte, database int32, seed uint) error {
	m := newRequest()
	m.Multi = []*redis.Resp{
		redis.NewBulkBytes(cmdSlotsMgrttagOne),
		redis.NewBulkBytes(st.backendBC.host),
		redis.NewBulkBytes(st.backendBC.port),
		redis.NewBulkBytes(cmdSlotsMgrttagTimeout),
		redis.NewBulkBytes(hkey),
	}

	st.migrateBC.BackendConn(database, seed, true).PushBack(m)

	m.Batch.Wait()

	if err := m.Err; err != nil {
		return err
	}
	switch resp := m.Resp; {
	case resp == nil:
		return ErrRespIsRequired
	case resp.IsError():
		return fmt.Errorf("bad slotsmgrt resp: %s", resp.Value)
	case resp.IsInt():
		if n, err := redis.Btoi64(resp.Value); err != nil || n < 0 {
			return fmt.Errorf("bad slotsmgrt resp: invalid migrated key count")
		}
		log.Debugf("slot-%04d migrate from %s to %s: hash key = %s, database = %d, resp = %s",
			s.id, st.migrateBC.Addr(), st.backendBC.Addr(), hkey, database, resp.Value)
		return nil
	default:
		return fmt.Errorf("bad slotsmgrt resp: should be integer, but got %s", resp.Type)
	}
}

func (d *forwardHelper) slotsmgrtExecWrapper(s *Slot, st *slotState, hkey []byte, database int32, seed uint, multi []*redis.Resp, identity *SessionACLIdentity) (_ *redis.Resp, moved bool, _ error) {
	return d.slotsmgrtExecWrapperTrace(s, st, hkey, database, seed, multi, identity, nil, false)
}

func (d *forwardHelper) slotsmgrtExecWrapperTrace(s *Slot, st *slotState, hkey []byte, database int32, seed uint, multi []*redis.Resp, identity *SessionACLIdentity, p *latencyProbe, resp3 bool) (_ *redis.Resp, moved bool, _ error) {
	if identity != nil {
		resp, err := aclDryRunOnBackend(st.migrateBC, database, seed, identity.Username, multi)
		if err != nil || resp != nil {
			return resp, false, err
		}
	}
	m := newRequest()
	m.resp3 = resp3
	m.latency = p.child()
	m.Multi = make([]*redis.Resp, 0, 2+len(multi))
	m.Multi = append(m.Multi,
		redis.NewBulkBytes(cmdSlotsMgrtExecWrapper),
		redis.NewBulkBytes(hkey),
	)
	m.Multi = append(m.Multi, multi...)

	st.migrateBC.BackendConn(database, seed, true).PushBack(m)

	m.Batch.Wait()

	if err := m.Err; err != nil {
		return nil, false, err
	}
	switch resp := m.Resp; {
	case resp == nil:
		return nil, false, ErrRespIsRequired
	case resp.IsError():
		return nil, false, fmt.Errorf("bad slotsmgrt-exec-wrapper resp: %s", resp.Value)
	case resp.IsArray():
		if len(resp.Array) != 2 {
			return nil, false, fmt.Errorf("bad slotsmgrt-exec-wrapper resp: array.len = %d",
				len(resp.Array))
		}
		if !resp.Array[0].IsInt() || len(resp.Array[0].Value) != 1 {
			return nil, false, fmt.Errorf("bad slotsmgrt-exec-wrapper resp: type(array[0]) = %s, len(array[0].value) = %d",
				resp.Array[0].Type, len(resp.Array[0].Value))
		}
		switch resp.Array[0].Value[0] - '0' {
		case 0:
			return nil, true, nil
		case 1:
			return nil, false, nil
		case 2:
			return resp.Array[1], false, nil
		default:
			return nil, false, fmt.Errorf("bad slotsmgrt-exec-wrapper resp: [%s] %s",
				resp.Array[0].Value, resp.Array[1].Value)
		}
	default:
		return nil, false, fmt.Errorf("bad slotsmgrt-exec-wrapper resp: should be integer, but got %s", resp.Type)
	}
}

func (d *forwardHelper) forward2(s *Slot, st *slotState, r *Request) (*BackendConn, error) {
	bc, x := d.resolve(s, st, r, r.Seed16())
	if bc == nil {
		if r.requiresReplica() {
			r.readRule.rejected.Add(1)
			return nil, errNoReplica
		}
		return nil, ErrSlotIsNotReady
	}
	x.commit(r)
	return bc, nil
}

// pickBackend 保留未命中读策略时的连接选择，也用于强制回主。
func (d *forwardHelper) pickBackend(s *Slot, st *slotState, database int32, seed uint, identity *SessionACLIdentity, masterOnly bool) *BackendConn {
	// Sentinel 只确认主库。切换前的副本列表等 Dashboard 重新下发后才能使用。
	if st.migrateBC == nil && !st.switched && !masterOnly && len(st.replicaGroups) != 0 {
		for _, group := range st.replicaGroups {
			var i = seed
			for range group {
				i = (i + 1) % uint(len(group))
				if identity != nil && s.router != nil {
					if bc := s.router.userBackendConn(group[i].Addr(), database, seed, true, identity, false); bc != nil {
						return bc
					}
					continue
				}
				if bc := group[i].BackendConn(database, seed, false); bc != nil {
					return bc
				}
			}
		}
	}
	if identity != nil && s.router != nil {
		return s.router.userBackendConn(st.backendBC.Addr(), database, seed, false, identity, true)
	}
	return st.backendBC.BackendConn(database, seed, true)
}

// multikeyAggregateEnabled reports whether P4 aggregation is switched on. It is
// off by default; see proxy_multikey_aggregate in Config.
func (s *Router) multikeyAggregateEnabled() bool {
	return s != nil && s.config != nil && s.config.ProxyMultiKeyAggregate
}

// tryAcquireRoutingSnapshot is acquireRoutingSnapshot without the wait. It is
// the only snapshot acquisition a caller that must never block may use: a
// multi-key aggregation (which already holds the account of another key of the
// slot) and the single-threaded reactor fast path (which cannot read the reply
// that would release the account it is waiting for).
//
// Waiting for a slot while another key of that slot (or of any other slot) is
// already accounted deadlocks against the P2 fence: blockAndWait drains the
// in-flight accounts before it releases the backend connections, and an
// account whose request is only queued after the wait cannot drain. A caller
// that gets ok=false must therefore take the ordinary per-key path, which
// blocks exactly like a single-key command always has (and holds no account
// while it waits), or hand the request to the reactor's slow path.
//
// The increment precedes the snapshot load for the same reason as in
// acquireRoutingSnapshot: a reader that observes the unlocked snapshot has
// published its increment before blockAndWait's drain can look at the counter,
// and a reader that observes the locked snapshot backs out immediately without
// ever touching a backend connection.
func (s *Slot) tryAcquireRoutingSnapshot(r *Request) (*slotState, *slotStripe, bool) {
	stripe := s.stripeFor(r)
	stripe.inflight.Add(1)
	if st := s.state.Load(); !st.locked {
		return st, stripe, true
	}
	stripe.inflight.Add(-1)
	return nil, nil, false
}

// aggregateTarget resolves the backend connection a single key would be sent
// to, without queueing anything and without ever blocking, and returns the
// routing-snapshot account the caller must keep until that key's sub-command
// completes. ok is false when the key must take the ordinary per-key path: an
// empty hash key, a slot that is locked right now, an empty slot, a slot that
// is migrating (those keys have to go through slotsmgrt / slotsmgrtExecWrapper
// one by one), or a backend that cannot be reached.
//
// seed is the rotation seed used for the resolution. Every unit of one plan is
// resolved with the same seed, so keys of one backend collapse onto one
// *BackendConn even when BackendPrimaryParallel > 1, and a merged group is
// pushed on exactly the connection returned here (see multiKeyPlan.dispatch).
//
// The account is what keeps the P2 fence honest for an aggregated key: it is
// incremented before the snapshot is read and released by setResponse exactly
// once, so a concurrent blockAndWait sees the merged command in flight and
// cannot release the backend connections it is using.
func (s *Router) aggregateTarget(r *Request, seed uint, hkey []byte, order msetOrder) (*BackendConn, *slotStripe, readDecision, bool) {
	if len(hkey) == 0 {
		return nil, nil, readDecision{}, false
	}
	slot := &s.slots[int(Hash(hkey)%MaxSlotNum)]
	st, stripe, ok := slot.tryAcquireRoutingSnapshot(r)
	if !ok {
		return nil, nil, readDecision{}, false
	}
	if st.backendBC == nil || st.migrateBC != nil {
		stripe.inflight.Add(-1)
		return nil, nil, readDecision{}, false
	}
	// 与普通分片共用选址逻辑，仅在实际投递时更新分布计数。
	bc, decision := (&forwardHelper{}).resolve(slot, st, r, seed)
	if bc == nil {
		stripe.inflight.Add(-1)
		return nil, nil, readDecision{}, false
	}
	return order.bind(st, bc), stripe, decision, true
}

// multiKeyGroup is one backend target of a multi-key command together with the
// original positions (idx) of the keys that resolved to it, in argv order.
type multiKeyGroup struct {
	read   readDecision
	bc     *BackendConn
	idx    []int
	fences []*slotStripe
}

// multiKeyPlan is the routing decision of one multi-key command. Every unit
// (one key, or one key/value pair for MSET) lands either in exactly one group
// or in failed, which means "dispatch it through the ordinary per-key path".
//
// seed is the rotation seed shared by every unit, so grouping and dispatch
// resolve connections identically (see aggregateTarget). With several parallel
// connections per backend the merged group therefore uses one of them, chosen
// by this seed: a merged command is a single command on a single connection,
// and every parallel connection of a shard reaches the same backend and
// database, so the client-visible result does not depend on the choice.
type multiKeyPlan struct {
	d      *Router
	seed   uint
	order  msetOrder
	groups []*multiKeyGroup
	byBC   map[*BackendConn]*multiKeyGroup
	failed []int
}

func newMultiKeyPlan(d *Router, seed uint) *multiKeyPlan {
	return &multiKeyPlan{d: d, seed: seed, byBC: make(map[*BackendConn]*multiKeyGroup)}
}

// add resolves one unit and records where it must be routed. parent supplies
// the routing identity of the whole command (database, ACL identity, master
// only); it is not the request that is dispatched for the unit.
func (p *multiKeyPlan) add(i int, parent *Request, hkey []byte) {
	if p.order == nil && parent.OpStr == "MSET" && p.d.pool.primary.parallel > 1 {
		p.order = make(msetOrder)
	}
	bc, fence, decision, ok := p.d.aggregateTarget(parent, p.seed, hkey, p.order)
	if !ok {
		p.failed = append(p.failed, i)
		return
	}
	g := p.byBC[bc]
	if g == nil {
		g = &multiKeyGroup{bc: bc, read: decision}
		p.byBC[bc] = g
		p.groups = append(p.groups, g)
	}
	g.idx = append(g.idx, i)
	g.fences = append(g.fences, fence)
}

// release drops every routing account the plan still holds. It is called when
// the command aborts before its merged sub-commands were queued; an account
// that was already transferred to a queued request is gone from the plan, so
// the release is never doubled.
func (p *multiKeyPlan) release() {
	for _, g := range p.groups {
		for _, fence := range g.fences {
			fence.inflight.Add(-1)
		}
		g.fences = nil
	}
}

// dispatch queues the plan. Units that could not be aggregated keep the
// ordinary per-key path; every group of two or more keys becomes one merged
// sub-command on the request of its first key, carrying the whole group's
// routing accounts. build must encode dst.Multi from the original indices.
//
// The two phases are part of the deadlock-freedom argument. Phase 1 pushes
// every merged group, which transfers its routing accounts to a request the
// backend reader completes; from then on this goroutine holds no account that
// a blockAndWait is waiting for. Only phase 2 hands the remaining units to the
// ordinary per-key path, which may block on a locked slot. Pushing first also
// preserves argv order inside one merged command (a repeated key always falls
// into the same group), so MSET "later pair wins" semantics are unchanged.
//
// The callers fall back to the plain split as soon as one unit fails to
// resolve (see resolveMultiKey / dispatchMGetAggregated), so the failed branch
// below is a safety net rather than the usual path: it keeps a key that cannot
// be merged from ever being dropped.
func (p *multiKeyPlan) dispatch(sub []Request, build func(dst *Request, idx []int)) error {
	var singles []*multiKeyGroup
	for _, g := range p.groups {
		if len(g.idx) == 1 {
			// A single key: drop the probe account and take the standard
			// route, which re-reads the snapshot and re-checks migration.
			g.fences[0].inflight.Add(-1)
			g.fences = nil
			singles = append(singles, g)
			continue
		}
		dst := &sub[g.idx[0]]
		build(dst, g.idx)
		dst.aggFences = g.fences
		g.fences = nil
		g.read.commit(dst)
		g.bc.PushBack(dst)
	}
	// No account is left in the plan: every merged group transferred its
	// fences to its queued request, and a single key only held a probe.
	for _, g := range singles {
		build(&sub[g.idx[0]], g.idx)
		if err := p.d.dispatch(&sub[g.idx[0]]); err != nil {
			return err
		}
	}
	for _, i := range p.failed {
		build(&sub[i], []int{i})
		if err := p.d.dispatch(&sub[i]); err != nil {
			return err
		}
	}
	return nil
}

func (d *forwardHelper) aclDryRunOnBackend(bc *sharedBackendConn, database int32, seed uint, username string, multi []*redis.Resp) (*redis.Resp, error) {
	if bc == nil {
		return nil, ErrSlotIsNotReady
	}
	m := newRequest()
	m.Multi = make([]*redis.Resp, 0, 3+len(multi))
	m.Multi = append(m.Multi,
		redis.NewBulkBytes(cmdACL),
		redis.NewBulkBytes(cmdACLDryRun),
		redis.NewBulkBytes([]byte(username)),
	)
	m.Multi = append(m.Multi, multi...)

	bc.BackendConn(database, seed, true).PushBack(m)
	m.Batch.Wait()
	defer releaseRequest(m)

	if err := m.Err; err != nil {
		return nil, err
	}
	switch resp := m.Resp; {
	case resp == nil:
		return nil, ErrRespIsRequired
	case resp.IsError():
		return resp, nil
	case resp.IsBulkBytes():
		// Valkey 将拒绝原因编码成 bulk string。转换成单行 RESP2 错误，
		// 不允许原因中的换行符改变客户端读到的帧边界。
		reason := strings.ReplaceAll(strings.ReplaceAll(string(resp.Value), "\r", " "), "\n", " ")
		return redis.NewErrorf("NOPERM %s", reason), nil
	case resp.IsString() && string(resp.Value) == "OK":
		return nil, nil
	default:
		return nil, fmt.Errorf("bad acl dryrun resp: expected OK, got %s", resp.Type)
	}
}
