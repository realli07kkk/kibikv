package topom

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
)

// Dashboard 仅持进程期密钥，密文随 Proxy 的活动规则一起销毁。
// 重启后重新输入键，通过本轮随机挑战核验，不向控制台回传明文或密文。
type cacheTickets struct {
	box  cipher.AEAD
	boot []byte
}

func (s *Topom) cacheTickets() (cacheTickets, error) {
	if s.cacheTicketKey == [32]byte{} {
		if _, err := rand.Read(s.cacheTicketKey[:]); err != nil {
			return cacheTickets{}, err
		}
	}
	block, e := aes.NewCipher(s.cacheTicketKey[:])
	if e != nil {
		return cacheTickets{}, e
	}
	box, e := cipher.NewGCMWithRandomNonce(block)
	boot := sha256.Sum256(s.cacheTicketKey[:])
	return cacheTickets{box, boot[:8]}, e
}

func ticketLabel(id string, db int32) []byte { return []byte(fmt.Sprintf("%s/%d", id, db)) }

func (t cacheTickets) seal(u proxy.CacheRuleChange) []byte {
	return t.box.Seal(slices.Clone(t.boot), nil, u.Key, ticketLabel(u.ID, u.DB))
}

type CacheBatch struct {
	ID        string   `json:"id"`
	DB        int32    `json:"db"`
	Slot      int      `json:"slot"`
	TTLMS     int64    `json:"ttl_ms"`
	ExpiresMS int64    `json:"expires_ms"`
	Nodes     int      `json:"nodes"`
	Conflict  bool     `json:"conflict"`
	Diverged  bool     `json:"diverged"`
	NeedsKey  bool     `json:"needs_key"`
	Aliases   []string `json:"aliases,omitempty"`
}

type cacheBatch struct {
	CacheBatch
	fingerprint string
	proof       string
	ticket      []byte
	unverified  bool
}
type cacheIndex map[string]*cacheBatch

