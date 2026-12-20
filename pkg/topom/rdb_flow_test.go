package topom

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	rdbmodel "github.com/hdt3213/rdb/model"
)

// 一份两库库存清单，分隔符混用，同一物料在各库中同名。包括汇总导出，不含文件解析。
func TestInventoryRDBReport(t *testing.T) {
	opts := RDBAnalysisOptions{TopN: 10, MaxDepth: 4, PrefixSeparators: []string{":", "/"}}
	var rows []rdbmodel.RedisObject
	var total int64
	for db := range 2 {
		for tenant := range 6 {
			for item := range 12 {
				name := fmt.Sprintf("inventory:tenant%d/warehouse%d:part:%02d", tenant, item%2, item)
				size := 80 + item*5
				rows = append(rows, rdbAnalysisTopKeyCaseObject{key: name, db: db, size: size, freq: int64(tenant)}.object())
				total += int64(size)
			}
		}
	}
	start := time.Now()
	s, err := newRDBAnalysisSnapshot(opts)
	if err != nil {
		t.Fatal(err)
	}
	for i, row := range rows {
		s.add(row, int64(i+1))
	}
	job := &RDBAnalysisJob{mu: &sync.Mutex{}}
	job.updateSnapshot(s)
	elapsed := time.Since(start)
	if job.TotalSize != total || job.FlameGraph.Value != total || job.DBCount != 2 || len(job.PrefixSummary) != 10 || len(s.profile.prefixes) != 62 || s.truncated {
		t.Fatal(job.TotalSize, job.DBCount, len(s.profile.prefixes), s.truncated)
	}
	b, err := json.Marshal([]any{job.TypeSummary, job.DBSummary, job.TopBigKeys, job.TopHotKeys, job.PrefixSummary, job.FlameGraph, s.profile.prefixes, s.footprint.slots})
	if err != nil {
		t.Fatal(err)
	}
	// 已有路径上的下一条普通记录，不改变排名。计数不参与耗时。
	existing := rdbAnalysisTopKeyCaseObject{key: "inventory:tenant0:warehouse0:part:99", size: 1, freq: -1}.object()
	allocs := testing.AllocsPerRun(1, func() { s.add(existing, 0) })
	t.Logf("inventory rows=%d elapsed_ns=%d allocations=%.0f digest=%x", len(rows), elapsed.Nanoseconds(), allocs, sha256.Sum256(b))
	t.Run("candidateCost", func(t *testing.T) {
		if allocs > 1 {
			t.Errorf("已存在的分组应复用前缀和路径，得到 %.0f 次分配", allocs)
		}
	})
}

func TestRDBPathIndependentLimits(t *testing.T) {
	build := func() *rdbAnalysisSnapshot {
		s, err := newRDBAnalysisSnapshot(RDBAnalysisOptions{TopN: 5, MaxDepth: 4, PrefixSeparators: []string{"::", "/"}})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	add := func(s *rdbAnalysisSnapshot, k string) {
		s.add(rdbAnalysisTopKeyCaseObject{key: k, db: 2, size: 5}.object(), 0)
	}
	s := build()
	add(s, "svc//item/")
	add(s, "svc::::item::42")
	if len(s.prefixStats) != 3 || s.prefixStats["db2:svc::::item::*"].Size != 10 || s.flameRoot.children["db2"].children["svc"].children[""].children["item"].children[""].value != 5 {
		t.Fatal("连续分隔符、空末段或多字节分隔符处理有误")
	}
	s.prefixBytes = rdbAnalysisMaxPrefixBytes
	add(s, "new/a/b/c")
	if !s.truncated || s.flameRoot.children["db2"].children["new"].value != 5 || len(s.prefixStats) != 3 {
		t.Fatal("前缀上限阻断火焰图")
	}
	s = build()
	add(s, "known/part/sku")
	s.flameNodes = rdbAnalysisMaxFlameNodes - 1
	add(s, "known/new/entry")
	add(s, "known/part/sku")
	if !s.truncated || s.prefixStats["db2:known::new::*"].KeyCount != 1 || s.prefixStats["db2:known::part::*"].KeyCount != 2 || s.flameRoot.children["db2"].children["known"].otherSize != 5 {
		t.Fatal("火焰图满时丢失前缀或已有分支")
	}
}
