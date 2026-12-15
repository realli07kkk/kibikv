package topom

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/utils/httpx"
	"github.com/realli07kkk/kibikv/pkg/utils/log"
)

type policyBook map[string]*models.PolicyHistory

func (s *Topom) loadPolicies() (policyBook, error) {
	book := make(policyBook)
	for _, kind := range proxy.PolicyKinds() {
		h, err := s.store.LoadPolicy(kind)
		if err != nil {
			return nil, err
		}
		if err := proxy.ValidatePolicy(kind, h.Rules); err != nil {
			return nil, fmt.Errorf("invalid %s policy: %w", kind, err)
		}
		book[kind] = h
	}
	return book, nil
}

type PolicyUpdate struct {
	Expected *int64          `json:"expected_revision"`
	Rules    json.RawMessage `json:"rules,omitempty"`
	Rollback *int64          `json:"rollback,omitempty"`
	Retry    bool            `json:"retry,omitempty"`
}

type PolicyNode struct {
	Token   string `json:"token"`
	Address string `json:"address"`
	Status  string `json:"status"`
	*proxy.PolicyStatus
}

type PolicyView struct {
	*models.PolicyHistory
	Proxies []PolicyNode `json:"proxies"`
}

func (s *Topom) persistPolicy(kind string, u PolicyUpdate) (*topoSnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.newContext(); err != nil {
		return nil, err
	}
	h := s.cache.policies[kind]
	if h == nil {
		return nil, fmt.Errorf("unknown policy kind")
	}
	if u.Expected == nil || *u.Expected != h.Revision {
		return nil, fmt.Errorf("policy changed: refresh before saving")
	}
	if u.Retry {
		if u.Rollback != nil || u.Rules != nil || h.Revision == 0 {
			return nil, fmt.Errorf("invalid retry")
		}
		return s.topo.Load(), nil
	}
	if u.Rollback != nil {
		if u.Rules != nil {
			return nil, fmt.Errorf("choose rules or rollback")
		}
		for _, p := range h.History {
			if p.Revision == *u.Rollback && p.Kind == kind {
				u.Rules = p.Rules
				break
			}
		}
		if u.Rules == nil {
			return nil, fmt.Errorf("unknown history revision")
		}
	}
	raw, err := json.Marshal(u.Rules)
	if err != nil {
		return nil, fmt.Errorf("invalid rules")
	}
	if err := proxy.ValidatePolicy(kind, raw); err != nil {
		return nil, err
	}
	// 手工提交时校验灰度目标。回滚保留原节点范围，不会把失联或已移除的节点替换为全量。
	if u.Rollback == nil {
		var scopes []proxy.RuleScope
		if err := json.Unmarshal(raw, &scopes); err != nil {
			return nil, err
		}
		for _, scope := range scopes {
			for _, token := range scope.Targets {
				if s.cache.proxy[token] == nil && !scope.Disabled {
					return nil, fmt.Errorf("unknown rollout target")
				}
			}
		}
	}
	next := h.Next(raw, time.Now().Unix())
	if b, err := s.store.SavePolicy(next); err != nil {
		if b == nil {
			return nil, err
		}
		if e := s.confirmTarget(s.store.PolicyPath(kind), b, err); e != nil {
			s.cache.hooks.PushBack(func() { s.cache.policies = nil })
			return nil, e
		}
	}
	s.cache.policies = maps.Clone(s.cache.policies)
	s.cache.policies[kind] = next
	s.publishTopoSnapshot()
	log.Warnf("policy %s updated revision=%d", kind, next.Revision)
	return s.topo.Load(), nil
}

func (s *Topom) policyView(kind string, u *PolicyUpdate) (*PolicyView, error) {
	if !slices.Contains(proxy.PolicyKinds(), kind) {
		return nil, fmt.Errorf("unknown policy kind")
	}
	var snap *topoSnapshot
	var err error
	if u != nil {
		s.policyWriteMu.Lock()
		defer s.policyWriteMu.Unlock()
		snap, err = s.persistPolicy(kind, *u)
	} else {
		snap, err = s.readTopoSnapshot()
	}
	if err != nil {
		return nil, err
	}
	h := snap.policies[kind]
	if h == nil {
		return nil, fmt.Errorf("policy not loaded")
	}
	tokens := slices.Sorted(maps.Keys(snap.proxy))
	var publish *models.Policy
	if u != nil {
		publish = &h.Policy
	}
	results := collectDiagnostic(tokens, func(token string, budget time.Duration) *proxy.PolicyStatus {
		c := s.newProxyClient(snap.proxy[token])
		c.SetTimeout(budget)
		v, e := c.Policy(kind, publish)
		if e != nil {
			return nil
		}
		return v
	})
	view := &PolicyView{PolicyHistory: h, Proxies: []PolicyNode{}}
	digest := h.Digest()
	st := s.readStatsView()
	for _, t := range tokens {
		v := results[t]
		node := PolicyNode{Token: t, Address: snap.proxy[t].ProxyAddr, Status: "unconfirmed", PolicyStatus: v}
		if v != nil {
			switch {
			case v.Revision < h.Revision:
				node.Status = "behind"
			case v.Revision > h.Revision || h.Revision > 0 && v.Digest != digest:
				node.Status = "conflict"
			default:
				node.Status = "ready"
			}
		} else if p := st.proxies[t]; p != nil && p.Stats != nil && time.Since(p.sampled) < 2*s.statsCollectTimeout() {
			if _, ok := p.Stats.Policies[kind]; !ok {
				node.Status = "unsupported"
			}
		}
		view.Proxies = append(view.Proxies, node)
	}
	return view, nil
}

