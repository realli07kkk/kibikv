package topom

import (
	"testing"

	"github.com/realli07kkk/kibikv/pkg/models"
)

// 每个字节代表一次旧通知、Sentinel 选举或经物理确认的人工提升。
// 以已接受的最高 Sentinel 配置版本为独立参考值，检查过期选举和跨主库提升版本的通知。
func FuzzMasterElectionOrder(f *testing.F) {
	f.Add([]byte{0, 1, 2, 1, 3, 0x82, 4, 0x42, 7})
	f.Add([]byte{0xff, 0x7f, 0x1, 0xfe, 0x80, 0x7d})
	f.Fuzz(func(t *testing.T, events []byte) {
		g := new(models.Group)
		var gen uint64
		var source string
		var high int64
		for _, event := range events[:min(len(events), 128)] {
			if event&0x80 != 0 {
				g.Master = g.Master.Promotion()
				source = models.MasterPromotion
				gen++
			} else {
				epoch := int64(event&63) - 1
				observed := event&64 == 0
				next, ok := (masterElection{addr: "candidate", epoch: epoch, observed: observed}).next(g)
				accept := source == ""
				if observed {
					accept = epoch >= 0 && (source == "" || epoch > high)
					if accept {
						high, source = epoch, models.MasterSentinel
					}
				}
				if ok != accept {
					t.Fatalf("基线 %+v, 事件 %d 意外变更 %t", g.Master, event, ok)
				}
				if ok {
					g.Master = next
				}
			}
			if !g.Master.Valid() || g.Master.Generation != gen || g.Master.Epoch != high || g.Master.Source != source {
				t.Fatalf("主库证据错序 %+v", g.Master)
			}
		}
	})
}
