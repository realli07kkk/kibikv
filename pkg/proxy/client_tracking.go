package proxy

import (
	"slices"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

const (
	dedicatedTracking = "tracking"
	trackingOn        = 1
	trackingBcast     = 2
)

// 仅会话读循环修改。每个主库使用原生跟踪表和业务身份，Proxy 不保存客户端读过的键。
type trackingState struct {
	router        *Router
	version       uint64
	links         map[string]*trackingLink
	bcast, noLoop bool
	mode, next    string
	prefixes      []string
	rejected      bool // 某一分片未发出时不投递镜像。
}

func (s *Session) prepareTracked(r *Request) bool {
	if _, known := opTable[r.OpStr]; !known {
		r.Resp = redis.NewErrorf("ERR unknown command while CLIENT TRACKING is active")
		return false
	}
	switch r.OpStr {
	case "FCALL", "FCALL_RO", "EVAL", "EVALSHA", "EVAL_RO", "EVALSHA_RO":
	default:
		if r.keysForPolicy().n == 0 {
			return true
		}
	}
	// Sentinel 重复发布相同主地址也会递增拓扑版本。实际切换 slot 会撤销全部跟踪连接。
	// 只有主库集合不变且原连接均未撤销，才允许沿用新的版本号。
	t := s.tracking
	if t.router.topoVersion.Load() != t.version {
		plan, fail := t.router.planPrimaries()
		if fail != nil || len(plan.nodes) != len(t.links) {
			r.Resp = topologyRetry()
			return false
		}
		for _, node := range plan.nodes {
			if l := t.links[node.address]; l == nil || l.ctx.Err() != nil {
				r.Resp = topologyRetry()
				return false
			}
		}
		t.version = plan.version
	}
	if !s.hasBufferedCommands() && !s.waitForPrevious(time.Now().Add(dedicatedIOTimeout)) {
		r.Resp = redis.NewErrorf("TRYAGAIN earlier commands still pending")
		return false
	}
	// 键可能在后端返回和前端排队之间被修改。保证失效帧不会越过本次读取结果。
	s.feed.pause()
	s.tracking.rejected = false
	r.resumeFeed = true
	r.tracking = s.tracking
	return true
}

func (s *Session) trackingCommand(d *Router, r *Request) bool {
	if len(r.Multi) < 2 || len(r.Multi[1].Value) > 12 {
		return false
	}
	sub := upperASCII(string(r.Multi[1].Value))
	a := r.Multi[2:]
	t := s.tracking
	switch sub {
	case "TRACKING":
		r.Resp = s.setTracking(d, r, a)
	case "TRACKINGINFO", "GETREDIR":
		if len(a) != 0 {
			r.Resp = redis.NewErrorf("ERR wrong number of arguments for 'client|%s'", sub)
		} else if sub == "GETREDIR" {
			r.Resp = t.redirect()
		} else {
			r.Resp = t.info(r.resp3, r.cacheNext)
		}
	case "CACHING":
		if t == nil || len(a) != 1 || t.mode == "" || !streamTokenEqual(a[0].Value, t.mode) {
			r.Resp = redis.NewErrorf("ERR CLIENT CACHING requires YES with OPTIN or NO with OPTOUT")
		} else {
			// 分片确定后，才在对应的每条跟踪连接上发送一次 CACHING。
			t.next = t.mode
			r.Resp = RespOK
		}
	default:
		return false
	}
	return true
}

func (t *trackingState) redirect() *redis.Resp {
	if t == nil {
		return intReply(-1)
	}
	return intReply(0)
}

func (t *trackingState) info(resp3 bool, next string) *redis.Resp {
	flags := queryArgs("off")
	prefixes := []*redis.Resp{}
	if t != nil {
		flags = queryArgs("on")
		if t.bcast {
			flags = append(flags, bulkReply("bcast"))
			prefixes = queryArgs(t.prefixes...)
		}
		if t.mode == "YES" {
			flags = append(flags, bulkReply("optin"))
		}
		if t.mode == "NO" {
			flags = append(flags, bulkReply("optout"))
		}
		if next == "YES" {
			flags = append(flags, bulkReply("caching-yes"))
		}
		if next == "NO" {
			flags = append(flags, bulkReply("caching-no"))
		}
		if t.noLoop {
			flags = append(flags, bulkReply("noloop"))
		}
	}
	f := redis.NewArray(flags)
	reply := arrayReply(bulkReply("flags"), f, bulkReply("redirect"), t.redirect(), bulkReply("prefixes"), redis.NewArray(prefixes))
	if resp3 {
		f.Type = redis.TypeSet
		reply.Type = redis.TypeMap
	}
	return reply
}

func parseTracking(d *Router, r *Request, a []*redis.Resp) (*trackingState, *redis.Resp) {
	bad := func() (*trackingState, *redis.Resp) {
		return nil, redis.NewErrorf("ERR invalid CLIENT TRACKING options")
	}
	t := &trackingState{router: d, links: make(map[string]*trackingLink)}
	if len(a) > 132 {
		return bad()
	}
	for i := 0; i < len(a); i++ {
		if len(a[i].Value) > 8 {
			return bad()
		}
		switch upperASCII(string(a[i].Value)) {
		case "REDIRECT":
			return nil, redis.NewErrorf("ERR CLIENT TRACKING REDIRECT is not supported")
		case "BCAST":
			if !d.config.ClientTrackingBcastEnabled || r.ACLIdentity != nil {
				return nil, redis.NewErrorf("NOPERM tracking BCAST requires explicit permission and a shared identity")
			}
			t.bcast = true
		case "NOLOOP":
			if d.config.writeBarriers() {
				return nil, redis.NewErrorf("ERR NOLOOP unavailable with separate WAIT connections")
			}
			t.noLoop = true
		case "OPTIN":
			if t.mode == "NO" {
				return bad()
			}
			t.mode = "YES"
		case "OPTOUT":
			if t.mode == "YES" {
				return bad()
			}
			t.mode = "NO"
		case "PREFIX":
			i++
			if i >= len(a) || len(a[i].Value) > 4096 || len(t.prefixes) >= 64 {
				return bad()
			}
			t.prefixes = append(t.prefixes, string(a[i].Value))
		default:
			return bad()
		}
	}
	if t.bcast && t.mode != "" || !t.bcast && len(t.prefixes) != 0 {
		return bad()
	}
	if t.bcast && len(t.prefixes) == 0 {
		t.prefixes = []string{""}
	}
	slices.Sort(t.prefixes)
	return t, nil
}

func (s *Session) setTracking(d *Router, r *Request, a []*redis.Resp) *redis.Resp {
	if len(a) == 0 || !streamTokenEqual(a[0].Value, "ON") && !(len(a) == 1 && streamTokenEqual(a[0].Value, "OFF")) {
		return redis.NewErrorf("ERR expected CLIENT TRACKING ON [options] or OFF")
	}
	deadline := time.Now().Add(dedicatedIOTimeout)
	if !s.waitForPrevious(deadline) {
		return redis.NewErrorf("TRYAGAIN earlier commands still pending")
	}
	if streamTokenEqual(a[0].Value, "OFF") {
		s.stopTracking()
		return RespOK
	}
	if !r.resp3 || s.feed == nil || s.subscriptions != nil || s.tracking != nil {
		return redis.NewErrorf("ERR CLIENT TRACKING ON requires an unsubscribed RESP3 session with tracking off")
	}
	t, fail := parseTracking(d, r, a[1:])
	if fail != nil {
		return fail
	}
	plan, fail := d.planPrimaries()
	if fail != nil {
		return fail
	}
	t.version = plan.version
	defer func() {
		if s.tracking != t {
			t.close()
		}
	}()
	for _, node := range plan.nodes {
		l, fail := d.openDedicated(r, node.address, dedicatedAllSlots, t.version, dedicatedTracking, deadline)
		if fail != nil {
			return fail
		}
		t.links[node.address] = &trackingLink{dedicatedConn: l}
		l.setWaiting(true)
		budget := 64 << 10
		v, err := l.call(r.Multi, &budget)
		if err != nil {
			return redis.NewErrorf("ERR tracking activation failed")
		}
		if v.IsError() {
			return v
		}
		if !v.IsString() || string(v.Value) != "OK" || l.wire.conn.SetDeadline(time.Time{}) != nil {
			return redis.NewErrorf("ERR invalid tracking confirmation")
		}
	}
	if !d.queryCurrent(r, t.version) {
		return topologyRetry()
	}
	// 全部主库确认前不启动推送。初始化失败关闭全部已建立连接。
	s.feed.pause()
	r.resumeFeed = true
	s.tracking = t
	if t.bcast {
		s.trackingFlags.Store(trackingBcast)
	} else {
		s.trackingFlags.Store(trackingOn)
	}
	for _, l := range t.links {
		l.start(s)
	}
	return RespOK
}

func (s *Session) stopTracking() {
	if t := s.tracking; t != nil {
		t.close()
		s.tracking = nil
		s.trackingFlags.Store(0)
	}
}

func (t *trackingState) close() {
	for _, l := range t.links {
		l.retired.Store(true)
		l.close()
	}
	for _, l := range t.links {
		if l.finished != nil {
			<-l.finished
		}
	}
}
