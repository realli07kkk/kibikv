package proxy

import (
	"strconv"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
	"github.com/realli07kkk/kibikv/pkg/utils"
)

// HELLO 在当前业务会话协商。后端连接自行握手，绝不转发客户端的 HELLO AUTH。
func (s *Session) hello(r *Request, d *Router) *redis.Resp {
	a := r.Multi
	r.Multi = a[:1:1]
	version := 2
	if r.resp3 {
		version = 3
	}
	if len(a) > 1 {
		switch string(a[1].Value) {
		case "2":
			version = 2
		case "3":
			version = 3
		default:
			return redis.NewErrorf("NOPROTO unsupported protocol version")
		}
	}
	var user, password, name *redis.Resp
	for i := 2; i < len(a); {
		switch {
		case streamTokenEqual(a[i].Value, "AUTH") && i+2 < len(a) && user == nil:
			user, password = a[i+1], a[i+2]
			i += 3
		case streamTokenEqual(a[i].Value, "SETNAME") && i+1 < len(a) && name == nil:
			name = a[i+1]
			if !s.config.ClientExtensionsEnabled || !validClientField(name.Value) {
				return redis.NewErrorf("ERR HELLO SETNAME disabled or invalid")
			}
			i += 2
		default:
			return redis.NewErrorf("ERR syntax error in HELLO options")
		}
	}
	if !s.waitForPrevious(time.Now().Add(dedicatedIOTimeout)) {
		return redis.NewErrorf("TRYAGAIN earlier commands still pending")
	}
	// 在临时会话上复用 AUTH 的密码校验、绑定 DB 和防暴破。只有完整协商通过才发布新身份。
	candidate := &Session{config: s.config, authBruteforce: s.authBruteforce, Conn: s.Conn}
	candidate.setACLIdentity(s.getACLIdentity())
	candidate.setAuthorized(s.isAuthorized())
	candidate.setDatabase(s.getDatabase())
	acl := d.aclAuthEnabled()
	if user != nil {
		auth := &Request{OpStr: "AUTH", Multi: queryArgs("AUTH")}
		if acl {
			auth.Multi = append(auth.Multi, user)
		} else if string(user.Value) != defaultACLUser {
			return redis.NewErrorf("WRONGPASS invalid username-password pair or user is disabled")
		}
		auth.Multi = append(auth.Multi, password)
		if e := candidate.handleAuth(auth, d); e != nil {
			return redis.NewErrorf("ERR HELLO authentication failed")
		}
		if auth.Resp.IsError() {
			return auth.Resp
		}
	}
	if acl {
		if !candidate.isACLAuthorized(d) {
			return redis.NewErrorf("NOAUTH Authentication required")
		}
		r.ACLIdentity = candidate.getACLIdentity()
	} else if s.config.SessionAuth != "" && !candidate.isAuthorized() {
		return redis.NewErrorf("NOAUTH Authentication required")
	}
	r.Database = candidate.getDatabase()
	r.Multi = queryArgs("HELLO", strconv.Itoa(version))
	if !d.allowRequest(s, r) {
		return r.Resp
	}
	if fail := authorizeLocalResponse(d, r); fail.IsError() {
		return fail
	}
	if name != nil {
		check := &Request{SessionID: s.Id, Database: r.Database, OpStr: "CLIENT", Multi: append(queryArgs("CLIENT", "SETNAME"), name), ACLIdentity: r.ACLIdentity}
		if policy := d.commands.Load(); policy != nil && !policy.allow(&requestFacts{router: d, session: s, r: check}, time.Now().Unix()) {
			r.commandBlocked = true
			return redis.NewErrorf(commandDenied)
		}
		if fail := authorizeLocalResponse(d, check); fail.IsError() {
			return fail
		}
	}
	if acl != d.aclAuthEnabled() || acl && !d.aclIdentityCurrent(r.ACLIdentity) {
		return redis.NewErrorf("NOAUTH Authentication required")
	}
	if s.writes != nil && (user != nil || r.resp3 != (version == 3)) {
		s.writes.close()
		s.writes = nil
	}
	s.setACLIdentity(r.ACLIdentity)
	s.setDatabase(r.Database)
	s.setAuthorized(true)
	if name != nil {
		fields := s.names()
		fields.Name = string(name.Value)
		s.clientNames.Store(&fields)
	}
	r.resp3 = version == 3
	s.resp3.Store(r.resp3)
	reply := arrayReply(
		// 客户端可按 HELLO 的 server 字段识别代理，保持线协议兼容。
		bulkReply("server"), bulkReply("codis-proxy"),
		bulkReply("version"), bulkReply(utils.Version),
		bulkReply("proto"), intReply(int64(version)),
		bulkReply("id"), intReply(s.Id),
		bulkReply("mode"), bulkReply("standalone"),
		bulkReply("role"), bulkReply("master"),
		bulkReply("modules"), redis.NewArray([]*redis.Resp{}),
	)
	if r.resp3 {
		reply.Type = redis.TypeMap
	}
	return reply
}
