package proxy

import (
	"crypto/rand"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/realli07kkk/kibikv/pkg/audit"
	"github.com/realli07kkk/kibikv/pkg/utils/httpx"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

type AuditControl struct {
	Operation string       `json:"operation"`
	Seconds   int          `json:"seconds,omitempty"`
	Match     RequestMatch `json:"match"`
}

func (p AuditControl) Validate() error {
	if p.Operation == "stop" && p.Seconds == 0 {
		return nil
	}
	if p.Operation != "start" || p.Seconds < 10 || p.Seconds > 3600 {
		return fmt.Errorf("expected start for 10-3600 seconds or stop")
	}
	m, e := compileMatch(p.Match)
	if e != nil || m.Command == "ACL" {
		return fmt.Errorf("invalid audit match")
	}
	return nil
}

type auditExtra struct {
	match requestMatcher
	end   time.Time
}
type requestAudit struct {
	log     *audit.Log
	writes  *requestMatcher
	salt    [32]byte
	pending atomic.Int64
	extra   atomic.Pointer[auditExtra]
	mu      sync.Mutex
	timer   *time.Timer
	closed  bool
}

func (a *requestAudit) init(c *Config, address string) {
	if !c.AuditEnabled {
		return
	}
	a.log = audit.Open(c.Settings, c.ProductName, "proxy/"+address)
	_, _ = rand.Read(a.salt[:])
	if c.AuditWrites {
		m := RequestMatch{User: c.AuditWriteUser, Key: c.AuditWritePrefix, Access: "write"}
		if m.Key != "" {
			m.KeyType = "prefix"
		}
		f, err := compileMatch(m)
		if err == nil {
			a.writes = &f
		}
	}
}
func (a *requestAudit) reset() {
	if a.timer != nil {
		a.timer.Stop()
		a.timer = nil
	}
	a.extra.Store(nil)
}
func (a *requestAudit) close() {
	a.mu.Lock()
	a.closed = true
	a.reset()
	a.mu.Unlock()
	a.log.Close()
}

func (a *requestAudit) configure(c AuditControl, now time.Time) error {
	if err := c.Validate(); err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.log == nil || a.closed {
		return fmt.Errorf("audit not enabled")
	}
	a.reset()
	if c.Operation == "start" {
		duration := time.Duration(c.Seconds) * time.Second
		f, err := compileMatch(c.Match)
		if err != nil {
			return err
		}
		v := &auditExtra{f, now.Add(duration)}
		a.extra.Store(v)
		a.timer = time.AfterFunc(duration, func() {
			a.mu.Lock()
			defer a.mu.Unlock()
			if a.extra.CompareAndSwap(v, nil) {
				a.timer = nil
			}
		})
	}
	return nil
}

type auditProbe struct {
	owner *requestAudit
	start time.Time
	row   audit.Record
}

func (a *requestAudit) start(f *requestFacts) {
	r := f.r
	if r.OpStr == "HELLO" || r.OpStr == "AUTH" || r.OpStr == "ACL" || r.OpStr == "QUIT" {
		return
	}
	index := 0
	if a.writes == nil || !a.writes.match(f, &index) {
		x := a.extra.Load()
		if x == nil || !time.Now().Before(x.end) || !x.match.match(f, &index) {
			return
		}
	}
	if a.pending.Add(1) > 4096 {
		a.pending.Add(-1)
		a.log.Drop(1)
		return
	}
	now := time.Now()
	if r.latency == nil {
		r.latency = &latencyProbe{trace: &latencyTrace{start: now, event: SlowRequest{Slot: -1}}, slot: -1}
	}
	p := &auditProbe{owner: a, start: now}
	r.latency.trace.business = p
	user := r.trafficUser()
	if len(user) > 256 {
		user = "(other)"
	}
	rec := &p.row
	rec.User = strings.Clone(user)
	rec.Kind = "request"
	rec.DB = r.Database
	rec.ClientID = r.SessionID
	rec.Write = !r.IsReadOnly()
	rec.Slot = -1
	if ip := f.sourceIP(); ip.IsValid() {
		rec.IP = ip.String()
	}
	if !f.parsed {
		f.keys = r.keysForPolicy()
		f.parsed = true
	}
	if rec.KeyCount = f.keys.n; rec.KeyCount > 0 {
		key := f.keys.at(index)
		rec.Slot = int(Hash(key) % MaxSlotNum)
		rec.KeyID = TrafficFingerprint(a.salt, key)
	}
}
func (p *auditProbe) drop() { p.owner.pending.Add(-1); p.owner.log.Drop(1) }
func (p *auditProbe) finish(v SlowRequest, now time.Time) {
	p.owner.pending.Add(-1)
	p.row.At = v.At
	p.row.Duration = now.Sub(p.start).Microseconds()
	p.row.Operation = v.Command
	p.row.Outcome = v.Outcome
	p.row.Code = v.ErrorCode
	p.owner.log.Emit(p.row)
}
func (s *Proxy) auditLog() *audit.Log {
	if s.router == nil {
		return nil
	}
	return s.router.audit.log
}
func (s *Proxy) auditState() string {
	d := s.router
	q := d.qpsLimiter.Stats()
	var rev int64
	if acl := d.acl.snapshot.Load(); acl != nil {
		rev = acl.Revision
	}
	var until int64
	if v := d.audit.extra.Load(); v != nil {
		until = v.end.Unix()
	}
	var b strings.Builder
	fmt.Fprintf(&b, "topology=%d acl=%d qps=%d audit_until=%d", d.topoVersion.Load(), rev, q.Limit, until)
	if g := s.authBruteforce; g.active() {
		g.mu.Lock()
		locked, manual := len(g.locked), g.stats.ManualUnlocks
		g.mu.Unlock()
		fmt.Fprintf(&b, " auth_locks=%d manual_unlocks=%d", locked, manual)
	}
	versions := d.policyVersions()
	for _, kind := range PolicyKinds() {
		if x := versions[kind].Revision; x != 0 {
			fmt.Fprintf(&b, " %s=%d", kind, x)
		}
	}
	return b.String()
}
func (s *apiServer) Audit(w http.ResponseWriter, r *http.Request) {
	if err := s.verifyXAuth(r); err != nil {
		s.writeError(w, err)
		return
	}
	a := &s.proxy.router.audit
	q, err := audit.Parse(r.URL.Query())
	if err != nil {
		s.writeError(w, err)
		return
	}
	v := audit.Result{}
	row := audit.Source{Node: "proxy/" + s.proxy.model.ProxyAddr, Token: s.proxy.model.Token, State: "ready"}
	if a.log == nil {
		row.State = "disabled"
	} else if r.Method == http.MethodPut {
		b, e := io.ReadAll(http.MaxBytesReader(w, r.Body, 8192))
		var c AuditControl
		if e != nil || httpx.DecodeStrictJSON(b, &c) != nil {
			s.writeError(w, fmt.Errorf("invalid audit action"))
			return
		}
		if e = a.configure(c, time.Now()); e != nil {
			s.writeError(w, e)
			return
		}
	} else {
		v.Page = a.log.Query(r.Context(), q)
	}
	row.Status = a.log.Status()
	if x := a.extra.Load(); x != nil && time.Now().Before(x.end) {
		row.ExpiresAt = x.end.Unix()
	}
	v.Sources = []audit.Source{row}
	audit.Write(w, v, r.URL.Query().Get("format") == "jsonl" && r.Method == http.MethodGet)
}
func (c *ApiClient) Audit(q audit.Query, change *AuditControl) (*audit.Result, error) {
	path := c.encodeURL("/api/proxy/audit/%s", c.xauth) + "?" + q.Params()
	v := new(audit.Result)
	if change != nil {
		return v, rpc.ApiPutJsonWithTimeout(path, change, v, c.timeout)
	}
	return v, rpc.ApiGetJsonWithTimeout(path, v, c.timeout)
}
