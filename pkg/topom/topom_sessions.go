package topom

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/utils/httpx"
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

func (s *apiServer) Disconnect(w http.ResponseWriter, req *http.Request) {
	if err := s.verifyXAuth(req); err != nil {
		s.writeError(w, err)
		return
	}
	var u proxy.SessionDisconnect
	if err := httpx.DecodeConfigJSON(http.MaxBytesReader(w, req.Body, 128<<10), &u, "confirm", "targets"); err != nil {
		s.writeError(w, err)
		return
	}
	if e := u.Validate(); e != nil {
		s.writeError(w, e)
		return
	}
	snap, err := s.topom.readTopoSnapshot()
	if err != nil {
		s.writeError(w, err)
		return
	}
	groups := make(map[string][]proxy.SessionTarget)
	for _, x := range u.Targets {
		if snap.proxy[x.Token] == nil {
			s.writeError(w, fmt.Errorf("proxy membership changed"))
			return
		}
		groups[x.Token] = append(groups[x.Token], x)
	}
	tokens := slices.Sorted(maps.Keys(groups))
	pending := collectDiagnostic(tokens, func(t string, budget time.Duration) *[]proxy.DisconnectStatus {
		c := s.topom.newProxyClient(snap.proxy[t])
		c.SetTimeout(budget)
		v, err := c.Disconnect(proxy.SessionDisconnect{Confirm: true, Targets: groups[t]})
		if err != nil || len(v) != len(groups[t]) {
			return nil
		}
		return &v
	})
	var result []proxy.DisconnectStatus
	for _, t := range tokens {
		if p := pending[t]; p != nil {
			result = append(result, (*p)...)
			continue
		}
		for _, x := range groups[t] {
			result = append(result, proxy.DisconnectStatus{Token: t, ID: x.ID, Status: "unconfirmed"})
		}
	}
	s.topom.recordEvent("disconnect", clusterResource, fmt.Sprintf("已提交 %d 条连接", len(result)))
	s.writeJSON(w, result)
}
