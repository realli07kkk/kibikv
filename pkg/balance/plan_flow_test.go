package balance

import (
	"crypto/sha256"
	"encoding/json"
	"testing"
	"time"
)

// 一次扩容预览，原有 12 组按 slot 号连续分段，新增 4 组。记录完整结果的
// 摘要，跨版本对照时除了 slot 迁移数，还能核对顺序、权重、转移量和评分。
func TestExpansionPlan(t *testing.T) {
	var ids []int
	for id := 1; id <= 16; id++ {
		ids = append(ids, id)
	}
	slots := make([]Slot, 1024)
	for i := range slots {
		slots[i] = Slot{ID: i, From: 1 + i*12/len(slots), Load: Load{
			QPS: float64(i%29 + 1), Bandwidth: float64(128 + 3*i), Memory: float64(400 + i),
		}}
	}
	for _, mode := range []string{Weighted, QPS} {
		t.Run(mode, func(t *testing.T) {
			o := Options{Mode: mode, Limit: 32}
			start := time.Now()
			p, err := Plan(o, ids, slots)
			elapsed := time.Since(start)
			if err != nil || len(p.Moves) != o.Limit || p.AfterPeak > p.BeforePeak || p.AfterScore >= p.BeforeScore {
				t.Fatalf("预览失败 %v，计划 %+v", err, p)
			}
			var seen [1024]bool
			for _, m := range p.Moves {
				if seen[m.ID] || m.From != slots[m.ID].From || m.To == m.From || m.Bandwidth != slots[m.ID].Bandwidth {
					t.Fatalf("计划重复或 slot 来源有误 %+v", m)
				}
				seen[m.ID] = true
			}
			b, err := json.Marshal(p)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("expansion mode=%s elapsed_ns=%d digest=%x", mode, elapsed.Nanoseconds(), sha256.Sum256(b))
		})
	}
}
