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
)

// 启动标识与 Proxy token 分开。即使重用地址和 ID，旧页面也不能选中新进程的连接。
type sessionMonitor struct {
	registry            clientSessionRegistry
	drain               drainLease          // 与连接注册共用 registry 锁。
	retiredDrains       map[string]struct{} // 仅记本次启动中已作废的排空摘要，拒绝跨轮迟到续期。
	closedIn, closedOut int64
	access              *accessPolicy
	limits              *connectionPolicy
	online              map[netip.Addr]int
	boot                string
	admissions          admissionWindow
}

func newSessionMonitor() sessionMonitor { return sessionMonitor{boot: rand.Text()} }

type SessionRow struct {
	clientNames
	SessionMetrics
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
	SessionMetrics
	Label string `json:"label"`
	Count int    `json:"count"`
}
type SessionPage struct {
	Dedicated      *DedicatedStats `json:"dedicated,omitempty"`
	CanClose       bool            `json:"can_close"`
	NewConnections int             `json:"new_connections"`
	Sources        []SessionSource `json:"sources"`
	Boot           string          `json:"boot"`
	Total          int             `json:"total"`
	Matched        int             `json:"matched"`
	Rows           []SessionRow    `json:"rows"`
	Groups         []SessionGroup  `json:"groups"`
}
type SessionQuery struct {
	Sort    string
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
	v.Sort = q.Get("sort")
	switch v.Sort {
	case "", "qps", "bytes", "pending":
	default:
		return v, fmt.Errorf("invalid sort")
	}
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

func (d *Router) sessionEntry(s *Session, now time.Time) clientListEntry {
	e := s.clientListEntry(now)
	if d.aclAuthEnabled() {
		if u := s.getACLIdentity(); u == nil || u.Stale.Load() {
			e.User = ""
		} else {
			e.User = u.Username
		}
	}
	return e
}
func (d *Router) sessionPage(q SessionQuery) SessionPage {
	v := SessionPage{CanClose: d.config.SessionAdminKillEnabled, Boot: d.sessions.boot, Rows: []SessionRow{}}
	groups := make(map[string]*SessionGroup)
	first := (q.Page - 1) * q.Size
	now := time.Now()
	v.NewConnections, v.Sources = d.sessions.admissions.snapshot(now.Unix())
	for _, s := range d.sessions.registry.snapshot() {
		if s.owner != d {
			continue
		}
		v.Total++
		e := d.sessionEntry(s, now)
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
		requests := s.Ops.Load()
		metrics := s.metrics(now.Unix(), requests)
		if groups[label] == nil {
			groups[label] = &SessionGroup{Label: label}
		}
		groups[label].Count++
		groups[label].add(metrics)
		v.Matched++
		if q.Sort == "" && (v.Matched <= first || len(v.Rows) >= q.Size) {
			continue
		}
		v.Rows = append(v.Rows, SessionRow{clientNames: e.clientNames, ID: s.Id, Address: e.Addr, IP: ip, User: e.User, DB: e.DB, Command: e.Cmd, Age: e.Age, Idle: e.Idle, Requests: requests, SessionMetrics: metrics})
	}
	if q.Sort != "" {
		slices.SortFunc(v.Rows, func(a, b SessionRow) int {
			return cmp.Or(cmp.Compare(b.by(q.Sort), a.by(q.Sort)), cmp.Compare(a.ID, b.ID))
		})
		v.Rows = v.Rows[min(len(v.Rows), first):min(len(v.Rows), first+q.Size)]
	}
	for _, g := range groups {
		v.Groups = append(v.Groups, *g)
	}
	slices.SortFunc(v.Groups, func(a, b SessionGroup) int {
		return cmp.Or(cmp.Compare(b.by(q.Sort), a.by(q.Sort)), cmp.Compare(b.Count, a.Count), cmp.Compare(a.Label, b.Label))
	})
	v.Groups = v.Groups[:min(20, len(v.Groups))]
	v.Dedicated = d.dedicated.snapshot(d.config, v.Rows, now)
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
	params := url.Values{"sort": {q.Sort}, "user": {q.User}, "ip": {q.IP}, "command": {q.Command}, "page": {strconv.Itoa(q.Page)}, "size": {strconv.Itoa(q.Size)}, "idle": {strconv.Itoa(q.Idle)}, "group": {q.Group}}
	if q.DB >= 0 {
		params.Set("db", strconv.Itoa(q.DB))
	}
	v := new(SessionPage)
	return v, c.ApiGetJsonWithTimeout(c.encodeURL("/api/proxy/sessions/%s", c.xauth)+"?"+params.Encode(), v, c.timeout)
}
