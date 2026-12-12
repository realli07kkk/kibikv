package proxy

import (
	"cmp"
	"crypto/rand"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/CodisLabs/codis/pkg/utils/rpc"
)

// 启动标识与 Proxy token 分开。即使重用地址和 ID，旧页面也不能选中新进程的连接。
type sessionMonitor struct {
	boot string
}

func newSessionMonitor() sessionMonitor { return sessionMonitor{boot: rand.Text()} }

type SessionRow struct {
	ID       int64  `json:"id"`
	Address  string `json:"address"`
	IP       string `json:"ip"`
	User     string `json:"user"`
	DB       int32  `json:"db"`
	Command  string `json:"command"`
	Age      int64  `json:"age"`
	Idle     int64  `json:"idle"`
	Requests int64  `json:"requests"`
}
type SessionGroup struct {
	Label string `json:"label"`
	Count int    `json:"count"`
}
type SessionPage struct {
	Boot    string         `json:"boot"`
	Total   int            `json:"total"`
	Matched int            `json:"matched"`
	Rows    []SessionRow   `json:"rows"`
	Groups  []SessionGroup `json:"groups"`
}
type SessionQuery struct {
	IP      string
	User    string
	Command string
	DB      int
	Idle    int
	Page    int
	Size    int
	Group   string
}

func ParseSessionQuery(q url.Values) (SessionQuery, error) {
	v := SessionQuery{IP: q.Get("ip"), User: q.Get("user"), Command: strings.ToUpper(q.Get("command")), DB: -1, Page: 1, Size: 40, Group: q.Get("group")}
	switch v.Group {
	case "":
		v.Group = "ip"
	case "ip", "user", "db", "command":
	default:
		return v, fmt.Errorf("invalid group")
	}
	if v.IP != "" {
		a, e := netip.ParseAddr(v.IP)
		if e != nil {
			return v, fmt.Errorf("invalid ip")
		}
		v.IP = a.Unmap().String()
	}
	if len(v.User) > 256 || len(v.Command) > MaxOpStrLen {
		return v, fmt.Errorf("invalid session filter")
	}
	for name, p := range map[string]*int{"db": &v.DB, "idle": &v.Idle, "page": &v.Page, "size": &v.Size} {
		if val := q.Get(name); val != "" {
			n, e := strconv.ParseUint(val, 10, 31)
			if e != nil {
				return v, fmt.Errorf("invalid %s", name)
			}
			*p = int(n)
		}
	}
	if v.Page < 1 || v.Page > 1000000 || v.Size < 1 || v.Size > 200 {
		return v, fmt.Errorf("invalid session page")
	}
	return v, nil
}

func sessionIP(address string) string {
	h, _, err := net.SplitHostPort(address)
	if err != nil {
		return address
	}
	if a, e := netip.ParseAddr(h); e == nil {
		return a.Unmap().String()
	}
	return h
}

func (d *Router) sessionPage(q SessionQuery) SessionPage {
	v := SessionPage{Boot: d.sessions.boot, Rows: []SessionRow{}}
	groups := make(map[string]int)
	first := (q.Page - 1) * q.Size
	now := time.Now()
	for _, s := range clientSessions.snapshot() {
		if s.owner != d {
			continue
		}
		v.Total++
		e := s.clientListEntry(now)
		if d.aclAuthEnabled() {
			if u := s.getACLIdentity(); u == nil || u.Stale.Load() {
				e.User = ""
			} else {
				e.User = u.Username
			}
		}
		if _, ok := opTable[e.Cmd]; !ok && e.Cmd != "NULL" {
			e.Cmd = "(unknown)"
		}
		ip := sessionIP(e.Addr)
		if q.IP != "" && q.IP != ip || q.User != "" && q.User != e.User || q.DB >= 0 && q.DB != int(e.DB) || q.Command != "" && q.Command != e.Cmd || e.Idle < int64(q.Idle) {
			continue
		}
		label := ip
		switch q.Group {
		case "user":
			label = e.User
		case "db":
			label = strconv.Itoa(int(e.DB))
		case "command":
			label = e.Cmd
		}
		groups[label]++
		v.Matched++
		if v.Matched <= first || len(v.Rows) >= q.Size {
			continue
		}
		v.Rows = append(v.Rows, SessionRow{ID: s.Id, Address: e.Addr, IP: ip, User: e.User, DB: e.DB, Command: e.Cmd, Age: e.Age, Idle: e.Idle, Requests: s.Ops.Load()})
	}
	for k, n := range groups {
		v.Groups = append(v.Groups, SessionGroup{k, n})
	}
	slices.SortFunc(v.Groups, func(a, b SessionGroup) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.Label, b.Label))
	})
	v.Groups = v.Groups[:min(20, len(v.Groups))]
	return v
}
func (s *apiServer) Sessions(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	q, err := ParseSessionQuery(req.URL.Query())
	if err != nil {
		s.writeError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	s.writeJSON(w, s.proxy.router.sessionPage(q))
}

func (c *ApiClient) Sessions(q SessionQuery) (*SessionPage, error) {
	params := url.Values{"user": {q.User}, "ip": {q.IP}, "command": {q.Command}, "page": {strconv.Itoa(q.Page)}, "size": {strconv.Itoa(q.Size)}, "idle": {strconv.Itoa(q.Idle)}, "group": {q.Group}}
	if q.DB >= 0 {
		params.Set("db", strconv.Itoa(q.DB))
	}
	v := new(SessionPage)
	return v, rpc.ApiGetJsonWithTimeout(c.encodeURL("/api/proxy/sessions/%s", c.xauth)+"?"+params.Encode(), v, c.timeout)
}