func (s *apiServer) Policies(w http.ResponseWriter, r *http.Request) {
	if err := s.verifyXAuth(r); err != nil {
		s.writeError(w, err)
		return
	}
	// 参数组有独立的管理权限，禁止从通用策略入口修改。
	if r.PathValue("kind") == proxy.ParameterPolicy {
		s.writeError(w, fmt.Errorf("use parameters endpoint"))
		return
	}
	var u *PolicyUpdate
	if r.Method == http.MethodPut {
		b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 2*models.MaxPolicyBytes))
		u = &PolicyUpdate{}
		if err != nil || httpx.DecodeStrictJSON(b, u) != nil {
			s.writeError(w, fmt.Errorf("invalid policy update"))
			return
		}
	}
	v, err := s.topom.policyView(r.PathValue("kind"), u)
	if err != nil {
		s.writeError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	s.writeJSON(w, v)
}

func restorePolicies(c *proxy.ApiClient, token string, book policyBook, budget func() error) error {
	for kind, h := range book {
		if h.Revision == 0 {
			continue
		}
		if err := budget(); err != nil {
			return err
		}
		if v, err := c.Policy(kind, &h.Policy); err != nil || v.Revision != h.Revision || v.Digest != h.Digest() {
			// 仅当旧 Proxy 无需执行任何规则且本身不支持该类策略时才允许跳过。
			var scopes []struct {
				proxy.RuleScope
				Action    string `json:"action"`
				Template  bool   `json:"template"`
				Component string `json:"component"`
			}
			if json.Unmarshal(h.Rules, &scopes) != nil {
				return fmt.Errorf("invalid %s policy", kind)
			}
			for _, scope := range scopes {
				if kind == proxy.ParameterPolicy && (scope.Template || scope.Component != "proxy") {
					continue
				}
				if kind == proxy.AccessPolicy && scope.Action == "group" {
					continue
				}
				if !scope.Disabled && (scope.ExpiresAt == 0 || scope.ExpiresAt > time.Now().Unix()) &&
					(len(scope.Targets) == 0 || slices.Contains(scope.Targets, token)) {
					return fmt.Errorf("proxy %s did not confirm %s", token, kind)
				}
			}
			if err := budget(); err != nil {
				return err
			}
			st, e := c.Stats(0)
			if e != nil {
				return e
			}
			if _, ok := st.Policies[kind]; ok {
				return fmt.Errorf("failed to clear %s on %s", kind, token)
			}
		}
	}
	return nil
}

func repairPolicies(c *proxy.ApiClient, token string, book policyBook, st *proxy.Stats) {
	for kind, h := range book {
		if v, ok := st.Policies[kind]; ok && v.Revision < h.Revision {
			if _, e := c.Policy(kind, &h.Policy); e != nil {
				log.WarnErrorf(e, "repair %s on %s", kind, token)
			}
		}
	}
}

type accessPreviewRequest struct {
	IP    string          `json:"ip"`
	Rules json.RawMessage `json:"rules"`
}

func (s *apiServer) AccessPreview(w http.ResponseWriter, r *http.Request) {
	if err := s.verifyXAuth(r); err != nil {
		s.writeError(w, err)
		return
	}
	var req accessPreviewRequest
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 2*models.MaxPolicyBytes))
	if err != nil || httpx.DecodeStrictJSON(b, &req) != nil || len(req.Rules) > models.MaxPolicyBytes {
		s.writeError(w, fmt.Errorf("invalid access preview"))
		return
	}
	snap, err := s.topom.readTopoSnapshot()
	if err != nil {
		s.writeError(w, err)
		return
	}
	tokens := slices.Sorted(maps.Keys(snap.proxy))
	out, err := proxy.PreviewAccess(req.Rules, req.IP, tokens, time.Now().Unix())
	if err != nil {
		s.writeError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	s.writeJSON(w, out)
}
