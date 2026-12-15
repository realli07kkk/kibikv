package proxy

import (
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
	"github.com/realli07kkk/kibikv/pkg/utils/httpx"
	"github.com/realli07kkk/kibikv/pkg/utils/log"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

type clientNames struct {
	Name    string `json:"name,omitempty"`
	Library string `json:"library,omitempty"`
	Version string `json:"version,omitempty"`
}

func (s *Session) names() clientNames {
	if n := s.clientNames.Load(); n != nil {
		return *n
	}
	return clientNames{}
}
func validClientField(b []byte) bool {
	if len(b) > 256 {
		return false
	}
	for _, x := range b {
		if x < 33 || x > 126 {
			return false
		}
	}
	return true
}

func (r *clientSessionRegistry) clientExtension(s *Session, sub string, a []*redis.Resp) *redis.Resp {
	wrong := func() *redis.Resp { return redis.NewErrorf("ERR syntax error") }
	if s != nil && s.config != nil && s.config.ClientExtensionsEnabled {
		names := s.names()
		switch sub {
		case "ID":
			if len(a) != 0 {
				return wrong()
			}
			return redis.NewInt(strconv.AppendInt(nil, s.Id, 10))
		case "GETNAME":
			if len(a) != 0 {
				return wrong()
			}
			if names.Name == "" {
				return redis.NewBulkBytes(nil)
			}
			return redis.NewBulkBytes([]byte(names.Name))
		case "SETNAME":
			if len(a) != 1 || !validClientField(a[0].Value) {
				return wrong()
			}
			names.Name = string(a[0].Value)
			s.clientNames.Store(&names)
			return RespOK
		case "SETINFO":
			if len(a) != 2 || !validClientField(a[1].Value) {
				return wrong()
			}
			switch upperASCII(string(a[0].Value)) {
			case "LIB-NAME":
				names.Library = string(a[1].Value)
			case "LIB-VER":
				names.Version = string(a[1].Value)
			default:
				return wrong()
			}
			s.clientNames.Store(&names)
			return RespOK
		case "KILL":
			if !s.config.ClientKillEnabled {
				return redis.NewErrorf("NOPERM CLIENT KILL disabled")
			}
			return r.killClients(s, a)
		}
	}
	return nil
}

// 中断 Socket 只唤醒连接所有者，不能在管理线程释放仍在使用的缓冲区。
// Reactor 的 FD 与队列仅由所属事件循环关闭。
func (s *Session) requestDisconnect() bool {
	if s.Conn == nil || s.broken.IsTrue() || !s.disconnecting.CompareAndSwap(false, true) {
		return false
	}
	s.broken.Set(true)
	s.releaseDedicated()
	if s.reactorClose != nil {
		s.reactorClose()
	} else {
		s.localReplies.Lock()
		if s.localReplies.drained != nil {
			s.localReplies.drained.Broadcast()
		}
		s.localReplies.Unlock()
		s.Conn.Sock.Close()
	}
	return true
}

type SessionTarget struct {
	Token   string `json:"token"`
	Boot    string `json:"boot"`
	ID      int64  `json:"id"`
	Address string `json:"address"`
	DB      int32  `json:"db"`
	User    string `json:"user"`
}
type SessionDisconnect struct {
	Confirm bool            `json:"confirm"`
	Targets []SessionTarget `json:"targets"`
}

func (u *SessionDisconnect) Validate() error {
	if !u.Confirm || len(u.Targets) == 0 || len(u.Targets) > 128 {
		return fmt.Errorf("confirm 1 to 128 sessions")
	}
	seen := make(map[struct {
		token string
		id    int64
	}]bool)
	for _, x := range u.Targets {
		k := struct {
			token string
			id    int64
		}{x.Token, x.ID}
		if x.Token == "" || x.Boot == "" || x.Address == "" || x.ID <= 0 || x.DB < 0 || seen[k] {
			return fmt.Errorf("invalid or duplicate target")
		}
		seen[k] = true
	}
	return nil
}

type DisconnectStatus struct {
	Token  string `json:"token"`
	ID     int64  `json:"id"`
	Status string `json:"status"`
}

func (s *apiServer) Disconnect(w http.ResponseWriter, req *http.Request) {
	if e := s.verifyXAuth(req); e != nil {
		s.writeError(w, e)
		return
	}
	var u SessionDisconnect
	if err := httpx.DecodeConfigJSON(http.MaxBytesReader(w, req.Body, 128<<10), &u, "confirm", "targets"); err != nil {
		s.writeError(w, err)
		return
	}
	if e := u.Validate(); e != nil {
		s.writeError(w, e)
		return
	}
	d := s.proxy.router
	out := make([]DisconnectStatus, 0, len(u.Targets))
	for _, x := range u.Targets {
		state := "stale"
		if !d.config.SessionAdminKillEnabled {
			state = "disabled"
		} else if x.Token == s.proxy.model.Token && x.Boot == d.sessions.boot {
			for _, c := range d.sessions.registry.snapshotByIDs([]int64{x.ID}) {
				if c.owner != d {
					continue
				}
				e := d.sessionEntry(c, time.Now())
				if e.Addr == x.Address && e.DB == x.DB && e.User == x.User && c.requestDisconnect() {
					state = "requested"
				}
			}
		}
		log.Warnf("admin session disconnect id=%d state=%s", x.ID, state)
		out = append(out, DisconnectStatus{x.Token, x.ID, state})
	}
	s.writeJSON(w, out)
}

func (c *ApiClient) Disconnect(u SessionDisconnect) ([]DisconnectStatus, error) {
	var v []DisconnectStatus
	err := rpc.ApiPutJsonWithTimeout(c.encodeURL("/api/proxy/sessions/close/%s", c.xauth), u, &v, c.timeout)
	return v, err
}
