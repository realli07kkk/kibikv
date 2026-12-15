package proxy

import (
	"bytes"
	"strconv"
	"sync"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

// 允许提前部署动态拦截规则，但策略不能自行打开命令。
var conditionalCommands = map[string]func(*Config) bool{
	"WAIT":      func(c *Config) bool { return c.WaitEnabled },
	"WAITAOF":   func(c *Config) bool { return c.WaitAOFEnabled },
	"RESET":     func(c *Config) bool { return c.SessionResetEnabled },
	"FUNCTION":  functionReadEnabled,
	"FCALL_RO":  functionReadEnabled,
	"FCALL":     func(c *Config) bool { return c.FunctionCallEnabled },
	"HELLO":     func(c *Config) bool { return c.RESP3Enabled },
	"RENAME":    sameTagWritesEnabled,
	"RENAMENX":  sameTagWritesEnabled,
	"BITOP":     sameTagWritesEnabled,
	"MSETNX":    sameTagWritesEnabled,
	"MSETEX":    sameTagWritesEnabled,
	"RESTORE":   func(c *Config) bool { return c.RestoreEnabled },
	"SCRIPT":    func(c *Config) bool { return c.ScriptLoadEnabled || c.ScriptExistsEnabled },
	"READONLY":  func(c *Config) bool { return c.ClusterDiscoveryEnabled },
	"READWRITE": func(c *Config) bool { return c.ClusterDiscoveryEnabled },
	"SENTINEL":  func(c *Config) bool { return c.SentinelDiscoveryEnabled },
	"DBSIZE":    func(c *Config) bool { return c.GlobalDBSizeEnabled },
	"SCAN":      func(c *Config) bool { return c.GlobalScanEnabled },
	"OBJECT":    func(c *Config) bool { return c.ObjectEnabled },
	"TIME":      func(c *Config) bool { return c.ProxyTimeEnabled },
	"RANDOMKEY": func(c *Config) bool { return c.GlobalRandomKeyEnabled },
}

func (d *Router) optionalCommand(op string) bool {
	enabled := conditionalCommands[op]
	return d != nil && d.config != nil && enabled != nil && enabled(d.config)
}

func queryArgs(args ...string) []*redis.Resp {
	m := make([]*redis.Resp, len(args))
	for i, arg := range args {
		m[i] = redis.NewBulkBytes([]byte(arg))
	}
	return m
}

func decimalUint(b []byte) (uint64, bool) {
	if len(b) == 0 || len(b) > 20 || b[0] == '+' || b[0] == '-' {
		return 0, false
	}
	v, e := strconv.ParseUint(string(b), 10, 64)
	return v, e == nil
}

// 全局查询会用内部 RESP2 或独享连接，无法依赖 RESP3 业务连接的入队顺序。
// 在占用全局查询名额和槽计数之前等待，超时不发送任何子请求。
func (s *Session) runGlobalQuery(r *Request, query func(*Request) *redis.Resp) *redis.Resp {
	if r.resp3 && !s.waitForPrevious(time.Now().Add(dedicatedIOTimeout)) {
		return redis.NewErrorf("TRYAGAIN earlier commands still pending")
	}
	return query(r)
}

func (d *Router) beginGlobal() bool {
	if d.globalActive.Add(1) > 16 {
		d.globalActive.Add(-1)
		return false
	}
	return true
}

func topologyRetry() *redis.Resp {
	return redis.NewErrorf("TRYAGAIN topology unstable or changed")
}

// 逐槽原子读取，不跨网络等待持有 Router.mu。路由变化的并发窗口由版本复核覆盖。
func (d *Router) stableVersion() (uint64, bool) {
	// fillSlot 在替换快照之前先递增版本。避免把旧状态绑定到新版本上。
	if !d.mu.TryRLock() {
		return 0, false
	}
	defer d.mu.RUnlock()
	if d.closed {
		return 0, false
	}
	v := d.topoVersion.Load()
	for i := range d.slots {
		st := d.slots[i].state.Load()
		if st == nil || st.locked || st.backendBC == nil || st.migrateBC != nil {
			return 0, false
		}
	}
	return v, d.topoVersion.Load() == v
}

func (d *Router) queryCurrent(r *Request, version uint64) bool {
	return d.topoVersion.Load() == version && d.identityCurrent(r)
}

func (d *Router) identityCurrent(r *Request) bool {
	if r.IsBroken() || d.backendCtx != nil && d.backendCtx.Err() != nil {
		return false
	}
	if r.ACLIdentity == nil {
		return !d.aclAuthEnabled()
	}
	return !r.ACLIdentity.Stale.Load() && d.aclIdentityCurrent(r.ACLIdentity)
}

// 获取当前主库并保留迁槽屏障，直到所有子查询返回。多个槽只能使用非阻塞的快照获取。
type primaryQuery struct {
	backend *BackendConn
	service *sharedBackendConn
	stripe  *slotStripe
	r       *Request
}

func (d *Router) primaryQuery(r *Request, id int, version uint64) (*primaryQuery, *redis.Resp) {
	slot := &d.slots[id]
	st, stripe, ok := slot.tryAcquireRoutingSnapshot(r)
	if !ok {
		return nil, topologyRetry()
	}
	if st.backendBC == nil || st.migrateBC != nil || !d.queryCurrent(r, version) {
		stripe.inflight.Add(-1)
		return nil, topologyRetry()
	}
	conn := slot.primaryBackend(st, r)
	if conn == nil {
		stripe.inflight.Add(-1)
		return nil, redis.NewErrorf("TRYAGAIN primary connection unavailable")
	}
	return &primaryQuery{conn, st.backendBC, stripe, r}, nil
}
func (q *primaryQuery) release() { q.stripe.inflight.Add(-1) }
func (q *primaryQuery) authorize(multi []*redis.Resp) *redis.Resp {
	r := q.r
	if r.ACLIdentity == nil {
		return nil
	}
	reply, e := aclDryRunOnBackend(q.service, r.Database, r.Seed16(), r.ACLIdentity.Username, multi)
	if e != nil {
		return redis.NewErrorf("ERR primary authorization unavailable")
	}
	return reply
}

// 内部读操作使用原会话的用户连接和 DB，拒绝把任一后端错误合成为部分成功。
func (q *primaryQuery) batch(commands [][]*redis.Resp) ([]*redis.Resp, *redis.Resp) {
	return q.execute(commands, FlagMasterOnly)
}

// 调用者明确选择读写标识。连接重置时不会在这里重放请求。
func (q *primaryQuery) execute(commands [][]*redis.Resp, flag OpFlag) ([]*redis.Resp, *redis.Resp) {
	return q.executeProtocol(commands, flag, false)
}
func (q *primaryQuery) executeProtocol(commands [][]*redis.Resp, flag OpFlag, resp3 bool) ([]*redis.Resp, *redis.Resp) {
	var wg sync.WaitGroup
	sub := make([]Request, len(commands))
	for i, cmd := range commands {
		m := &sub[i]
		m.Batch = &wg
		m.resp3 = resp3
		m.Database = q.r.Database
		m.SessionID = q.r.SessionID
		m.ACLIdentity = q.r.ACLIdentity
		m.OpStr = string(cmd[0].Value)
		m.OpFlag = flag
		m.Multi = cmd
		m.latency = q.r.latency.child()
		q.backend.PushBack(m)
	}
	wg.Wait()
	out := make([]*redis.Resp, len(commands))
	for i := range sub {
		m := &sub[i]
		if m.Err != nil || m.Resp == nil {
			return nil, redis.NewErrorf("ERR primary query failed")
		}
		if m.Resp.IsError() {
			if bytes.HasPrefix(m.Resp.Value, []byte("NOPERM")) {
				return nil, redis.NewErrorf("NOPERM primary query denied")
			}
			return nil, m.Resp
		}
		out[i] = m.Resp
	}
	return out, nil
}

func (q *primaryQuery) call(cmd []*redis.Resp) *redis.Resp {
	replies, e := q.batch([][]*redis.Resp{cmd})
	if e != nil {
		return e
	}
	return replies[0]
}