func (t cacheTickets) index(views map[string]*proxy.CacheRulesView) cacheIndex {
	out := make(cacheIndex)
	type identity struct {
		db    int32
		proof string
	}
	names := make(map[identity][]string)
	for _, token := range slices.Sorted(maps.Keys(views)) {
		v := views[token]
		if v == nil {
			continue
		}
		for _, r := range v.Rules {
			p := v.Proofs[r.ID]
			b := out[r.ID]
			if b == nil {
				b = &cacheBatch{CacheBatch: CacheBatch{ID: r.ID, DB: r.DB, Slot: r.Slot, TTLMS: r.TTLMS, ExpiresMS: r.ExpiresMS, NeedsKey: true}, proof: p.Digest, fingerprint: r.Fingerprint}
				out[r.ID] = b
			}
			b.Nodes++
			if b.proof == "" {
				b.proof = p.Digest
			}
			if p.Digest == "" {
				b.unverified = true
			}
			if b.DB != r.DB || b.Slot != r.Slot || p.Digest != "" && b.proof != p.Digest {
				b.Conflict = true
			}
			if b.TTLMS != r.TTLMS || b.ExpiresMS != r.ExpiresMS {
				b.Diverged = true
			}
			if bytes.HasPrefix(p.Ticket, t.boot) && len(p.Ticket) > len(t.boot)+t.box.Overhead() {
				b.ticket = p.Ticket
				b.NeedsKey = false
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(out)) {
		b := out[id]
		if b.proof == "" {
			continue
		}
		k := identity{b.DB, b.proof}
		names[k] = append(names[k], id)
	}
	for _, ids := range names {
		if len(ids) < 2 {
			continue
		}
		for _, id := range ids {
			out[id].Aliases = ids
		}
	}
	return out
}

func (t cacheTickets) expose(v *ClusterCacheRules, views map[string]*proxy.CacheRulesView) cacheIndex {
	idx := t.index(views)
	for _, id := range slices.Sorted(maps.Keys(idx)) {
		v.Batches = append(v.Batches, idx[id].CacheBatch)
	}
	return idx
}

func (t cacheTickets) expand(b *cacheBatch, a *CacheRuleUpdate, salt [32]byte) (proxy.CacheRuleChange, error) {
	if b == nil || b.DB != a.DB || b.Conflict || b.Diverged || len(b.Aliases) > 0 || b.unverified {
		return proxy.CacheRuleChange{}, fmt.Errorf("规则缺失、版本不支持或存在冲突，请刷新并核对批次")
	}
	key := slices.Clone(a.Key)
	if len(key) == 0 && !b.NeedsKey {
		var e error
		key, e = t.box.Open(nil, nil, b.ticket[len(t.boot):], ticketLabel(b.ID, b.DB))
		if e != nil {
			return proxy.CacheRuleChange{}, fmt.Errorf("无法核验规则，请重新输入键名")
		}
	}
	if len(key) == 0 || b.proof != proxy.TrafficFingerprint(salt, key) || b.Slot != int(proxy.Hash(key)%models.MaxSlotNum) {
		clear(key)
		return proxy.CacheRuleChange{}, fmt.Errorf("请重新输入与原规则一致的键名")
	}
	return proxy.CacheRuleChange{Operation: "expand", ID: b.ID, DB: b.DB, Key: key, TTLMS: b.TTLMS, ExpiresMS: b.ExpiresMS,
		AcceptStale: a.AcceptStale, Fingerprint: b.fingerprint}, nil
}

func (s *Topom) planCacheChange(a *CacheRuleUpdate, idx cacheIndex, t cacheTickets, salt [32]byte, now time.Time) (proxy.CacheRuleChange, error) {
	u := proxy.CacheRuleChange{Operation: a.Operation, ID: a.ID, DB: a.DB, TTLMS: a.TTLMS, AcceptStale: a.AcceptStale}
	b := idx[a.ID]
	u.ConfirmClear = a.ConfirmClear
	u.EntryID = a.EntryID
	if a.Operation == "add" || a.Operation == "renew" {
		if a.Seconds < 10 || a.Seconds > 3600 {
			return u, fmt.Errorf("生效时间须为 10 至 3600 秒")
		}
		u.ExpiresMS = now.Add(time.Duration(a.Seconds) * time.Second).UnixMilli()
	}
	switch a.Operation {
	case "clear_entry", "clear_all", "clear_key":
		if a.Seconds != 0 || a.Fingerprint != "" || a.Operation == "clear_entry" && a.Target == "all" {
			return u, fmt.Errorf("请核对清理参数和节点范围")
		}
		u.Key = slices.Clone(a.Key)
		return u, nil
	case "revoke":
		return u, nil
	case "revoke_batch":
		if a.Target != "all" || b == nil || b.Conflict || b.DB != a.DB {
			return u, fmt.Errorf("请核对撤销范围和批次")
		}
		for _, id := range b.Aliases {
			if idx[id].Conflict || idx[id].unverified {
				return u, fmt.Errorf("冲突键无法核对，请逐节点撤销")
			}
		}
		u.Operation = "revoke"
		return u, nil
	case "renew":
		if a.Target != "all" || b == nil || b.Conflict || b.DB != a.DB || len(b.Aliases) > 0 {
			return u, fmt.Errorf("请核对续期范围和冲突规则")
		}
		return u, nil
	case "expand":
		return t.expand(b, a, salt)
	case "add":
		if a.Fingerprint != "" {
			if e := s.checkTrafficKey(a.Fingerprint, a.Key); e != nil {
				return u, e
			}
		}
		proof := proxy.TrafficFingerprint(salt, a.Key)
		for _, other := range idx {
			if other.DB == a.DB && other.proof == proof {
				if a.TTLMS != other.TTLMS {
					return u, fmt.Errorf("同一键已有不同 TTL，请先调整原规则")
				}
				return t.expand(other, a, salt)
			}
		}
		var id [16]byte
		_, _ = rand.Read(id[:])
		u.ID = hex.EncodeToString(id[:])
		u.Key = slices.Clone(a.Key)
		u.Fingerprint = a.Fingerprint
		return u, nil
	default:
		return u, fmt.Errorf("不支持的缓存操作")
	}
}

func checkCacheSlot(snap *topoSnapshot, slot int) error {
	if slot < 0 || slot >= len(snap.slots) || snap.slots[slot] == nil || snap.slots[slot].GroupId == 0 || snap.slots[slot].Action.State != "" {
		return fmt.Errorf("当前 slot 不可用或正在迁移")
	}
	g := snap.group[snap.slots[slot].GroupId]
	if g == nil || g.Promoting.State != "" || g.PitrJobID != "" || g.OutOfSync {
		return fmt.Errorf("目标组正在变更或尚未同步")
	}
	return nil
}

func hasRule(v *proxy.CacheRulesView, id string) bool {
	return v != nil && slices.ContainsFunc(v.Rules, func(r proxy.CacheRuleStatus) bool { return r.ID == id })
}

func cacheChangeConfirmed(v *proxy.CacheRulesView, u proxy.CacheRuleChange) bool {
	if v == nil {
		return false
	}
	if u.ConfirmClear {
		return v.Cleared != nil && v.Revision != "" && v.Revision != u.ExpectedRevision
	}
	if u.Operation == "revoke" {
		return !hasRule(v, u.ID)
	}
	return slices.ContainsFunc(v.Rules, func(r proxy.CacheRuleStatus) bool {
		return r.ID == u.ID && r.DB == u.DB && r.TTLMS == u.TTLMS && r.ExpiresMS == u.ExpiresMS
	})
}
