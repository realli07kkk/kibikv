package topom

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy"
)

func TestProxyDestinationValkey(t *testing.T) {
	for _, raw := range []bool{true, false} {
		t.Run(fmt.Sprintf("raw=%t", raw), func(t *testing.T) {
			const key = "{demo}from"
			const other = "{a}other"
			p, nodes := compatibilityProxy(t, func(cfg *proxy.Config) {
				cfg.ProxyRawPassthrough = raw
				cfg.HotKeyCacheEnabled = true
				cfg.HotKeyCacheKeys = []string{"{demo}dest", "{demo}next", "{demo}batch"}
				cfg.HotKeyCacheTTL.Set(5 * time.Second)
				cfg.SameTagWritesEnabled = true
			})
			c := dialCompatibility(t, p)
			c.do("SET", key, "new")
			dump := string(c.do("DUMP", key).Value)
			c.do("RPUSH", "{demo}list", "3", "1")
			c.do("GEOADD", "{demo}geo", "20", "20", "STORE")
			for _, row := range []struct {
				dest string
				cmd  []string
				tail []string
			}{
				{"{demo}dest", []string{"SORT", "{demo}list", "DESC", "STORE"}, nil},
				{"{demo}next", []string{"GEORADIUS", "{demo}geo", "20", "20", "1", "km", "COUNT", "1", "ANY", "STORE"}, nil},
				{"{demo}next", []string{"GEORADIUSBYMEMBER", "{demo}geo", "STORE", "1", "km", "STOREDIST"}, nil},
				{"{demo}batch", []string{"SLOTSRESTORE", "{demo}first", "0", dump}, []string{"0", dump}},
			} {
				args := func(k string) []string { return append(append(append([]string{}, row.cmd...), k), row.tail...) }
				c.send(args(other)...)
				if v := c.recv(); !v.IsError() || !strings.HasPrefix(string(v.Value), "CROSSSLOT") {
					t.Errorf("%s 跨分片写未拒绝 %s", row.cmd[0], v.Value)
				}
				for i, node := range nodes {
					if v := fmt.Sprint(node.do("EXISTS", other)); v != "0" {
						t.Errorf("分片 %d 意外写入 %s", i, other)
					}
				}
				c.do("SET", row.dest, "old")
				if string(c.do("GET", row.dest).Value) != "old" {
					t.Fatal("预热失败")
				}
				c.do(args(row.dest)...)
				c.send("GET", row.dest)
				v := c.recv()
				if row.cmd[0] == "SLOTSRESTORE" {
					if string(v.Value) != "new" {
						t.Errorf("恢复后仍读到 %q", v.Value)
					}
				} else if !v.IsError() || !strings.HasPrefix(string(v.Value), "WRONGTYPE") {
					t.Errorf("%s 覆盖后未失效 %q", row.cmd[0], v.Value)
				}
			}
			c.do("PFADD", "{demo}hll", "item")
			c.do("PFDEBUG", "ENCODING", "{demo}hll")
			c.do("SET", "{demo}weight:1", "2")
			c.do("SET", "{demo}weight:3", "1")
			sorted := c.do("SORT_RO", "{demo}list", "BY", "{demo}weight:*", "GET", "#")
			if len(sorted.Array) != 2 || string(sorted.Array[0].Value) != "3" {
				t.Fatal(sorted)
			}
			if string(c.do("MSETEX", "2", "{demo}dest", "one", "{demo}next", "two", "XX", "EX", "60").Value) != "1" {
				t.Fatal("MSETEX 失败")
			}
			if string(c.do("MSETEX", "2", "{demo}dest", "three", "{demo}batch", "four", "NX").Value) != "0" {
				t.Fatal("条件写未拒绝")
			}
			if string(c.do("GET", "{demo}dest").Value) != "one" || string(c.do("GET", "{demo}next").Value) != "two" {
				t.Fatal("批量读回失败")
			}
		})
	}
}
