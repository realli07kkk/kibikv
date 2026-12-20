package models

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"

	"github.com/realli07kkk/kibikv/internal/identifier"
)

// 一个 key 同时保存生效目标和最近版本，避免写入成功但历史记录缺失。
const MaxPolicyBytes = 64 << 10
const MaxPolicyHistory = 8

type Policy struct {
	Kind      string          `json:"kind"`
	Revision  int64           `json:"revision"`
	UpdatedAt int64           `json:"updated_at"`
	Rules     json.RawMessage `json:"rules"`
}

type PolicyHistory struct {
	Policy
	History []Policy `json:"history"`
}

// 原始规则用于管理面回显。仅在受信的管理接口上返回，统计路径只传递摘要。
func (p Policy) Digest() string {
	var b bytes.Buffer
	if json.Compact(&b, p.Rules) != nil {
		return ""
	}
	hash := sha256.Sum256(b.Bytes())
	return hex.EncodeToString(hash[:])
}

func (h *PolicyHistory) Next(rules json.RawMessage, now int64) *PolicyHistory {
	p := Policy{Kind: h.Kind, Revision: h.Revision + 1, UpdatedAt: now, Rules: rules}
	return &PolicyHistory{Policy: p, History: append([]Policy{h.Policy}, h.History[:min(len(h.History), MaxPolicyHistory-1)]...)}
}

var validPolicyKind = identifier.MustCompile(1, 48, "[a-z][a-z0-9-]*")

func (s *Store) PolicyPath(kind string) string {
	if !validPolicyKind.MatchString(kind) {
		return ""
	}
	return path.Join(ProductDir(s.product), "policies", kind)
}

func (s *Store) LoadPolicy(kind string) (*PolicyHistory, error) {
	k := s.PolicyPath(kind)
	if k == "" {
		return nil, fmt.Errorf("invalid policy kind")
	}
	data, err := s.client.Read(k, false)
	if err != nil {
		return nil, err
	}
	if data == nil {
		return &PolicyHistory{Policy: Policy{Kind: kind, Rules: json.RawMessage("[]")}, History: []Policy{}}, nil
	}
	var h PolicyHistory
	if json.Unmarshal(data, &h) != nil || h.Kind != kind || h.Revision < 1 || len(h.History) > MaxPolicyHistory {
		return nil, fmt.Errorf("invalid %s policy history", kind)
	}
	return &h, nil
}

func (s *Store) SavePolicy(h *PolicyHistory) ([]byte, error) {
	key := s.PolicyPath(h.Kind)
	b, err := json.Marshal(h)
	if err != nil || len(b) > 1<<20 || key == "" {
		return nil, fmt.Errorf("invalid policy record")
	}
	return b, s.client.Update(key, b)
}
