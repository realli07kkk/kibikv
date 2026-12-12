package topom

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
)

// 规则为临时变更，Dashboard 只转发键字节，不在 coordinator 中保存或在重启时重放。
type CacheRuleUpdate struct {
	ConfirmClear     bool   `json:"confirm_clear,omitempty"`
	EntryID          string `json:"entry_id,omitempty"`
	Operation        string `json:"operation"`
	ExpectedRevision string `json:"expected_revision"`
	Target           string `json:"target"`
	ID               string `json:"id,omitempty"`
	DB               int32  `json:"db"`
	Key              []byte `json:"key_base64,omitempty"`
	Fingerprint      string `json:"fingerprint,omitempty"`
	TTLMS            int64  `json:"ttl_ms,omitempty"`
	Seconds          int    `json:"seconds,omitempty"`
	AcceptStale      bool   `json:"accept_stale"`
}

type ProxyCacheRules struct {
	proxy.CacheRulesView
	Token   string `json:"token"`
	Address string `json:"address"`
	Status  string `json:"status"`
}

type ClusterCacheRules struct {
	Batches   []CacheBatch      `json:"batches"`
	Unchanged int               `json:"unchanged"`
	Revision  string            `json:"revision"`
	Proxies   []ProxyCacheRules `json:"proxies"`
	RuleID    string            `json:"rule_id,omitempty"`
	Targeted  int               `json:"targeted"`
	Confirmed int               `json:"confirmed"`
}

func clusterCacheRules(snap *topoSnapshot, views map[string]*proxy.CacheRulesView, states map[string]string) *ClusterCacheRules {
	res := new(ClusterCacheRules)
	digest := sha256.New()
	for _, token := range slices.Sorted(maps.Keys(snap.proxy)) {
		entry := ProxyCacheRules{Address: snap.proxy[token].ProxyAddr, Token: token, Status: "unavailable"}
		if current := views[token]; current != nil {
			entry.CacheRulesView = *current
			entry.Proofs = nil
			entry.Status = "ready"
		}
		if state, ok := states[token]; ok {
			entry.Status = state
			res.Targeted++
			if state == "unchanged" {
				res.Unchanged++
			}
			if state == "confirmed" || state == "unchanged" {
				res.Confirmed++
			}
		}
		fmt.Fprintf(digest, "%s=%s\n", token, entry.Revision)
		res.Proxies = append(res.Proxies, entry)
	}
	res.Revision = hex.EncodeToString(digest.Sum(nil))
	return res
}

func (s *Topom) CacheRules(action *CacheRuleUpdate) (*ClusterCacheRules, error) {
	s.cacheRulesMu.Lock()
	defer s.cacheRulesMu.Unlock()
	snap, err := s.readTopoSnapshot()
	if err != nil {
		return nil, err
	}
	box, err := s.cacheTickets()
	if err != nil {
		return nil, err
	}
	var salt [32]byte
	_, _ = rand.Read(salt[:])
	challenge := hex.EncodeToString(salt[:])
	tokens := slices.Sorted(maps.Keys(snap.proxy))
	read := func(token string, budget time.Duration) *proxy.CacheRulesView {
		c := s.newProxyClient(snap.proxy[token])
		c.SetTimeout(budget)
		v, err := c.CacheRulesWithChallenge(nil, challenge)
		if err != nil {
			return nil
		}
		return v
	}
	before := collectDiagnostic(tokens, read)
	current := clusterCacheRules(snap, before, nil)
	idx := box.expose(current, before)
	if action == nil {
		return current, nil
	}
	if current.Revision != action.ExpectedRevision {
		return nil, fmt.Errorf("规则或节点已变化，请刷新后重试")
	}
	if len(tokens) == 0 {
		return nil, fmt.Errorf("没有可用的 Proxy")
	}
	targets := tokens
	if action.Target != "all" {
		if snap.proxy[action.Target] == nil {
			return nil, fmt.Errorf("请选择当前 Proxy 或 all")
		}
		targets = []string{action.Target}
	}
	now := time.Now()
	change, e := s.planCacheChange(action, idx, box, salt, now)
	if e != nil {
		return nil, e
	}
	defer clear(change.Key)
	change.ExpectedRevision = current.Revision
	if err := change.Validate(now); err != nil {
		return nil, err
	}
	switch change.Operation {
	case "add", "expand":
		if err := checkCacheSlot(snap, int(proxy.Hash(change.Key)%models.MaxSlotNum)); err != nil {
			return nil, err
		}
		change.Ticket = box.seal(change)
		// 无法确认范围时禁止生成另一个 ID。已知批次补发允许部分节点暂时不可用。
		if change.Operation == "add" {
			for _, token := range targets {
				v := before[token]
				if v == nil || int(change.DB) >= v.Databases || v.MaxBytes == 0 {
					return nil, fmt.Errorf("目标节点未响应或 DB / 缓存容量不可用")
				}
			}
		}
	case "renew":
		if err := checkCacheSlot(snap, idx[change.ID].Slot); err != nil {
			return nil, err
		}
		targets = slices.DeleteFunc(slices.Clone(targets), func(token string) bool { return before[token] != nil && !hasRule(before[token], change.ID) })
	}
	if fresh, e := s.readTopoSnapshot(); e != nil || topologyDigest(fresh) != topologyDigest(snap) {
		return nil, fmt.Errorf("下发前拓扑已变化，请重新确认")
	}
	type result struct {
		view  *proxy.CacheRulesView
		state string
	}
	updated := collectDiagnostic(targets, func(token string, budget time.Duration) *result {
		if before[token] == nil {
			return nil
		}
		c := s.newProxyClient(snap.proxy[token])
		c.SetTimeout(budget)
		req := change
		req.ExpectedRevision = before[token].Revision
		if req.Operation == "expand" && hasRule(before[token], req.ID) {
			return &result{before[token], "unchanged"}
		}
		if action.Operation == "revoke_batch" {
			for _, id := range idx[change.ID].Aliases {
				if hasRule(before[token], id) {
					req.ID = id
					break
				}
			}
		}
		if req.ConfirmClear && before[token].Usage == nil || req.Operation == "expand" && !before[token].Rollout {
			return &result{before[token], "unsupported"}
		}
		view, e := c.CacheRulesWithChallenge(&req, challenge)
		if e != nil {
			// RPC 失败可能包含内部地址或认证参数，只给出固定的可操作分类。
			state := "unconfirmed"
			for _, reason := range []string{"already configured", "slot is unstable", "too many", "rules changed", "deadline"} {
				if strings.Contains(e.Error(), reason) {
					state = reason
					break
				}
			}
			return &result{before[token], state}
		}
		if !cacheChangeConfirmed(view, req) {
			return &result{view, "unconfirmed"}
		}
		return &result{view, "confirmed"}
	})
	states := make(map[string]string, len(targets))
	for _, token := range targets {
		if r := updated[token]; r != nil {
			before[token] = r.view
			states[token] = r.state
		} else {
			before[token] = nil
			states[token] = "unavailable"
		}
	}
	v := clusterCacheRules(snap, before, states)
	box.expose(v, before)
	v.RuleID = change.ID
	return v, nil
}
