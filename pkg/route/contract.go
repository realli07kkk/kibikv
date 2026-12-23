// Package route 定义 Dashboard 与 Proxy 之间的路由回执和生效内容摘要。
// 只依赖拓扑模型，复核工具无需启动或导入代理引擎。
package route

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"

	"github.com/realli07kkk/kibikv/pkg/models"
)

// Digest 同时支持部分 slot、slot 锁和 slot 迁移。证据与任期另行核验，不改变旧的滚动升级摘要。
func Digest(slots []*models.Slot, primaryOnly bool) string {
	h := sha256.New()
	enc := json.NewEncoder(h)
	for _, s := range slots {
		if s == nil || s.Id < 0 || s.Id >= models.MaxSlotNum {
			return ""
		}
		v := normalized(s, primaryOnly)
		if enc.Encode(v) != nil {
			return ""
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

func normalized(s *models.Slot, primaryOnly bool) models.Slot {
	v := *s
	v.DispatchEpoch, v.DispatchSeq = 0, 0
	v.BackendMaster, v.MigrateMaster = models.MasterEvidence{}, models.MasterEvidence{}
	if primaryOnly {
		v.ReplicaGroups = nil
	}
	if v.BackendAddr == "" {
		v.BackendAddrGroupId = 0
	}
	if v.MigrateFrom == "" {
		v.MigrateFromGroupId = 0
	}
	return v
}

func StableDigest(slots []*models.Slot, primaryOnly bool) string {
	if len(slots) != models.MaxSlotNum {
		return ""
	}
	for i, s := range slots {
		if s == nil || s.Id != i || s.Locked || s.MigrateFrom != "" || s.BackendAddr == "" || s.BackendAddrGroupId <= 0 {
			return ""
		}
	}
	return Digest(slots, primaryOnly)
}

type Receipt struct {
	Epoch       int64  `json:"epoch"`
	Seq         int64  `json:"seq"`
	Digest      string `json:"digest"`
	PrimaryOnly bool   `json:"primary_only"`
	Unaffected  string `json:"unaffected_sha256,omitempty"`
	Pending     []int  `json:"pending_groups,omitempty"`
	Legacy      bool   `json:"-"`
}

func (v *Receipt) UnmarshalJSON(data []byte) error {
	if string(data) == `"OK"` {
		*v = Receipt{Legacy: true}
		return nil
	}
	type wire Receipt
	return json.Unmarshal(data, (*wire)(v))
}

func (v *Receipt) Check(slots []*models.Slot) error {
	if v == nil || len(slots) == 0 {
		return errors.New("missing route receipt")
	}
	if v.Legacy {
		return nil
	}
	if v.Epoch != slots[0].DispatchEpoch || v.Seq != slots[0].DispatchSeq || !validDigest(v.Digest) {
		return errors.New("unexpected route receipt version")
	}
	if len(v.Pending) == 0 {
		if v.Digest != Digest(slots, v.PrimaryOnly) {
			return errors.New("effective route differs from dispatch")
		}
		return nil
	}
	if !validIDs(v.Pending, 1, models.MaxGroupId) {
		return errors.New("invalid pending groups")
	}
	left, seen := unaffected(slots, v.Pending)
	if seen != len(v.Pending) {
		return errors.New("pending group outside dispatch")
	}
	// 只有整批完全相符或其余 slot 的摘要可核对，才允许缩小待恢复范围。
	if len(left) > 0 && v.Digest != Digest(slots, v.PrimaryOnly) && v.Unaffected != Digest(left, v.PrimaryOnly) {
		return errors.New("unverified routes outside conflicting groups")
	}
	return nil
}

func unaffected(slots []*models.Slot, groups []int) ([]*models.Slot, int) {
	seen := make(map[int]struct{}, len(groups))
	left := make([]*models.Slot, 0, len(slots))
	for _, m := range slots {
		conflict := false
		for _, gid := range [...]int{m.BackendAddrGroupId, m.MigrateFromGroupId} {
			if gid != 0 {
				if _, ok := slices.BinarySearch(groups, gid); ok {
					seen[gid] = struct{}{}
					conflict = true
				}
			}
		}
		if !conflict {
			left = append(left, m)
		}
	}
	return left, len(seen)
}

// 全批摘要保留作诊断，另给未冲突的 slot 独立出具回执。
func (v *Receipt) SetUnaffected(effective []*models.Slot) {
	if len(v.Pending) == 0 {
		return
	}
	if left, _ := unaffected(effective, v.Pending); len(left) > 0 {
		v.Unaffected = Digest(left, v.PrimaryOnly)
	}
}
