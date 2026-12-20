package proxy

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sync"

	"github.com/realli07kkk/kibikv/internal/identifier"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/utils/httpx"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

const RateLimitPolicy = "rate-limit"

// 类型白名单同时用于校验路径和识别混合版本 Proxy 的能力。
func PolicyKinds() []string {
	return []string{RateLimitPolicy, ConnectionPolicy, AccessPolicy, CommandControlPolicy, AutoCachePolicy, ParameterPolicy, ReadRoutingPolicy}
}

type RuleScope struct {
	ID        string   `json:"id"`
	Priority  int      `json:"priority,omitempty"`
	Disabled  bool     `json:"disabled,omitempty"`
	Mode      string   `json:"mode"`
	Targets   []string `json:"targets,omitempty"`
	StartsAt  int64    `json:"starts_at,omitempty"`
	ExpiresAt int64    `json:"expires_at,omitempty"`
}

var ruleName = identifier.MustCompile(1, 96, "[a-zA-Z0-9_.:-]+")

func (s RuleScope) validate(seen map[string]bool) error {
	if !ruleName.MatchString(s.ID) || seen[s.ID] {
		return fmt.Errorf("invalid or duplicate rule id")
	}
	seen[s.ID] = true
	if s.Mode != "observe" && s.Mode != "enforce" {
		return fmt.Errorf("mode must be observe or enforce")
	}
	if s.Priority < 0 || s.Priority > 1000000 || s.StartsAt < 0 || s.StartsAt > 253402300799 || s.ExpiresAt > 253402300799 ||
		s.ExpiresAt != 0 && s.ExpiresAt <= s.StartsAt {
		return fmt.Errorf("invalid priority or time range")
	}
	if len(s.Targets) > 256 {
		return fmt.Errorf("too many targets")
	}
	for i, t := range s.Targets {
		if !ruleName.MatchString(t) || slices.Contains(s.Targets[:i], t) {
			return fmt.Errorf("invalid target")
		}
	}
	return nil
}

func (s RuleScope) applies(token string) bool {
	return !s.Disabled && (len(s.Targets) == 0 || slices.Contains(s.Targets, token))
}
func (s RuleScope) active(now int64) bool {
	return now >= s.StartsAt && (s.ExpiresAt == 0 || now < s.ExpiresAt)
}

type PolicyVersion struct {
	Revision int64  `json:"revision"`
	Digest   string `json:"digest,omitempty"`
}

type RuleCounters struct {
	Reads       *ReadCounts     `json:"reads,omitempty"`
	Automatic   *AutoCacheStats `json:"automatic,omitempty"`
	Remaining   *float64        `json:"remaining,omitempty"`
	Saturated   uint64          `json:"saturated,omitempty"`
	ID          string          `json:"id"`
	Matched     uint64          `json:"matched"`
	Rejected    uint64          `json:"rejected"`
	WouldReject uint64          `json:"would_reject"`
	Input       uint64          `json:"input,omitempty"`
	Output      uint64          `json:"output,omitempty"`
	Delayed     uint64          `json:"delayed,omitempty"`
	WouldDelay  uint64          `json:"would_delay,omitempty"`
	Capped      uint64          `json:"capped,omitempty"`
}

type PolicyStatus struct {
	Replicas   []ReplicaView      `json:"replicas,omitempty"`
	Parameters *ParameterSnapshot `json:"parameters,omitempty"`
	PolicyVersion
	Counters []RuleCounters `json:"counters"`
}

type runtimePolicy interface {
	install(*Router, string)
	counters() []RuleCounters
}

type installedPolicy struct {
	PolicyVersion
	runtimePolicy
}

type policyStore struct {
	mu     sync.Mutex
	values map[string]installedPolicy
}

func compilePolicy(kind string, rules json.RawMessage) (runtimePolicy, error) {
	if len(rules) > models.MaxPolicyBytes {
		return nil, fmt.Errorf("policy exceeds size limit")
	}
	switch kind {
	case ReadRoutingPolicy:
		return compileReadPolicy(rules)
	case ParameterPolicy:
		return compileParameters(rules)
	case AutoCachePolicy:
		return compileAutoCache(rules)
	case RateLimitPolicy:
		return compileRatePolicy(rules)
	case ConnectionPolicy:
		return compileConnectionPolicy(rules)
	case AccessPolicy:
		return compileAccessPolicy(rules)
	case CommandControlPolicy:
		return compileCommandPolicy(rules)
	default:
		return nil, fmt.Errorf("unknown policy kind")
	}
}

