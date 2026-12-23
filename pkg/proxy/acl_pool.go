package proxy

import (
	"errors"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

var errACLPoolFull = errors.New("BUSY ACL backend connection limit reached")

// 只统计 ACL 用户共享连接。服务连接、独享连接有各自的所有权和预算。
// 限额跨 DB、主副池和协议，密码轮换中的新旧凭据也共享同一用户名额度。
type aclPoolQuota struct {
	mu                         sync.Mutex
	users, nodes               map[string]int
	active                     int
	created, rejected, evicted uint64
	reconnects                 atomic.Uint64
	lastUsed                   atomic.Int64
}

type ACLPoolStats struct {
	Active       int    `json:"active"`
	Limit        int    `json:"limit"`
	PerUser      int    `json:"per_user"`
	PerNode      int    `json:"per_node"`
	IdleSeconds  int64  `json:"idle_seconds"`
	Created      uint64 `json:"created"`
	Rejected     uint64 `json:"rejected"`
	Evicted      uint64 `json:"evicted"`
	Reconnects   uint64 `json:"reconnects"`
	LastUsedUnix int64  `json:"last_used_unix,omitempty"`
}

func (q *aclPoolQuota) stats(c *Config) ACLPoolStats {
	q.mu.Lock()
	defer q.mu.Unlock()
	return ACLPoolStats{Active: q.active, Limit: c.ACLBackendMaxConnections, PerUser: c.ACLBackendMaxPerUser, PerNode: c.ACLBackendMaxPerNode, IdleSeconds: int64(c.ACLBackendIdleTimeout.Duration() / time.Second),
		Created: q.created, Rejected: q.rejected, Evicted: q.evicted, Reconnects: q.reconnects.Load(), LastUsedUnix: q.lastUsed.Load()}
}

func (q *aclPoolQuota) reserve(c *Config, user, addr string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if c.ACLBackendMaxConnections > 0 && q.active >= c.ACLBackendMaxConnections ||
		c.ACLBackendMaxPerUser > 0 && q.users[user] >= c.ACLBackendMaxPerUser ||
		c.ACLBackendMaxPerNode > 0 && q.nodes[addr] >= c.ACLBackendMaxPerNode {
		q.rejected++
		return false
	}
	if q.users == nil {
		q.users = make(map[string]int)
		q.nodes = make(map[string]int)
	}
	q.users[user]++
	q.nodes[addr]++
	q.active++
	q.created++
	return true
}

// 后端协程退出时才退还额度，重连不重复占用。RESP3 子连接单独占一个名额。
func (q *aclPoolQuota) release(user, addr string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.active--
	q.users[user]--
	q.nodes[addr]--
	if q.users[user] == 0 {
		delete(q.users, user)
	}
	if q.nodes[addr] == 0 {
		delete(q.nodes, addr)
	}
}

// 同一并行序号的两个协议共享空闲期。选路到入队、入队到配对回复分别持有引用。
// 新借用在池锁内登记，最后一个引用离开之前回收器不能摘掉该序号。
type aclLane struct {
	quota *aclPoolQuota
	refs  atomic.Int64
	last  atomic.Int64
}

func (l *aclLane) release() {
	ns := redis.NowUnixNano()
	l.last.Store(ns)
	// 监控只需要秒精度。每秒更新一次，不用在统计时遍历所有用户和 DB。
	if q := l.quota; q != nil {
		sec := ns / int64(time.Second)
		for prev := q.lastUsed.Load(); sec > prev; prev = q.lastUsed.Load() {
			if q.lastUsed.CompareAndSwap(prev, sec) {
				break
			}
		}
	}
	l.refs.Add(-1)
}

type aclBorrows struct {
	mu     sync.Mutex
	first  *aclLane
	others []*aclLane
	seen   map[*aclLane]struct{}
	denied atomic.Bool
}

func (b *aclBorrows) hold(l *aclLane) {
	if b == nil {
		l.last.Store(redis.NowUnixNano())
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.first == l {
		return
	}
	if b.first == nil {
		b.first = l
	} else {
		// 一次跨大量 slot 的请求只为每条实际连接持有一个引用。
		if len(b.others) < 8 {
			if slices.Contains(b.others, l) {
				return
			}
		} else {
			if len(b.others) == 8 {
				if b.seen == nil {
					b.seen = make(map[*aclLane]struct{}, 16)
				}
				for _, prev := range b.others {
					b.seen[prev] = struct{}{}
				}
			}
			if _, ok := b.seen[l]; ok {
				return
			}
			b.seen[l] = struct{}{}
		}
		b.others = append(b.others, l)
	}
	l.refs.Add(1)
}

func (b *aclBorrows) release() {
	if b.first != nil {
		b.first.release()
		b.first = nil
	}
	for _, l := range b.others {
		l.release()
	}
	if cap(b.others) > 256 {
		b.others = nil
		b.seen = nil
	} else {
		clear(b.others)
		b.others = b.others[:0]
		clear(b.seen)
	}
	b.denied.Store(false)
}

// ACL 池按真正使用的 DB 和并行序号创建连接。空位不占连接额度，选主不跨队列回退。
func (p *sharedBackendConnPool) userConn(addr string, db int32, seed uint, replica, must, resp3 bool, borrow *aclBorrows) *BackendConn {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || db < 0 || db >= p.config.BackendNumberDatabases {
		return nil
	}
	shared := p.pool[addr]
	index := int(seed % uint(p.parallel))
	var lanes []*BackendConn
	if shared != nil {
		if v := shared.conns[db].Load(); v != nil {
			lanes = *v
		}
	}
	if lanes == nil || lanes[index] == nil {
		if p.quota.reserve(p.config, p.auth.Username, addr) {
			if shared == nil {
				shared = newSharedBackendConn(addr, p)
				p.pool[addr] = shared
			}
			lane := &aclLane{quota: p.quota}
			lane.last.Store(redis.NowUnixNano())
			next := make([]*BackendConn, p.parallel)
			copy(next, lanes)
			next[index] = newLeasedBackend(p.ctx, addr, int(db), p.config, p.auth, p.mirror, resp3, lane, p.metrics)
			shared.conns[db].Store(&next)
			lanes = next
		} else if borrow != nil && !replica {
			borrow.denied.Store(true)
		}
	}
	if lanes == nil {
		return nil
	}
	if bc := lanes[index]; bc != nil && (must || bc.IsConnected()) {
		borrow.hold(bc.lane)
		return bc
	}
	if replica {
		for _, bc := range lanes {
			if bc != nil && bc.IsConnected() {
				borrow.hold(bc.lane)
				return bc
			}
		}
	}
	return nil
}

func (p *sharedBackendConnPool) expireIdle(cutoff int64) (int, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	expired := 0
	for addr, shared := range p.pool {
		active := false
		for i := range shared.conns {
			set := shared.conns[i].Load()
			if set == nil {
				continue
			}
			var next []*BackendConn
			kept := 0
			for j, bc := range *set {
				if bc == nil {
					continue
				}
				if bc.lane == nil || bc.lane.refs.Load() != 0 || bc.lane.last.Load() > cutoff {
					kept++
					continue
				}
				if next == nil {
					next = slices.Clone(*set)
				}
				next[j] = nil
				expired++
				if bc.twin.Load() != nil {
					expired++
				}
				bc.Close()
			}
			if kept == 0 {
				shared.conns[i].Store(nil)
			} else {
				active = true
				if next != nil {
					shared.conns[i].Store(&next)
				}
			}
		}
		if !active {
			delete(p.pool, addr)
			shared.closeAll()
		}
	}
	if len(p.pool) == 0 {
		p.closed = true
		p.retired.Store(true)
	}
	return expired, p.closed
}

func (d *Router) expireIdleACL(now time.Time) {
	idle := d.config.ACLBackendIdleTimeout.Duration()
	if idle <= 0 {
		return
	}
	cutoff := now.Add(-idle).UnixNano()
	d.userPools.mu.Lock()
	defer d.userPools.mu.Unlock()
	snap := d.userPools.snapshot.Load()
	expired := 0
	sweep := func(m map[userBackendPoolKey]*sharedBackendConnPool) map[userBackendPoolKey]*sharedBackendConnPool {
		var next map[userBackendPoolKey]*sharedBackendConnPool
		for key, p := range m {
			n, empty := p.expireIdle(cutoff)
			expired += n
			if empty {
				if next == nil {
					next = maps.Clone(m)
				}
				delete(next, key)
			}
		}
		if next == nil {
			return m
		}
		return next
	}
	a, b := sweep(snap.primary), sweep(snap.replica)
	if len(a) != len(snap.primary) || len(b) != len(snap.replica) {
		d.userPools.snapshot.Store(newUserPoolSnapshot(a, b))
	}
	d.aclPools.mu.Lock()
	d.aclPools.evicted += uint64(expired)
	d.aclPools.mu.Unlock()
}

func (s *Proxy) sweepACLConnections(idle time.Duration) {
	tick := time.NewTicker(max(time.Second, min(time.Minute, idle/2)))
	defer tick.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case now := <-tick.C:
			s.router.expireIdleACL(now)
		}
	}
}
