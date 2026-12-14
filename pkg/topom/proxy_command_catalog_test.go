package topom

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

func TestValkeyProxyCommandCatalog(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprintf("extensions=%v", enabled), func(t *testing.T) {
			p, _ := compatibilityProxy(t, func(c *proxy.Config) {
				c.RESP3Enabled = true
				c.ClientExtensionsEnabled = enabled
				c.ScriptLoadEnabled = enabled
				c.SameTagWritesEnabled = enabled
				c.SentinelDiscoveryEnabled = enabled
				c.MemoryExtensionsEnabled = enabled
				c.FunctionReadEnabled = enabled
			})
			for _, three := range []bool{false, true} {
				c := dialCompatibility(t, p)
				call := c.do
				if three {
					c.do3("HELLO", "3")
					call = c.do3
				}
				list := call("COMMAND", "LIST")
				names := map[string]bool{}
				top := 0
				for _, item := range list.Array {
					name := string(item.Value)
					if names[name] {
						t.Fatal("duplicate", name)
					}
					if !strings.Contains(name, "|") {
						top++
					}
					names[name] = true
				}
				for key, want := range map[string]bool{"get": true, "slotsmapping": true, "command|info": true, "config": false, "config|set": false, "bgsave": false, "function|load": false, "client|kill": false, "client|list": true, "client|setinfo": enabled, "script|load": enabled, "sentinel|get-primary-addr-by-name": enabled, "memory|doctor": enabled, "msetex": enabled, "acl": false} {
					if names[key] != want {
						t.Errorf("list %s want %v", key, want)
					}
				}
				if count := string(call("COMMAND", "COUNT").Value); count != strconv.Itoa(top) {
					t.Errorf("COUNT=%s LIST=%d", count, top)
				}
				for _, a := range [][]string{{"COMMAND"}, {"COMMAND", "INFO"}} {
					all := call(a...)
					if len(all.Array) != top {
						t.Fatalf("all=%d list=%d", len(all.Array), top)
					}
					for _, row := range all.Array {
						if !names[string(row.Array[0].Value)] {
							t.Fatal("unknown name", row.Array[0])
						}
						for _, sub := range row.Array[9].Array {
							if !names[string(sub.Array[0].Value)] {
								t.Fatal("unexpected subcommand", sub.Array[0])
							}
						}
					}
				}
				rows := call("COMMAND", "INFO", "GET", "config", "CLIENT", "client|kill", "nonexistent", "slotsmapping", "sentinel|get-primary-addr-by-name").Array
				if len(rows) != 7 || len(rows[0].Array) != 10 || len(rows[5].Array) != 10 || (len(rows[6].Array) == 10) != enabled {
					t.Fatal(rows)
				}
				for _, i := range []int{1, 3, 4} {
					if three && rows[i].Type != redis.TypeNull || !three && (!rows[i].IsBulkBytes() || rows[i].Value != nil) {
						t.Fatal(i, rows[i])
					}
				}
				if v := call("COMMAND", "LIST", "FILTERBY", "PATTERN", "slotsmapp*"); len(v.Array) != 1 || string(v.Array[0].Value) != "slotsmapping" {
					t.Fatal(v)
				}
				if v := call("COMMAND", "DOCS"); len(v.Array) != top*2 || three && v.Type != redis.TypeMap {
					t.Fatalf("docs %d expected %d", len(v.Array), top*2)
				}
				docs := call("COMMAND", "DOCS", "CLIENT", "config", "slotsmapping")
				data, e := redis.EncodeToBytes(docs)
				if e != nil || len(docs.Array) != 4 || strings.Contains(string(data), "client|kill") || !strings.Contains(string(data), "client|list") {
					t.Fatal("invalid docs", e)
				}
				if keys := call("COMMAND", "GETKEYS", "MGET", "a", "b"); !slices.Equal([]string{string(keys.Array[0].Value), string(keys.Array[1].Value)}, []string{"a", "b"}) {
					t.Fatal(keys)
				}
				c.send("COMMAND", "GETKEYSANDFLAGS", "MIGRATE", "127.0.0.1", "1", "key", "0", "10")
				recv := c.recv
				if three {
					recv = c.recv3
				}
				if r := recv(); !r.IsError() {
					t.Fatal("unexpected key discovery", r)
				}
			}
		})
	}
}
