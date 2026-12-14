package topom

import (
	stdcontext "context"
	"fmt"
	"net/http"
	"time"

	"github.com/realli07kkk/kibikv/pkg/utils/tlsconfig"
)

func (s *Topom) peerTargets(scope string) []string {
	snap, e := s.readTopoSnapshot()
	if e != nil {
		return nil
	}
	if scope == "sentinel" && snap.sentinel != nil {
		return snap.sentinel.Servers
	}
	if scope == "backend" {
		var result []string
		for _, n := range engineNodes(snap) {
			result = append(result, n.Address)
		}
		return result
	}
	return nil
}

func (a *apiServer) PeerTLS(w http.ResponseWriter, r *http.Request) {
	var q *tlsconfig.Rotation
	var body any
	if r.Method == http.MethodPut {
		q = &tlsconfig.Rotation{}
		body = q
	}
	if !a.engineRequest(w, r, body, 4096) {
		return
	}
	s := a.topom
	if !s.peerTLSMu.TryLock() {
		a.writeError(w, fmt.Errorf("TLS operation busy"))
		return
	}
	defer s.peerTLSMu.Unlock()
	var v *tlsconfig.RotationResult
	var e error
	resource := "dashboard"
	if token := r.URL.Query().Get("proxy"); token != "" {
		snap, err := s.readTopoSnapshot()
		if err != nil || snap.proxy[token] == nil {
			a.writeError(w, fmt.Errorf("unknown proxy"))
			return
		}
		resource = "proxy/" + token
		c := s.newProxyClient(snap.proxy[token])
		c.SetTimeout(12 * time.Second)
		v, e = c.PeerTLS(q)
		if e != nil {
			e = fmt.Errorf("proxy TLS operation unconfirmed, refresh and check its version and trust files")
		}
	} else {
		ctx, cancel := stdcontext.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		v, e = s.config.Peers().Rotate(ctx, q, s.peerTargets)
	}
	if e != nil {
		a.writeError(w, e)
		return
	}
	if q != nil && q.Action == "reload" && v.Applied {
		s.recordEvent("tls_reload", resource, "profile="+q.Scope)
	}
	a.writeJSON(w, v)
}