func ValidatePolicy(kind string, rules json.RawMessage) error {
	_, err := compilePolicy(kind, rules)
	return err
}

func (d *Router) applyPolicy(token string, p models.Policy) error {
	if p.Revision <= 0 || p.Revision > 1<<53-1 {
		return fmt.Errorf("invalid revision")
	}
	rules, err := json.Marshal(p.Rules)
	if err != nil {
		return fmt.Errorf("invalid rules")
	}
	p.Rules = rules
	version := PolicyVersion{Revision: p.Revision, Digest: p.Digest()}
	policy, err := compilePolicy(p.Kind, p.Rules)
	if err != nil {
		return err
	}
	d.policies.mu.Lock()
	defer d.policies.mu.Unlock()
	if d.policies.values == nil {
		d.policies.values = make(map[string]installedPolicy)
	}
	prev := d.policies.values[p.Kind]
	if version == prev.PolicyVersion {
		return nil
	}
	if version.Revision <= prev.Revision {
		return fmt.Errorf("stale or conflicting policy")
	}
	if version.Digest == prev.Digest {
		policy = prev.runtimePolicy
	} else {
		policy.install(d, token)
	}
	d.policies.values[p.Kind] = installedPolicy{version, policy}
	return nil
}

func (d *Router) policyVersions() map[string]PolicyVersion {
	d.policies.mu.Lock()
	defer d.policies.mu.Unlock()
	versions := make(map[string]PolicyVersion)
	for _, kind := range PolicyKinds() {
		versions[kind] = d.policies.values[kind].PolicyVersion
	}
	return versions
}

func (d *Router) policyStatus(kind string) *PolicyStatus {
	d.policies.mu.Lock()
	p := d.policies.values[kind]
	result := &PolicyStatus{PolicyVersion: p.PolicyVersion, Counters: []RuleCounters{}}
	if kind == ReadRoutingPolicy {
		result.Replicas = d.replicaView()
	}
	if kind == ParameterPolicy {
		result.Parameters = d.parameterSnapshot()
	}
	d.policies.mu.Unlock()
	if p.runtimePolicy != nil {
		// 准入规则的计数由本实例的连接注册锁保护。
		if kind == AccessPolicy || kind == ConnectionPolicy {
			d.sessions.registry.RLock()
			defer d.sessions.registry.RUnlock()
		}
		result.Counters = p.counters()
	}
	return result
}

func (s *apiServer) Policy(w http.ResponseWriter, r *http.Request) {
	if err := s.verifyXAuth(r); err != nil {
		s.writeError(w, err)
		return
	}
	kind := r.PathValue("kind")
	if !slices.Contains(PolicyKinds(), kind) {
		s.writeError(w, fmt.Errorf("unknown policy kind"))
		return
	}
	if r.Method == http.MethodPut {
		var p models.Policy
		b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 2*models.MaxPolicyBytes))
		if err != nil || httpx.DecodeStrictJSON(b, &p) != nil || p.Kind != kind {
			s.writeError(w, fmt.Errorf("invalid policy"))
			return
		}
		if err := s.proxy.router.applyPolicy(s.proxy.model.Token, p); err != nil {
			s.writeError(w, err)
			return
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	s.writeJSON(w, s.proxy.router.policyStatus(kind))
}

func (c *ApiClient) Policy(kind string, p *models.Policy) (*PolicyStatus, error) {
	if !slices.Contains(PolicyKinds(), kind) {
		return nil, fmt.Errorf("unknown policy kind")
	}
	url := c.encodeURL("/api/proxy/policies/%s/%s", c.xauth, kind)
	v := new(PolicyStatus)
	if p != nil {
		return v, rpc.ApiPutJsonWithTimeout(url, p, v, c.timeout)
	}
	return v, rpc.ApiGetJsonWithTimeout(url, v, c.timeout)
}
