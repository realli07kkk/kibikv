package proxy

import (
	"bytes"
	"strconv"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

// RESET 是 NO_AUTH 命令。已登录账号仍执行策略及原生 ACL 校验。
// 断开独享链路，绝不在共享套接字上重置其他用户的状态。
func (s *Session) resetConnection(r *Request, d *Router) error {
	if len(r.Multi) != 1 {
		r.Resp = redis.NewErrorf("ERR wrong number of arguments for 'reset' command")
		return nil
	}
	if d.aclAuthEnabled() && s.isACLAuthorized(d) {
		r.ACLIdentity = s.getACLIdentity()
	}
	if !d.allowRequest(s, r) {
		s.rejectTransaction("RESET")
		return nil
	}
	if err := d.aclDryRunLocal(r); err != nil || r.Resp != nil {
		return err
	}
	if !s.waitForPrevious(time.Now().Add(dedicatedIOTimeout)) {
		r.Resp = redis.NewErrorf("TRYAGAIN earlier commands still pending")
		return nil
	}
	if p := s.subscriptions; p != nil {
		for _, link := range p.links {
			link.retire()
		}
		s.subscriptions = nil
		s.subCounts.Store(nil)
		s.Conn.ReaderTimeout = p.timeout
		s.feed.discardPending()
	}
	s.endTransaction()
	s.releaseDedicated()
	s.clearACLAuthorization()
	s.setDatabase(0)
	s.lastWriteMS.Store(0)
	s.resp3.Store(false)
	// 与内核一致，连接名清空，驱动库和版本仍描述同一个客户端。
	names := s.names()
	names.Name = ""
	s.clientNames.Store(&names)
	r.resp3 = false
	r.Resp = redis.NewString([]byte("RESET"))
	return nil
}

const dedicatedUnblock = "unblock"

// 只在显式启用 UNBLOCK 时，先用服务身份读取同一套接字的内核 ID 和进程代际。
// 切换到实际业务用户且验证成功后才能发送业务命令，不要求被阻塞的账号具有 INFO 权限。
func (l *dedicatedConn) setupIdentity(d *Router, r *Request, auth RedisAuthIdentity) bool {
	w := l.wire
	if !d.config.ClientUnblockEnabled || l.purpose != dedicatedBlocking && l.purpose != dedicatedUnblock {
		return w.initialize(l.db, auth) == nil
	}
	if w.initialize(0, d.config.BackendAuthIdentity()) != nil {
		return false
	}
	budget := 64 << 10
	info, err := w.call(queryArgs("INFO", "SERVER"), &budget)
	if err != nil || !info.IsBulkBytes() {
		return false
	}
	for line := range bytes.Lines(info.Value) {
		if raw, ok := bytes.CutPrefix(line, []byte("run_id:")); ok {
			l.runID = string(bytes.TrimSpace(raw))
			break
		}
	}
	if len(l.runID) != 40 {
		return false
	}
	if l.purpose == dedicatedBlocking {
		v, e := w.call(queryArgs("CLIENT", "ID"), &budget)
		if e != nil || !v.IsInt() {
			return false
		}
		l.backendID, e = strconv.ParseInt(string(v.Value), 10, 64)
		if e != nil || l.backendID <= 0 {
			return false
		}
	}
	if r.ACLIdentity == nil {
		auth = RedisAuthIdentity{}
	} else if !auth.HasAuth() {
		return false
	}
	return w.initialize(l.db, auth) == nil
}

// entries 只属于当前 Router，用户传入的 ID 永远不直接发送到 Valkey。
func (p *dedicatedPool) blockedSession(id int64) *dedicatedConn {
	p.mu.Lock()
	defer p.mu.Unlock()
	for l := range p.entries {
		if l.session == id && l.waiting && l.purpose == dedicatedBlocking && l.backendID > 0 {
			return l
		}
	}
	return nil
}

func (d *Router) unblockClient(r *Request) *redis.Resp {
	a := r.Multi
	if len(a) < 3 || len(a) > 4 {
		return redis.NewErrorf("ERR wrong number of arguments for 'client|unblock' command")
	}
	reason := "TIMEOUT"
	if len(a) == 4 {
		switch {
		case streamTokenEqual(a[3].Value, "ERROR"):
			reason = "ERROR"
		case streamTokenEqual(a[3].Value, "TIMEOUT"):
		default:
			return redis.NewErrorf("ERR CLIENT UNBLOCK reason should be TIMEOUT or ERROR")
		}
	}
	id, e := strconv.ParseInt(string(a[2].Value), 10, 64)
	if e != nil {
		return redis.NewErrorf("ERR invalid client ID")
	}
	if id <= 0 || id == r.SessionID {
		return intReply(0)
	}
	target := d.dedicated.blockedSession(id)
	if target == nil {
		return intReply(0)
	}
	addr, version, ok := d.stablePrimary(target.slot)
	if !ok || addr != target.address {
		return topologyRetry()
	}
	ctrl, fail := d.openDedicated(r, addr, target.slot, version, dedicatedUnblock, time.Now().Add(dedicatedIOTimeout))
	if fail != nil {
		return fail
	}
	defer ctrl.close()
	stripe := ctrl.pin(d, r, version)
	if stripe == nil || ctrl.runID != target.runID {
		if stripe != nil {
			stripe.inflight.Add(-1)
		}
		return topologyRetry()
	}
	defer stripe.inflight.Add(-1)
	if d.dedicated.blockedSession(id) != target || target.ctx.Err() != nil {
		return intReply(0)
	}
	budget := 16 << 10
	reply, err := ctrl.call(queryArgs("CLIENT", "UNBLOCK", strconv.FormatInt(target.backendID, 10), reason), &budget)
	if err != nil || !reply.IsError() && !reply.IsInt() {
		return redis.NewErrorf("ERR client unblock outcome unknown")
	}
	return reply
}
