package topom

import (
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/realli07kkk/kibikv/pkg/audit"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/utils/httpx"
)

func (s *Topom) auditState() string {
	snap := s.topo.Load()
	if snap == nil {
		return "unavailable"
	}
	var b strings.Builder
	var acl, qps int64
	if snap.acl != nil {
		acl = snap.acl.Revision
	}
	if snap.proxyQPSLimit != nil {
		qps = snap.proxyQPSLimit.Limit
	}
	fmt.Fprintf(&b, "topology=%s groups=%d proxies=%d acl=%d qps=%d migration_us=%d", topologyDigest(snap)[:16], len(snap.group), len(snap.proxy), acl, qps, s.action.interval.Int64())
	for _, kind := range proxy.PolicyKinds() {
		if p := snap.policies[kind]; p != nil && p.Revision != 0 {
			fmt.Fprintf(&b, " %s=%d", kind, p.Revision)
		}
	}
	if a := s.alerts.Load(); a != nil {
		fmt.Fprintf(&b, " alerts=%d", a.Revision())
	}
	return b.String()
}

func (s *apiServer) Audit(w http.ResponseWriter, r *http.Request) {
	if err := s.verifyXAuth(r); err != nil {
		s.writeError(w, err)
		return
	}
	t := s.topom
	q, err := audit.Parse(r.URL.Query())
	if err != nil {
		s.writeError(w, err)
		return
	}
	token := r.URL.Query().Get("token")
	snap, err := t.readTopoSnapshot()
	if err != nil {
		s.writeError(w, err)
		return
	}
	if token != "" && token != "dashboard" && snap.proxy[token] == nil {
		s.writeError(w, fmt.Errorf("unknown audit target"))
		return
	}
	var change *proxy.AuditControl
	if r.Method == http.MethodPut {
		change = new(proxy.AuditControl)
		b, e := io.ReadAll(http.MaxBytesReader(w, r.Body, 8192))
		if token == "dashboard" || e != nil || httpx.DecodeStrictJSON(b, change) != nil || change.Validate() != nil {
			s.writeError(w, fmt.Errorf("invalid audit action or duration"))
			return
		}
	}
	v := audit.Result{}
	if token == "" || token == "dashboard" {
		l := t.audit
		state := "ready"
		if l == nil {
			state = "disabled"
		}
		v.Sources = append(v.Sources, audit.Source{Status: l.Status(), Node: "dashboard/" + t.model.AdminAddr, Token: "dashboard", State: state})
		if change == nil {
			v.Page = l.Query(r.Context(), q)
		}
	}
	tokens := slices.Sorted(maps.Keys(snap.proxy))
	if token == "dashboard" {
		tokens = nil
	} else if token != "" {
		tokens = []string{token}
	}
	var mu sync.Mutex
	rows := collectDiagnostic(tokens, func(id string, budget time.Duration) *audit.Source {
		node := snap.proxy[id]
		c := t.newProxyClient(node)
		c.SetTimeout(budget)
		res, err := c.Audit(q, change)
		if err != nil || len(res.Sources) != 1 || len(res.Records) > q.Limit {
			return nil
		}
		row := res.Sources[0]
		row.Token = id
		row.Node = "proxy/" + node.ProxyAddr
		mu.Lock()
		defer mu.Unlock()
		v.Page.Merge(res.Page, q.Limit)
		return &row
	})
	for _, id := range tokens {
		row := rows[id]
		if row == nil {
			v.Incomplete = true
			row = &audit.Source{Node: "proxy/" + snap.proxy[id].ProxyAddr, Token: id, State: "unavailable"}
		}
		v.Sources = append(v.Sources, *row)
	}
	audit.Write(w, v, r.Method == http.MethodGet && r.URL.Query().Get("format") == "jsonl")
}

func (f *frameBuilder) auditMetrics(name string, a audit.Status, boot string) {
	if !a.Enabled {
		return
	}
	v := 0.0
	if a.StorageError {
		v = 1
	}
	f.Set(name, "audit_storage_error", v)
	f.Set(name, "audit_dropped_total", float64(a.Dropped))
	f.Set(name, "audit_queue_percent", 100*float64(a.Queued)/float64(max(1, a.Capacity)))
	for metric, value := range f.delta("audit/"+name, boot, map[string]float64{"audit_dropped_per_second": float64(a.Dropped), "audit_failures_per_second": float64(a.Failures)}) {
		f.Set(name, metric, value)
	}
}
