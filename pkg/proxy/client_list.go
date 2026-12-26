// Copyright 2016 CodisLabs. All Rights Reserved.
// Licensed under the MIT (MIT-LICENSE.txt) license.

package proxy

import (
	"cmp"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
	"github.com/realli07kkk/kibikv/pkg/utils/sync2/atomic2"
)

type clientSessionRegistry struct {
	sync.RWMutex

	total    int64
	sessions map[int64]*Session
	drained  chan struct{} // 非空时永久停止注册，最后一个会话注销时关闭。
}

// ID 在进程内仍唯一。连接上限、查询、策略和排空都属于单个 Router。
var clientSessionID atomic2.Int64

func (r *clientSessionRegistry) counts() (int64, int64) {
	r.RLock()
	defer r.RUnlock()
	return r.total, int64(len(r.sessions))
}

func (r *clientSessionRegistry) resetTotal() {
	r.Lock()
	defer r.Unlock()
	r.total = int64(len(r.sessions))
}

func (r *clientSessionRegistry) register(s *Session, maxClients int) error {
	ip := clientIP(s)
	r.Lock()
	defer r.Unlock()
	r.total++
	if r.drained != nil {
		return ErrClosedProxy
	}
	if s.owner != nil && s.owner.sessions.drain.active(time.Now()) {
		return errProxyDraining
	}
	if len(r.sessions) >= maxClients {
		return ErrTooManySessions
	}
	if s.owner != nil && ip.IsValid() {
		m := &s.owner.sessions
		if m.access != nil && !m.access.decide(ip, time.Now().Unix(), "", true).Allowed {
			return errAccessDenied
		}
		if m.limits != nil && !m.limits.allow(ip, m.online[ip], time.Now()) {
			return errConnectionLimit
		}
		if m.online == nil {
			m.online = make(map[netip.Addr]int)
		}
		m.online[ip]++
		s.peerIP = ip
	}
	if r.sessions == nil {
		r.sessions = make(map[int64]*Session)
	}
	r.sessions[s.Id] = s
	if s.owner != nil {
		sessions.alive.Incr()
	}
	return nil
}

func (r *clientSessionRegistry) unregister(s *Session) {
	r.Lock()
	defer r.Unlock()
	if r.sessions[s.Id] != s {
		return
	}
	delete(r.sessions, s.Id)
	if r.drained != nil && len(r.sessions) == 0 {
		close(r.drained)
	}
	if s.owner != nil {
		sessions.alive.Decr()
		s.owner.sessions.closedIn += s.flow.io.In.Load()
		s.owner.sessions.closedOut += s.flow.io.Out.Load()
	}
	if s.owner != nil && s.peerIP.IsValid() {
		m := s.owner.sessions.online
		if m[s.peerIP] <= 1 {
			delete(m, s.peerIP)
		} else {
			m[s.peerIP]--
		}
	}
}

func (r *clientSessionRegistry) count() int64 {
	r.RLock()
	defer r.RUnlock()
	return int64(len(r.sessions))
}

// 更新 ACL 时按实例选中所有会话，包括使用配置副本创建的会话。
func (r *clientSessionRegistry) updateACL(enabled bool, revision int64) {
	r.RLock()
	active := make([]*Session, 0, len(r.sessions))
	for _, s := range r.sessions {
		active = append(active, s)
	}
	r.RUnlock()
	for _, s := range active {
		if enabled {
			s.markACLStale(revision)
		} else {
			s.clearACLAuthorization()
		}
	}
}

// Caller must not hold the registry lock while reading entries.
// snapshot releases the registry lock before reading each session's fields.
func (r *clientSessionRegistry) snapshot() []*Session {
	r.RLock()
	sessions := make([]*Session, 0, len(r.sessions))
	for _, s := range r.sessions {
		sessions = append(sessions, s)
	}
	r.RUnlock()

	slices.SortFunc(sessions, func(a, b *Session) int {
		return cmp.Compare(a.Id, b.Id)
	})
	return sessions
}

// Caller must not hold the registry lock while reading entries.
// snapshotByIDs releases the registry lock before reading each session's fields.
func (r *clientSessionRegistry) snapshotByIDs(ids []int64) []*Session {
	r.RLock()
	sessions := make([]*Session, 0, len(ids))
	for _, id := range ids {
		if s := r.sessions[id]; s != nil {
			sessions = append(sessions, s)
		}
	}
	r.RUnlock()

	return sessions
}

type clientListEntry struct {
	clientNames
	ID         int64
	Addr       string
	LAddr      string
	Age        int64
	Idle       int64
	RESP3      bool
	MultiCount int32
	Counts     subscriptionCounts
	Flags      string
	DB         int32
	Events     string
	Cmd        string
	User       string
}

