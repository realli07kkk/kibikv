package route

import (
	"errors"
	"reflect"

	"github.com/realli07kkk/kibikv/pkg/models"
)

// Comparison 的内容比较不依赖推送序号。未带证据的旧代理也能逐 slot 检查地址。
type Comparison struct {
	Expected  string `json:"expected_sha256"`
	Effective string `json:"effective_sha256"`
	Different []int  `json:"different_slots,omitempty"`
	Evidence  []int  `json:"different_evidence,omitempty"`
	MaxEpoch  int64  `json:"max_epoch"`
	MaxSeq    int64  `json:"max_seq"`
}

func Compare(expected, current []*models.Slot, primaryOnly bool) (Comparison, error) {
	var v Comparison
	if len(expected) != models.MaxSlotNum || len(current) != len(expected) {
		return v, errors.New("incomplete routes")
	}
	for i, m := range expected {
		n := current[i]
		if m == nil || n == nil || m.Id != i || n.Id != i {
			return Comparison{}, errors.New("unexpected slot")
		}
		if n.DispatchEpoch > v.MaxEpoch || n.DispatchEpoch == v.MaxEpoch && n.DispatchSeq > v.MaxSeq {
			v.MaxEpoch, v.MaxSeq = n.DispatchEpoch, n.DispatchSeq
		}
		if m.BackendMaster != n.BackendMaster || m.MigrateMaster != n.MigrateMaster {
			v.Evidence = append(v.Evidence, i)
		}
		want, got := normalized(m, primaryOnly), normalized(n, primaryOnly)
		if !reflect.DeepEqual(want, got) {
			v.Different = append(v.Different, i)
		}
	}
	v.Expected = Digest(expected, primaryOnly)
	v.Effective = Digest(current, primaryOnly)
	return v, nil
}
