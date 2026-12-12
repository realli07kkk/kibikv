package proxy

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"net/netip"
	"strings"

	"github.com/realli07kkk/kibikv/pkg/models"
)

// 空字段表示不限。键、槽和分组必须由同一个键满足，不能在多键请求中拼凑匹配。
type RequestMatch struct {
	Source    string `json:"source,omitempty"`
	User      string `json:"user,omitempty"`
	DB        *int32 `json:"db,omitempty"`
	Command   string `json:"command,omitempty"`
	Access    string `json:"access,omitempty"`
	Key       string `json:"key,omitempty"`
	KeyType   string `json:"key_type,omitempty"`
	KeyBase64 bool   `json:"key_base64,omitempty"`
	Slot      *int   `json:"slot,omitempty"`
	Group     int    `json:"group,omitempty"`
}

type requestMatcher struct {
	RequestMatch
	source         netip.Prefix
	prefix, suffix []byte
	keyed          bool
}

func policyNetwork(s string) (netip.Prefix, error) {
	if a, err := netip.ParseAddr(s); err == nil && a.Zone() == "" {
		a = a.Unmap()
		return netip.PrefixFrom(a, a.BitLen()), nil
	}
	n, err := netip.ParsePrefix(s)
	if err != nil || n.Addr().Is4In6() || n.Masked() != n {
		return netip.Prefix{}, fmt.Errorf("expected IP or canonical CIDR")
	}
	return n, nil
}

func compileMatch(m RequestMatch) (requestMatcher, error) {
	x := requestMatcher{RequestMatch: m}
	if m.Source != "" {
		var err error
		x.source, err = policyNetwork(m.Source)
		if err != nil {
			return x, err
		}
	}
	if m.DB != nil && *m.DB < 0 || m.Slot != nil && (*m.Slot < 0 || *m.Slot >= MaxSlotNum) || m.Group < 0 || m.Group > models.MaxGroupId || len(m.User) > 256 {
		return x, fmt.Errorf("invalid DB, slot, group or user")
	}
	if m.Access != "" && m.Access != "read" && m.Access != "write" {
		return x, fmt.Errorf("invalid access")
	}
	if m.Command != "" {
		x.Command = strings.ToUpper(m.Command)
		if _, ok := opTable[x.Command]; !ok || x.Command == "AUTH" || x.Command == "QUIT" {
			return x, fmt.Errorf("invalid command")
		}
	}
	key := []byte(m.Key)
	if m.KeyBase64 {
		var err error
		key, err = base64.StdEncoding.Strict().DecodeString(m.Key)
		if err != nil {
			return x, fmt.Errorf("invalid base64 key")
		}
	}
	if len(key) > 1024 || len(key) == 0 && (m.KeyType != "" || m.KeyBase64) {
		return x, fmt.Errorf("invalid key")
	}
	x.keyed = len(key) > 0 || m.Slot != nil || m.Group != 0
	switch m.KeyType {
	case "", "exact", "prefix":
		x.prefix = key
	case "glob":
		// 仅支持一个星号。无需正则引擎或回溯，匹配开销与模式长度有界。
		i := bytes.IndexByte(key, '*')
		if i < 0 || len(key) == 1 || bytes.IndexByte(key[i+1:], '*') >= 0 {
			return x, fmt.Errorf("glob expects one * and a literal")
		}
		x.prefix, x.suffix = key[:i], key[i+1:]
	default:
		return x, fmt.Errorf("invalid key type")
	}
	return x, nil
}

type requestFacts struct {
	router  *Router
	session *Session
	r       *Request
	ip      netip.Addr
	keys    requestKeys
	parsed  bool
}

func (f *requestFacts) sourceIP() netip.Addr {
	if !f.ip.IsValid() && f.session != nil {
		f.ip = f.session.peerIP
		if !f.ip.IsValid() {
			f.ip = clientIP(f.session)
		}
	}
	return f.ip
}
func (m *requestMatcher) matches(f *requestFacts) bool {
	return m.match(f, nil)
}

func (m *requestMatcher) match(f *requestFacts, index *int) bool {
	r := f.r
	if m.Command != "" && m.Command != r.OpStr || m.DB != nil && *m.DB != r.Database ||
		m.Access != "" && (m.Access == "read") != r.IsReadOnly() {
		return false
	}
	if m.User != "" {
		user := "default"
		if r.ACLIdentity != nil {
			user = r.ACLIdentity.Username
		}
		if m.User != user {
			return false
		}
	}
	if m.source.IsValid() && !m.source.Contains(f.sourceIP()) {
		return false
	}
	if !m.keyed {
		return true
	}
	if !f.parsed {
		f.keys = r.keysForPolicy()
		f.parsed = true
	}
	for i := 0; i < f.keys.n; i++ {
		k := f.keys.at(i)
		if m.Key != "" {
			switch m.KeyType {
			case "prefix", "glob":
				if len(k) < len(m.prefix)+len(m.suffix) || !bytes.HasPrefix(k, m.prefix) || !bytes.HasSuffix(k, m.suffix) {
					continue
				}
			default:
				if !bytes.Equal(k, m.prefix) {
					continue
				}
			}
		}
		if m.Slot != nil || m.Group != 0 {
			slot := int(Hash(k) % MaxSlotNum)
			if m.Slot != nil && *m.Slot != slot {
				continue
			}
			if m.Group != 0 {
				st := f.router.slots[slot].state.Load()
				if st == nil || st.backendID != m.Group {
					continue
				}
			}
		}
		if index != nil {
			*index = i
		}
		return true
	}
	return false
}
