package topom

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy"
)

// 两份约 1.3 KiB 的清单，对比跨 slot 路径和同一 slot 原生命令的完整回复。
func TestRevisionDiffValkey(t *testing.T) {
	p, _ := compatibilityProxy(t, func(c *proxy.Config) { c.CrossSlotLCSEnabled = true })
	c := dialCompatibility(t, p)
	a, b := compatibilityKeys(t)
	shadow := "copy:" + a
	var left, right strings.Builder
	for i := range 40 {
		fmt.Fprintf(&left, "part-%03d,warehouse=A,quantity=%03d\n", i, 2*i)
		fmt.Fprintf(&right, "part-%03d,warehouse=B,quantity=%03d\n", i, 3*i)
	}
	c.do("MSET", a, left.String(), b, right.String(), shadow, right.String())
	for _, tc := range []struct {
		name string
		opts []string
	}{
		{"text", nil}, {"length", []string{"LEN"}}, {"index", []string{"IDX", "MINMATCHLEN", "3", "WITHMATCHLEN"}},
	} {
		want := c.do(append([]string{"LCS", a, shadow}, tc.opts...)...)
		args := append([]string{"LCS", a, b}, tc.opts...)
		start := time.Now()
		got := c.do(args...)
		elapsed := time.Since(start)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("跨 slot %s 与同一 slot 结果不一致", tc.name)
		}
		t.Logf("lcs mode=%s bytes=%d,%d elapsed_ns=%d", tc.name, left.Len(), right.Len(), elapsed.Nanoseconds())
	}
}
