package proxy

import (
	"cmp"
	"context"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

// 临时跨 slot 查询已持有各自的 slot 屏障，允许它在截止时间内退出。
// 长会话不在空闲期间占用屏障，受影响的路由变化直接撤销连接。
const (
	dedicatedPinned   = -2
	dedicatedAllSlots = -1
	dedicatedCheck    = "authorization"
	dedicatedCross    = "cross_slot"
)

type dedicatedPool struct {
	mu                                              sync.Mutex
	active                                          atomic.Int32
	stopped                                         bool
	entries                                         map[*dedicatedConn]struct{}
	users, nodes                                    map[string]int
	created, rejected, expired, invalidated, failed uint64
}

type dedicatedConn struct {
	pool                   *dedicatedPool
	ctx                    context.Context
	cancel                 context.CancelFunc
	session                int64
	db                     int32
	user, address, purpose string
	slot                   int
	writes                 *writeSlots
	opened                 time.Time
	idle                   time.Duration
	// 连接只由预约者使用。池锁保护其发布、撤销、计时和诊断快照。
	wire        *queryWire
	last        time.Time
	timer       *time.Timer
	waiting     bool
	backendID   int64
	interruptMu sync.Mutex
	interrupt   *interruptibleWait
	runID       string
}

type DedicatedStats struct {
	Limit       int            `json:"limit"`
	PerUser     int            `json:"per_user"`
	PerNode     int            `json:"per_node"`
	IdleSeconds int64          `json:"idle_seconds"`
	Active      int            `json:"active"`
	Created     uint64         `json:"created"`
	Rejected    uint64         `json:"rejected"`
	Expired     uint64         `json:"expired"`
	Invalidated uint64         `json:"invalidated"`
	Failed      uint64         `json:"failed"`
	Matched     int            `json:"matched"`
	Rows        []DedicatedRow `json:"rows"`
}
type DedicatedRow struct {
	Session   int64  `json:"session"`
	DB        int32  `json:"db"`
	User      string `json:"user"`
	Purpose   string `json:"purpose"`
	Address   string `json:"address"`
	UserCount int    `json:"user_count"`
	NodeCount int    `json:"node_count"`
	Age       int64  `json:"age"`
	Idle      int64  `json:"idle"`
	State     string `json:"state"`
}

func (p *dedicatedPool) snapshot(c *Config, rows []SessionRow, now time.Time) *DedicatedStats {
	ids := make(map[int64]bool, len(rows))
	for _, r := range rows {
		ids[r.ID] = true
	}
	p.mu.Lock()
	v := &DedicatedStats{Limit: c.DedicatedMaxConnections, PerUser: c.DedicatedMaxPerUser, PerNode: c.DedicatedMaxPerNode, IdleSeconds: int64(c.DedicatedIdleTimeout.Duration() / time.Second),
		Active: len(p.entries), Created: p.created, Rejected: p.rejected, Expired: p.expired, Invalidated: p.invalidated, Failed: p.failed, Rows: []DedicatedRow{}}
	for l := range p.entries {
		if !ids[l.session] {
			continue
		}
		state := "ready"
		if l.timer == nil {
			state = "connecting"
		} else if l.waiting {
			state = "waiting"
		}
		v.Rows = append(v.Rows, DedicatedRow{Session: l.session, User: l.user, Purpose: l.purpose, DB: l.db, Address: l.address, UserCount: p.users[l.user], NodeCount: p.nodes[l.address], Age: max(0, int64(now.Sub(l.opened)/time.Second)), Idle: max(0, int64(now.Sub(l.last)/time.Second)), State: state})
	}
	p.mu.Unlock()
	slices.SortFunc(v.Rows, func(a, b DedicatedRow) int {
		return cmp.Or(cmp.Compare(a.Session, b.Session), cmp.Compare(a.Address, b.Address), cmp.Compare(a.Purpose, b.Purpose))
	})
	v.Matched = len(v.Rows)
	v.Rows = v.Rows[:min(128, v.Matched)]
	return v
}

func (d *Router) reserveDedicated(r *Request, addr string, slot int, version uint64, purpose string) (*dedicatedConn, *redis.Resp) {
	p, c := &d.dedicated, d.config
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stopped || !d.dedicatedCurrent(r, addr, slot, version, purpose) {
		return nil, topologyRetry()
	}
	user := r.trafficUser()
	if len(p.entries) >= c.DedicatedMaxConnections || p.users[user] >= c.DedicatedMaxPerUser || p.nodes[addr] >= c.DedicatedMaxPerNode {
		p.rejected++
		return nil, redis.NewErrorf("BUSY dedicated connection limit reached")
	}
	if p.entries == nil {
		p.entries = make(map[*dedicatedConn]struct{})
		p.users = make(map[string]int)
		p.nodes = make(map[string]int)
	}
	ctx, cancel := context.WithCancel(context.Background())
	now := time.Now()
	l := &dedicatedConn{pool: p, ctx: ctx, cancel: cancel, session: r.SessionID, db: r.Database, user: user, address: addr, slot: slot, purpose: purpose, idle: c.DedicatedIdleTimeout.Duration(), opened: now, last: now}
	if purpose == dedicatedWriter {
		l.writes = &writeSlots{transaction: -1}
	}
	p.users[user]++
	p.nodes[addr]++
	p.entries[l] = struct{}{}
	p.active.Add(1)
	return l, nil
}

// 开始拨号前就占用配额。即使认证或 SELECT 尚未完成，也可被会话终止和关机中断。
func (d *Router) openDedicated(r *Request, addr string, slot int, version uint64, purpose string, deadline time.Time) (*dedicatedConn, *redis.Resp) {
	l, fail := d.reserveDedicated(r, addr, slot, version, purpose)
	if fail != nil {
		return nil, fail
	}
	return d.connectDedicated(l, r, version, deadline)
}

// 只接收已登记的预约。拨号、身份确认或拓扑检查失败时均归还配额。
func (d *Router) connectDedicated(l *dedicatedConn, r *Request, version uint64, deadline time.Time) (*dedicatedConn, *redis.Resp) {
	addr, slot, purpose := l.address, l.slot, l.purpose
	if !d.dedicatedCurrent(r, addr, slot, version, purpose) {
		l.close()
		return nil, topologyRetry()
	}
	auth := d.config.BackendAuthIdentity()
	if u := r.ACLIdentity; u != nil && purpose != dedicatedCheck {
		auth = RedisAuthIdentity{Username: u.Username, Password: string(u.Password)}
	}
	if err := auth.Validate(); err != nil {
		l.stop("failed")
		return nil, redis.NewErrorf("ERR invalid dedicated identity")
	}
	dial := net.Dialer{Deadline: deadline, Timeout: 5 * time.Second}
	var metrics *backendMetrics
	if d.metrics != nil {
		metrics = &d.metrics.dedicated
	}
	start := metrics.begin(false)
	sock, e := d.config.BackendTLS().Dial(l.ctx, &dial, "tcp", addr)
	metrics.connected(start, e)
	if e != nil {
		l.stop("failed")
		return nil, redis.NewErrorf("ERR dedicated connection failed")
	}
	if metrics != nil {
		sock = measuredDedicated{sock, metrics}
	}
	w := &queryWire{conn: sock, enc: redis.NewEncoder(sock), dec: redis.NewDecoder(sock), releasePeer: d.mirror.protectBackendPeer(sock.RemoteAddr())}
	p := l.pool
	p.mu.Lock()
	if _, ok := p.entries[l]; !ok {
		p.mu.Unlock()
		w.close()
		return nil, topologyRetry()
	}
	l.wire = w
	p.mu.Unlock()
	if sock.SetDeadline(deadline) != nil || !l.setupIdentity(d, r, auth) {
		l.stop("failed")
		return nil, redis.NewErrorf("ERR dedicated connection initialization failed")
	}
	if r.resp3 && (purpose == dedicatedTransaction || purpose == dedicatedBlocking || purpose == dedicatedWriter || purpose == dedicatedTracking || purpose == dedicatedFunctions) {
		if err := negotiateRESP3(w.enc, w.dec); err != nil {
			l.stop("failed")
			return nil, redis.NewErrorf("ERR dedicated RESP3 negotiation failed")
		}
		w.resp3 = true
	}
	p.mu.Lock()
	if _, ok := p.entries[l]; !ok || !d.dedicatedCurrent(r, addr, slot, version, purpose) {
		p.mu.Unlock()
		l.stop("revoked")
		return nil, topologyRetry()
	}
	l.last = time.Now()
	p.created++
	l.timer = time.AfterFunc(l.idle, l.expire)
	p.mu.Unlock()
	return l, nil
}

func (l *dedicatedConn) expire() {
	p := l.pool
	p.mu.Lock()
	if _, ok := p.entries[l]; !ok || l.waiting {
		p.mu.Unlock()
		return
	}
	if left := l.idle - time.Since(l.last); left > 0 {
		l.timer.Reset(left)
		p.mu.Unlock()
		return
	}
	l.detachLocked("expired")
	p.mu.Unlock()
	l.finish()
}

func (l *dedicatedConn) touch() {
	p := l.pool
	p.mu.Lock()
	l.last = time.Now()
	p.mu.Unlock()
}

// 等待阻塞命令或持续接收推送时暂停空闲计时。操作本身受独立截止时间和撤销约束。
func (l *dedicatedConn) setWaiting(on bool) {
	p := l.pool
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.entries[l]; !ok {
		return
	}
	l.waiting = on
	l.last = time.Now()
	if on {
		l.timer.Stop()
	} else {
		l.timer.Reset(l.idle)
	}
}

func (l *dedicatedConn) call(args []*redis.Resp, budget *int) (*redis.Resp, error) {
	v, err := l.wire.call(args, budget)
	if err != nil {
		l.stop("failed")
		return nil, err
	}
	l.touch()
	return v, nil
}

func (l *dedicatedConn) close() { l.stop("") }
func (l *dedicatedConn) stop(reason string) {
	l.pool.mu.Lock()
	detached := l.detachLocked(reason)
	l.pool.mu.Unlock()
	if detached {
		l.finish()
	}
}

func (l *dedicatedConn) detachLocked(reason string) bool {
	p := l.pool
	if _, ok := p.entries[l]; !ok {
		return false
	}
	if l.timer != nil {
		l.timer.Stop()
	}
	switch reason {
	case "failed":
		p.failed++
	case "expired":
		p.expired++
	case "revoked":
		p.invalidated++
	}
	delete(p.entries, l)
	p.active.Add(-1)
	p.users[l.user]--
	p.nodes[l.address]--
	if p.users[l.user] == 0 {
		delete(p.users, l.user)
	}
	if p.nodes[l.address] == 0 {
		delete(p.nodes, l.address)
	}
	return true
}

func (l *dedicatedConn) finish() {
	l.cancel()
	if l.wire != nil {
		l.wire.close()
	}
}

func (p *dedicatedPool) revoke(match func(*dedicatedConn) bool, shutdown bool) {
	if !shutdown && p.active.Load() == 0 {
		return
	}
	var revoked []*dedicatedConn
	p.mu.Lock()
	if shutdown {
		p.stopped = true
	}
	for l := range p.entries {
		if match == nil || match(l) {
			l.detachLocked("revoked")
			revoked = append(revoked, l)
		}
	}
	p.mu.Unlock()
	for _, l := range revoked {
		l.finish()
	}
}
func (p *dedicatedPool) shutdown()      { p.revoke(nil, true) }
func (p *dedicatedPool) invalidateACL() { p.revoke(nil, false) }
func (p *dedicatedPool) invalidateSlot(slot int) {
	p.revoke(func(l *dedicatedConn) bool {
		if l.writes != nil {
			if l.writes.transaction == slot {
				return false
			}
			return l.dependsOn(slot) || l.timer == nil && l.slot == slot
		}
		return l.slot == dedicatedAllSlots || l.slot == slot && l.purpose != dedicatedTransaction
	}, false)
}
func (s *Session) releaseDedicated() {
	if s.owner != nil {
		s.owner.dedicated.revoke(func(l *dedicatedConn) bool { return l.session == s.Id }, false)
	}
}
