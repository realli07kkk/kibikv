package proxy

import (
	"cmp"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/realli07kkk/kibikv/pkg/utils/httpx"
	"github.com/realli07kkk/kibikv/pkg/utils/log"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

type AuthGuardRow struct {
	IP       string `json:"ip"`
	Failures int    `json:"failures"`
	Until    int64  `json:"until_ms"`
	LockID   string `json:"lock_id,omitempty"`
}
type AuthGuardPage struct {
	AuthBruteforceStats
	Boot        string         `json:"boot"`
	Managed     bool           `json:"managed"`
	MaxFailures int            `json:"max_failures"`
	Duration    int64          `json:"duration_ms"`
	Matched     int            `json:"matched"`
	Rows        []AuthGuardRow `json:"rows"`
}
type AuthGuardQuery struct {
	IP     string
	Locked bool
	Page   int
}

func ParseAuthGuard(q url.Values) (AuthGuardQuery, error) {
	v := AuthGuardQuery{IP: q.Get("ip"), Locked: true, Page: 1}
	if v.IP != "" {
		ip, e := netip.ParseAddr(v.IP)
		if e != nil || ip.Zone() != "" {
			return v, fmt.Errorf("expected a single IP")
		}
		v.IP = ip.Unmap().String()
	}
	switch q.Get("locked") {
	case "false":
		v.Locked = false
	case "", "true":
	default:
		return v, fmt.Errorf("invalid locked filter")
	}
	if p := q.Get("page"); p != "" {
		n, e := strconv.Atoi(p)
		if e != nil || n < 1 || n > 100 {
			return v, fmt.Errorf("invalid page")
		}
		v.Page = n
	}
	return v, nil
}

func (g *AuthBruteforceGuard) page(q AuthGuardQuery, managed bool, now time.Time) AuthGuardPage {
	var v AuthGuardPage
	if g == nil {
		return v
	}
	g.mu.Lock()
	expired := g.expireLocked(now, len(g.records))
	v.AuthBruteforceStats = g.stats
	v.TrackedIPs = len(g.records)
	v.LockedIPs = len(g.locked)
	v.Managed = managed && g.active()
	v.MaxFailures = g.maxFailures
	v.Duration = g.lockDuration.Milliseconds()
	if v.Managed {
		for _, r := range g.records {
			if q.Locked && !r.locked || q.IP != "" && r.ip != q.IP {
				continue
			}
			row := AuthGuardRow{IP: r.ip, Failures: r.failures, Until: r.deadline.UnixMilli()}
			if r.locked {
				row.LockID = strconv.FormatInt(r.lockID, 10)
			}
			v.Rows = append(v.Rows, row)
		}
	}
	g.mu.Unlock()
	logAuthUnlocks(expired)
	slices.SortFunc(v.Rows, func(a, b AuthGuardRow) int {
		if (a.LockID == "") != (b.LockID == "") {
			if a.LockID != "" {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(a.Until, b.Until), cmp.Compare(a.IP, b.IP))
	})
	v.Matched = len(v.Rows)
	start := min(max(0, q.Page-1)*50, v.Matched)
	v.Rows = slices.Clone(v.Rows[start:min(start+50, v.Matched)])
	return v
}

type AuthUnlock struct {
	Token   string `json:"token"`
	Boot    string `json:"boot"`
	IP      string `json:"ip"`
	LockID  string `json:"lock_id"`
	Confirm bool   `json:"confirm"`
}

func DecodeAuthUnlock(w http.ResponseWriter, r *http.Request) (AuthUnlock, error) {
	var x AuthUnlock
	b, e := io.ReadAll(http.MaxBytesReader(w, r.Body, 2048))
	if e != nil || httpx.DecodeStrictJSON(b, &x) != nil || !x.Confirm || x.Token == "" || x.Boot == "" {
		return x, fmt.Errorf("confirm the exact locked source")
	}
	n, err := strconv.ParseInt(x.LockID, 10, 64)
	if err != nil || n <= 0 || strconv.FormatInt(n, 10) != x.LockID || x.IP == "" || x.IP != authBruteforceClientIP(x.IP) {
		return x, fmt.Errorf("invalid IP or lock id")
	}
	return x, nil
}
func (g *AuthBruteforceGuard) unlock(x AuthUnlock, now time.Time) bool {
	if !g.active() {
		return false
	}
	g.mu.Lock()
	r := g.records[x.IP]
	if r == nil || !r.locked || strconv.FormatInt(r.lockID, 10) != x.LockID || g.expireRecordLocked(r, now) {
		g.mu.Unlock()
		return false
	}
	g.removeLocked(r)
	g.stats.ManualUnlocks++
	g.mu.Unlock()
	log.Warnf("session auth manual unlock ip=%s lock=%s", x.IP, x.LockID)
	return true
}
func (s *apiServer) AuthGuard(w http.ResponseWriter, r *http.Request) {
	if e := s.verifyXAuth(r); e != nil {
		s.writeError(w, e)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	d, g := s.proxy.router, s.proxy.authBruteforce
	managed := s.proxy.config.SessionAuthBruteforceAdmin
	if r.Method == http.MethodPut {
		x, err := DecodeAuthUnlock(w, r)
		if err != nil {
			s.writeError(w, err)
			return
		}
		if !managed || x.Token != s.proxy.model.Token || x.Boot != d.sessions.boot || !g.unlock(x, time.Now()) {
			s.writeError(w, fmt.Errorf("manual unlock disabled or lock changed"))
			return
		}
		s.writeJSON(w, "unlocked")
		return
	}
	q, err := ParseAuthGuard(r.URL.Query())
	if err != nil {
		s.writeError(w, err)
		return
	}
	v := g.page(q, managed, time.Now())
	v.Boot = d.sessions.boot
	s.writeJSON(w, v)
}
func (c *ApiClient) AuthGuard(q AuthGuardQuery) (*AuthGuardPage, error) {
	path := c.encodeURL("/api/proxy/auth-guard/%s", c.xauth)
	v := new(AuthGuardPage)
	query := url.Values{"ip": {q.IP}, "locked": {strconv.FormatBool(q.Locked)}, "page": {strconv.Itoa(q.Page)}}
	return v, rpc.ApiGetJsonWithTimeout(path+"?"+query.Encode(), v, c.timeout)
}
func (c *ApiClient) UnlockAuth(x AuthUnlock) error {
	var result string
	if err := rpc.ApiPutJsonWithTimeout(c.encodeURL("/api/proxy/auth-guard/%s", c.xauth), x, &result, c.timeout); err != nil {
		return err
	}
	if result != "unlocked" {
		return fmt.Errorf("unlock not confirmed")
	}
	return nil
}