func (s *Session) clientListEntry(now time.Time) clientListEntry {
	// The session fields are single-writer (loopReader) and atomic-read, so
	// CLIENT LIST takes no session lock.
	lastOpUnix := s.LastOpUnix.Load()
	lastOpStr := s.lastOpStr()
	database := s.database.Load()
	authorized := s.authorized.Load()

	nowUnix := now.Unix()
	age := nowUnix - s.CreateUnix
	if age < 0 {
		age = 0
	}
	idle := age
	if lastOpUnix != 0 {
		idle = nowUnix - lastOpUnix
		if idle < 0 {
			idle = 0
		}
	}

	cmd := "NULL"
	if lastOpStr != "" {
		cmd = lastOpStr
	}

	user := ""
	if identity := s.getACLIdentity(); identity != nil {
		user = identity.Username
	} else if authorized || s.config == nil || s.config.SessionAuth == "" {
		user = "default"
	}

	entry := clientListEntry{
		clientNames: s.names(),
		ID:          s.Id,
		Age:         age,
		Idle:        idle,
		RESP3:       s.resp3.Load(),
		MultiCount:  s.multiCount.Load(),
		Flags:       "N",
		DB:          database,
		Events:      "r",
		Cmd:         cmd,
		User:        user,
	}
	if counts := s.subCounts.Load(); counts != nil {
		entry.Flags = "P"
		entry.Counts = *counts
	}
	switch s.trackingFlags.Load() {
	case trackingOn:
		entry.Flags = "t"
	case trackingBcast:
		entry.Flags = "tB"
	}
	blocked := s.blocked.Load()
	if entry.MultiCount > 0 || blocked {
		if entry.Flags == "N" {
			entry.Flags = ""
		}
		if entry.MultiCount > 0 {
			entry.Flags += "x"
		}
		if blocked {
			entry.Flags += "b"
		}
	}
	if s.Conn != nil {
		s.clientAddr.once.Do(func() {
			s.clientAddr.remote = s.Conn.RemoteAddr()
			s.clientAddr.local = s.Conn.LocalAddr()
		})
		entry.Addr = s.clientAddr.remote
		entry.LAddr = s.clientAddr.local
	}
	return entry
}

func (r *clientSessionRegistry) handleRequestClient(caller *Session, req *Request) error {
	if len(req.Multi) < 2 {
		req.Resp = redis.NewErrorf("ERR wrong number of arguments for 'CLIENT' command")
		return nil
	}
	if len(req.Multi[1].Value) > 256 || strings.ContainsAny(string(req.Multi[1].Value), "\r\n") {
		req.Resp = redis.NewErrorf("ERR invalid CLIENT subcommand")
		return nil
	}
	subcmd := upperASCII(string(req.Multi[1].Value))
	switch subcmd {
	case "INFO":
		if len(req.Multi) != 2 {
			req.Resp = redis.NewErrorf("ERR wrong number of arguments for 'client|info' command")
		} else {
			req.Resp = redis.NewBulkBytes(formatClientList([]clientListEntry{caller.clientListEntry(time.Now())}))
		}
		return nil
	case "LIST":
		return r.handleRequestClientList(caller, req)
	default:
		req.Resp = r.clientExtension(caller, subcmd, req.Multi[2:])
		if req.Resp == nil {
			req.Resp = redis.NewErrorf("ERR unsupported CLIENT subcommand '%s'", string(req.Multi[1].Value))
		}
		return nil
	}
}

func (r *clientSessionRegistry) handleRequestClientList(caller *Session, req *Request) error {
	filters, e := parseClientFilters(caller, req.Multi[2:], false)
	if e != nil {
		req.Resp = e
		return nil
	}
	var buf []byte
	if len(req.Multi) == 2 {
		buf = newClientListBuffer(int(r.count()))
	}
	r.visitClients(caller, filters, func(_ *Session, entry clientListEntry) { buf = appendClientListEntry(buf, entry) })
	if len(buf) == 0 {
		buf = nil
	}
	req.Resp = redis.NewBulkBytes(buf)
	return nil
}

func newClientListBuffer(n int) []byte {
	if n == 0 {
		// 与原 bytes.Buffer 零值一致，空结果在 RESP2 中编码为 null bulk。
		return nil
	}
	// 常见 IPv4 连接每行约 200 字节，长地址和用户名按需扩容。
	return make([]byte, 0, n*208)
}

func formatClientList(entries []clientListEntry) []byte {
	b := newClientListBuffer(len(entries))
	for _, e := range entries {
		b = appendClientListEntry(b, e)
	}
	return b
}

func appendClientListEntry(b []byte, e clientListEntry) []byte {
	b = append(b, "id="...)
	b = strconv.AppendInt(b, e.ID, 10)
	b = append(b, " addr="...)
	b = append(b, e.Addr...)
	b = append(b, " laddr="...)
	b = append(b, e.LAddr...)
	b = append(b, " name="...)
	b = append(b, e.Name...)
	if e.Library != "" {
		b = append(b, " lib-name="...)
		b = append(b, e.Library...)
	}
	if e.Version != "" {
		b = append(b, " lib-ver="...)
		b = append(b, e.Version...)
	}
	b = append(b, " age="...)
	b = strconv.AppendInt(b, e.Age, 10)
	b = append(b, " idle="...)
	b = strconv.AppendInt(b, e.Idle, 10)
	b = append(b, " flags="...)
	b = append(b, e.Flags...)
	b = append(b, " db="...)
	b = strconv.AppendInt(b, int64(e.DB), 10)
	for i, label := range [...]string{" sub=", " psub=", " ssub="} {
		b = append(b, label...)
		b = strconv.AppendInt(b, int64(e.Counts[i]), 10)
	}
	b = append(b, " multi="...)
	b = strconv.AppendInt(b, int64(e.MultiCount)-1, 10)
	b = append(b, " qbuf=0 qbuf-free=0 obl=0 oll=0 omem=0 events="...)
	b = append(b, e.Events...)
	b = append(b, " cmd="...)
	b = append(b, e.Cmd...)
	b = append(b, " user="...)
	b = append(b, e.User...)
	if e.RESP3 {
		if strings.Contains(e.Flags, "t") {
			return append(b, " redir=0 resp=3\n"...)
		}
		return append(b, " redir=-1 resp=3\n"...)
	}
	return append(b, " redir=-1 resp=2\n"...)
}
