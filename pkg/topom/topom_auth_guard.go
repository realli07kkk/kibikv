package topom

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy"
)

type AuthGuardNode struct {
	Token   string `json:"token"`
	Address string `json:"address"`
	Status  string `json:"status"`
	*proxy.AuthGuardPage
}

func (s *apiServer) AuthGuard(w http.ResponseWriter, r *http.Request) {
	if e := s.verifyXAuth(r); e != nil {
		s.writeError(w, e)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	snap, e := s.topom.readTopoSnapshot()
	if e != nil {
		s.writeError(w, e)
		return
	}
	if r.Method == http.MethodPut {
		x, err := proxy.DecodeAuthUnlock(w, r)
		if err != nil {
			s.writeError(w, err)
			return
		}
		p := snap.proxy[x.Token]
		if p == nil {
			s.writeError(w, fmt.Errorf("proxy no longer registered"))
			return
		}
		c := s.topom.newProxyClient(p)
		c.SetTimeout(2 * time.Second)
		if err = c.UnlockAuth(x); err != nil {
			s.writeError(w, fmt.Errorf("unlock not confirmed, refresh lock state"))
			return
		}
		s.topom.recordEvent("auth_unlock", "proxy/"+p.ProxyAddr, "manual unlock")
		s.writeJSON(w, "unlocked")
		return
	}
	q, err := proxy.ParseAuthGuard(r.URL.Query())
	if err != nil {
		s.writeError(w, err)
		return
	}
	tokens := slices.Sorted(maps.Keys(snap.proxy))
	if target := r.URL.Query().Get("target"); target != "" {
		if snap.proxy[target] == nil {
			s.writeError(w, fmt.Errorf("unknown proxy"))
			return
		}
		tokens = []string{target}
	}
	pages := collectDiagnostic(tokens, func(token string, budget time.Duration) *proxy.AuthGuardPage {
		c := s.topom.newProxyClient(snap.proxy[token])
		c.SetTimeout(budget)
		v, e := c.AuthGuard(q)
		if e != nil || v.Boot == "" || len(v.Rows) > 50 {
			return nil
		}
		return v
	})
	out := make([]AuthGuardNode, 0, len(tokens))
	for _, id := range tokens {
		v := pages[id]
		row := AuthGuardNode{Token: id, Address: snap.proxy[id].ProxyAddr, Status: "unavailable", AuthGuardPage: v}
		if v != nil {
			row.Status = "ready"
			if !v.Enabled {
				row.Status = "disabled"
			} else if !v.Managed {
				row.Status = "summary"
			}
		}
		out = append(out, row)
	}
	s.writeJSON(w, out)
}
