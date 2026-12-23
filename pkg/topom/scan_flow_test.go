package topom

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy"
)

// 一次按订单号取回全部字符串字段，直到游标归零。小数据集同时有其他订单、
// 不同类型、同一 slot 不匹配的键。不要用只取第一页的时间代替完整查询。
func TestOrderScanValkey(t *testing.T) {
	p, nodes := compatibilityProxy(t, func(c *proxy.Config) { c.GlobalScanEnabled = true })
	c := dialCompatibility(t, p)
	prefix := "order:{42}:"
	want := []string{prefix + "customer", prefix + "status", prefix + "total"}
	c.do("MSET", want[0], "A", want[1], "paid", want[2], "39.00", "line:{42}:sku", "a", "order:{43}:status", "open")
	c.do("RPUSH", prefix+"events", "paid")
	cursor := "0"
	pages := 0
	var keys []string
	start := time.Now()
	for {
		v := c.do("SCAN", cursor, "MATCH", prefix+"*", "COUNT", "200", "TYPE", "string")
		if len(v.Array) != 2 || !v.Array[0].IsBulkBytes() || !v.Array[1].IsArray() {
			t.Fatal(v)
		}
		for _, k := range v.Array[1].Array {
			keys = append(keys, string(k.Value))
		}
		cursor = string(v.Array[0].Value)
		pages++
		if cursor == "0" {
			break
		}
		if pages > 128 {
			t.Fatal("游标未结束")
		}
	}
	elapsed := time.Since(start)
	slices.Sort(keys)
	if !slices.Equal(keys, want) {
		t.Fatal("订单字段错误", keys)
	}
	calls := 0
	for _, node := range nodes {
		for line := range strings.Lines(fmt.Sprint(node.do("INFO", "commandstats"))) {
			if val, ok := strings.CutPrefix(line, "cmdstat_slotsscan:calls="); ok {
				n, _, _ := strings.Cut(val, ",")
				count, err := strconv.Atoi(n)
				if err != nil {
					t.Fatal(err)
				}
				calls += count
			}
		}
	}
	t.Logf("order_scan elapsed_ns=%d pages=%d slot_scans=%d", elapsed.Nanoseconds(), pages, calls)
	t.Run("candidateCost", func(t *testing.T) {
		if pages != 1 || calls != 1 {
			t.Errorf("静态标签应只扫描所属 slot，实际 %d 页、%d 次后端查询", pages, calls)
		}
	})
}
