package proxy

import (
	"errors"
	"net"
	"strconv"
	"time"

	"github.com/CodisLabs/codis/pkg/proxy/redis"
)

// 限时运算用短连接。超过预算可以直接断开，避免破坏共享连接上的其他请求。
type queryWire struct {
	conn        net.Conn
	enc         *redis.Encoder
	dec         *redis.Decoder
	releasePeer func()
}

func (w *queryWire) close() {
	w.conn.Close()
	if w.releasePeer != nil {
		w.releasePeer()
	}
}

func (w *queryWire) call(args []*redis.Resp, budget *int) (*redis.Resp, error) {
	if e := w.enc.EncodeMultiBulk(args, true); e != nil {
		return nil, e
	}
	return w.dec.DecodeBounded(budget)
}

func (d *Router) openQuery(addr string, db int32, u *SessionACLIdentity, deadline time.Time) (*queryWire, error) {
	auth := d.config.BackendAuthIdentity()
	if u != nil {
		auth = RedisAuthIdentity{Username: u.Username, Password: string(u.Password)}
	}
	if e := auth.Validate(); e != nil {
		return nil, e
	}
	dialer := net.Dialer{Deadline: deadline}
	sock, e := dialer.Dial("tcp", addr)
	if e != nil {
		return nil, e
	}
	w := &queryWire{conn: sock, enc: redis.NewEncoder(sock), dec: redis.NewDecoder(sock), releasePeer: d.mirror.protectBackendPeer(sock.RemoteAddr())}
	if e := sock.SetDeadline(deadline); e != nil {
		w.close()
		return nil, e
	}
	if e := w.initialize(db, auth); e != nil {
		w.close()
		return nil, e
	}
	return w, nil
}

func (w *queryWire) initialize(db int32, auth RedisAuthIdentity) error {
	limit := 16 << 10
	check := func(a []*redis.Resp) error {
		v, e := w.call(a, &limit)
		if e != nil {
			return e
		}
		if !v.IsString() || string(v.Value) != "OK" {
			return errors.New("primary session initialization failed")
		}
		return nil
	}
	if auth.HasAuth() {
		args := queryArgs("AUTH")
		for _, v := range auth.AuthArgs() {
			args = append(args, bulkReply(v.(string)))
		}
		if e := check(args); e != nil {
			return e
		}
	}
	if db != 0 {
		return check(queryArgs("SELECT", strconv.Itoa(int(db))))
	}
	return nil
}

func (d *Router) authorizeQuery(addr string, r *Request, deadline time.Time) *redis.Resp {
	if r.ACLIdentity == nil {
		return nil
	}
	// 服务连接只执行原命令的权限验证，不能拿来读取数据。
	w, e := d.openQuery(addr, r.Database, nil, deadline)
	if e != nil {
		return redis.NewErrorf("ERR primary authorization unavailable")
	}
	defer w.close()
	args := append(queryArgs("ACL", "DRYRUN", r.ACLIdentity.Username), r.Multi...)
	limit := 16 << 10
	v, e := w.call(args, &limit)
	if e != nil {
		return redis.NewErrorf("ERR primary authorization unavailable")
	}
	if !v.IsString() || string(v.Value) != "OK" {
		return redis.NewErrorf("NOPERM primary query denied")
	}
	return nil
}
