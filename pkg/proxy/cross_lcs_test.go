package proxy

import (
	"bytes"
	"strconv"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
)

func TestLCSReadsBothPrimaries(t *testing.T) {
	ready := make(chan struct{})
	first := redistest.NewServer(t, func(a []string) *redis.Resp {
		if a[0] != "GETRANGE" {
			return redistest.OK()
		}
		select {
		case <-ready:
			return redistest.Bulk("aXb")
		case <-time.After(time.Second):
			return redistest.Error("ERR second GETRANGE missing")
		}
	})
	last := redistest.NewServer(t, func(a []string) *redis.Resp {
		if a[0] != "GETRANGE" {
			return redistest.OK()
		}
		close(ready)
		return redistest.Bulk("aYb")
	})
	c := newProxyConfig()
	c.CrossSlotLCSEnabled = true
	d := newAggRouter(t, c, []string{first.Addr(), last.Addr()})
	keys := aggKeys(2, 1)
	got := streamCall(t, &Session{config: c}, d, "LCS", keys[0][0], keys[1][0])
	if !got.IsBulkBytes() || string(got.Value) != "ab" || first.CountCommand("GETRANGE") != 1 ||
		last.CountCommand("GETRANGE") != 1 || d.dedicated.active.Load() != 0 || d.crossActive.Load() != 0 {
		t.Fatalf("两个主库未同时收到请求，结果错误或配额未归还 %q", got.Value)
	}
}

// 与逐格递推对照每个前缀，覆盖跨 64 位进位、借位、并列解和二进制字节。
func TestLCSRowsMatchPrefixes(t *testing.T) {
	x := crossQuery{d: &Router{config: newProxyConfig()}, r: &Request{}, deadline: time.Now().Add(time.Second)}
	for _, n := range []int{1, 2, 63, 64, 65, 127, 128, 129, 257} {
		a := append(bytes.Repeat([]byte("abcb\x00dab\xff"), 15), bytes.Repeat([]byte{'z'}, 66)...)
		b := bytes.Repeat([]byte("bdcaba\xff\x00z"), 29)[:n]
		table, size, fail := x.lcsRows(a, b, false)
		if fail != nil {
			t.Fatal(fail)
		}
		w := (n + 63) / 64
		prev, row := make([]int, n+1), make([]int, n+1)
		for i, ca := range a {
			for j, cb := range b {
				row[j+1] = max(prev[j+1], row[j])
				if ca == cb {
					row[j+1] = prev[j] + 1
				}
				if got := int(table[i*w+j/64] >> (j % 64) & 1); got != row[j+1]-row[j] {
					t.Fatalf("宽度 %d 行 %d 列 %d 错误", n, i, j)
				}
			}
			prev, row = row, prev
		}
		rolling, length, fail := x.lcsRows(a, b, true)
		if fail != nil || len(rolling) != w || length != prev[n] || size != prev[n] {
			t.Fatal(n, size, length, prev[n], fail)
		}
	}
}

func TestLCSWorkBudgetAndTies(t *testing.T) {
	x := crossQuery{d: &Router{config: newProxyConfig()}, r: &Request{}, deadline: time.Now().Add(time.Second)}
	a := bytes.Repeat([]byte{'a'}, 65)
	b := bytes.Repeat([]byte{'b'}, 65)
	budget := 4 * (len(a) + 1) * (len(b) + 1)
	x.remaining = budget - 1
	streamRespErrorContains(t, x.subsequence(a, b, lcsOptions{length: true}), "memory budget")
	x.remaining = budget
	if v := x.subsequence(a, a, lcsOptions{length: true}); !v.IsInt() || string(v.Value) != strconv.Itoa(len(a)) || x.remaining != 0 {
		t.Fatal(v, x.remaining)
	}
	x.remaining = 16 << 20
	if v := x.subsequence(append(a, b...), append(b, a...), lcsOptions{}); !v.IsBulkBytes() || !bytes.Equal(v.Value, b) {
		t.Fatal("同长解的选择变化", v)
	}
	s := make([]byte, 1500)
	streamRespErrorContains(t, x.subsequence(s, s, lcsOptions{}), "work limit")
	x.deadline = time.Now().Add(-time.Second)
	streamRespErrorContains(t, x.subsequence(a, b, lcsOptions{}), "timed out")
}
