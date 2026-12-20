package topom

import (
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy"
)

// 一箱 48 件商品，一次登记、读回、出库。关闭命令聚合，后端必须收到
// 48 个独立写命令，不能通过改用一条原生 MSET 或 DEL 改变执行语义。
func TestShipmentValkey(t *testing.T) {
	for _, mode := range []string{"shared", "wait", "tracking"} {
		t.Run(mode, func(t *testing.T) {
			p, nodes := compatibilityProxy(t, func(c *proxy.Config) {
				c.WaitEnabled = mode == "wait"
				c.RESP3Enabled = mode == "tracking"
				c.ClientTrackingEnabled = mode == "tracking"
				c.ProxyMultiKeyAggregate = false
			})
			node := nodes[0]
			var replica *migrationRedis
			if mode == "wait" {
				host, port, err := net.SplitHostPort(node.addr)
				if err != nil {
					t.Fatal(err)
				}
				replica = startMigrationRedis(t, migrationServerBinary(t), "--codis-enabled", "yes", "--replicaof", host, port)
				waitMigrationCheck(t, func() bool {
					info, err := replica.c.Info()
					return err == nil && info["master_link_status"] == "up"
				})
			}
			key, _ := compatibilityKeys(t)
			c := dialCompatibility(t, p)
			if mode == "tracking" {
				c.do3("HELLO", "3")
				c.do3("CLIENT", "TRACKING", "ON", "NOLOOP")
			}
			c.do("SET", key, "inbound")
			c.do("GET", key)
			write, get, remove := []string{"MSET"}, []string{"MGET"}, []string{"DEL"}
			for i := 1; i <= 48; i++ {
				k := fmt.Sprintf("%s:item:%02d", key, i)
				write = append(write, k, fmt.Sprintf("sku-%02d", i))
				get = append(get, k)
				remove = append(remove, k)
			}
			wait := func() {
				t.Helper()
				if replica != nil && string(c.do("WAIT", "1", "2500").Value) != "1" {
					t.Fatal("副本没有确认")
				}
			}
			start := time.Now()
			if string(c.do(write...).Value) != "OK" {
				t.Fatal("登记失败")
			}
			wait()
			created := time.Since(start)
			start = time.Now()
			items := c.do(get...)
			read := time.Since(start)
			if len(items.Array) != 48 {
				t.Fatal("登记数量不符")
			}
			for i, item := range items.Array {
				if string(item.Value) != write[2*i+2] {
					t.Fatalf("第 %d 件商品不符", i+1)
				}
			}
			if replica != nil {
				var keys []any
				for _, k := range get[1:] {
					keys = append(keys, k)
				}
				values, ok := replica.do("MGET", keys...).([]any)
				if !ok || len(values) != len(keys) {
					t.Fatal("副本记录不全")
				}
				for i, v := range values {
					if v != write[2*i+2] {
						t.Fatalf("副本第 %d 件商品不符", i+1)
					}
				}
			}
			if mode == "tracking" {
				node.do("SET", get[7], "repacked")
				c.invalidated(get[7])
			}
			start = time.Now()
			if string(c.do(remove...).Value) != "48" {
				t.Fatal("出库数量不符")
			}
			wait()
			removed := time.Since(start)
			if node.do("DBSIZE") != int64(1) || replica != nil && replica.do("DBSIZE") != int64(1) {
				t.Fatal("出库残留")
			}
			stats := fmt.Sprint(node.do("INFO", "commandstats"))
			for _, cmd := range []string{"mset", "mget", "del"} {
				if !strings.Contains(stats, "cmdstat_"+cmd+":calls=48,") {
					t.Fatal("后端命令数量有误", cmd, stats)
				}
			}
			t.Logf("shipment mode=%s elapsed_ns=%d create_ns=%d read_ns=%d delete_ns=%d", mode, (created + read + removed).Nanoseconds(), created.Nanoseconds(), read.Nanoseconds(), removed.Nanoseconds())
		})
	}
}
