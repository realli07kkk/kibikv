package topom

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/CodisLabs/codis/pkg/proxy"
)

type ProxySessions struct {
	Token   string `json:"token"`
	Address string `json:"address"`
	Status  string `json:"status"`
	*proxy.SessionPage
}

func (s *Topom) Sessions(q proxy.SessionQuery, target string) ([]ProxySessions, error) {
	snap, err := s.readTopoSnapshot()
	if err != nil {
		return nil, err
	}
	tokens := slices.Sorted(maps.Keys(snap.proxy))
	if target != "" {
		if snap.proxy[target] == nil {
			return nil, fmt.Errorf("unknown proxy")
		}
		tokens = []string{target}
	}
	pages := collectDiagnostic(tokens, func(token string, budget time.Duration) *proxy.SessionPage {
		c := s.newProxyClient(snap.proxy[token])
		c.SetTimeout(budget)
		v, e := c.Sessions(q)
		if e != nil || v.Boot == "" {
			return nil
		}
		return v
	})
	result := make([]ProxySessions, 0, len(tokens))
	for _, token := range tokens {
		row := ProxySessions{Token: token, Address: snap.proxy[token].ProxyAddr, Status: "unavailable", SessionPage: pages[token]}
		if row.SessionPage != nil {
			row.Status = "ready"
		}
		result = append(result, row)
	}
	return result, nil
}
func (s *apiServer) Sessions(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	q, err := proxy.ParseSessionQuery(req.URL.Query())
	if err != nil {
		s.writeError(w, err)
		return
	}
	result, err := s.topom.Sessions(q, req.URL.Query().Get("target"))
	if err != nil {
		s.writeError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	s.writeJSON(w, result)
}
