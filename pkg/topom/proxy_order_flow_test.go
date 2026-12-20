package topom

import (
	"bytes"
	"io"
	"net"
	"reflect"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

// 用一笔跨两个分片的订单核对流水线。每种会话只提交一次，连接、初始库存和
// 复制就绪不计入本次请求。耗时用于同一台机器上对照源码，正确性不依赖计时。
func TestOrderFlowValkey(t *testing.T) {
	for _, mode := range []string{"shared", "wait", "tracking"} {
		t.Run(mode, func(t *testing.T) {
			p, nodes := compatibilityProxy(t, func(c *proxy.Config) {
				c.WaitEnabled = mode == "wait"
				c.RESP3Enabled = mode == "tracking"
				c.ClientTrackingEnabled = mode == "tracking"
			})
			var replicas []*migrationRedis
			if mode == "wait" {
				for _, node := range nodes {
					host, port, err := net.SplitHostPort(node.addr)
					if err != nil {
						t.Fatal(err)
					}
					replica := startMigrationRedis(t, migrationServerBinary(t), "--codis-enabled", "yes", "--replicaof", host, port)
					waitMigrationCheck(t, func() bool {
						info, err := replica.c.Info()
						return err == nil && info["master_link_status"] == "up"
					})
					replicas = append(replicas, replica)
				}
			}
			a, b := compatibilityKeys(t)
			c := dialCompatibility(t, p)
			if mode == "tracking" {
				c.do3("HELLO", "3")
				c.do3("CLIENT", "TRACKING", "ON", "NOLOOP")
			}
			c.do("MSET", a+":stock", "8", b+":credit", "120", b+":cart", "sku")
			if v := c.do("MGET", a+":stock", b+":credit"); len(v.Array) != 2 || string(v.Array[0].Value) != "8" || string(v.Array[1].Value) != "120" {
				t.Fatal("初始库存或余额异常", v)
			}

			var wire, want bytes.Buffer
			enc := redis.NewEncoder(&wire)
			add := func(reply string, args ...string) {
				t.Helper()
				m := make([]*redis.Resp, len(args))
				for i, arg := range args {
					m[i] = redis.NewBulkBytes([]byte(arg))
				}
				if err := enc.EncodeMultiBulk(m, false); err != nil {
					t.Fatal(err)
				}
				want.WriteString(reply + "\r\n")
			}
			add("$1\r\n8", "GET", a+":stock")
			add(":6", "DECRBY", a+":stock", "2")
			add(":2", "INCRBY", a+":sold", "2")
			add(":80", "DECRBY", b+":credit", "40")
			add(":40", "INCRBY", b+":spent", "40")
			add("+OK", "SET", a+":state", "open")
			add(":2", "HSET", a+":order", "sku", "2", "amount", "40")
			add(":1", "SADD", b+":orders", "42")
			add(":1", "ZADD", a+":recent", "7", "42")
			add(":1", "DEL", b+":cart")
			add(":1", "RPUSH", a+":events", "created")
			add("+OK", "SET", a+":state", "paid")
			add(":2", "RPUSH", a+":events", "paid")
			add(":1", "INCR", b+":purchases")
			add("*3\r\n$4\r\npaid\r\n$2\r\n80\r\n$1\r\n6", "MGET", a+":state", b+":credit", a+":stock")
			if mode == "wait" {
				add(":1", "WAIT", "1", "2500")
			}
			if err := enc.Flush(); err != nil {
				t.Fatal(err)
			}
			got := make([]byte, want.Len())
			if err := c.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			if n, err := c.Write(wire.Bytes()); err != nil || n != wire.Len() {
				t.Fatalf("写入 %d 字节，错误 %v", n, err)
			}
			if n, err := io.ReadFull(c, got); err != nil {
				t.Fatalf("回复 %q，错误 %v", got[:n], err)
			}
			elapsed := time.Since(start)
			if !bytes.Equal(got, want.Bytes()) {
				t.Fatalf("回复 %q，预期 %q", got, want.Bytes())
			}
			check := func(pair []*migrationRedis) {
				t.Helper()
				if pair[0].get(a+":stock") != "6" || pair[0].get(a+":state") != "paid" || pair[0].get(a+":sold") != "2" ||
					!reflect.DeepEqual(pair[0].do("LRANGE", a+":events", 0, -1), []any{"created", "paid"}) ||
					!reflect.DeepEqual(pair[0].do("HMGET", a+":order", "sku", "amount"), []any{"2", "40"}) ||
					pair[0].do("ZSCORE", a+":recent", "42") != "7" || pair[1].do("SISMEMBER", b+":orders", "42") != int64(1) ||
					pair[1].get(b+":credit") != "80" || pair[1].get(b+":spent") != "40" ||
					pair[1].get(b+":purchases") != "1" || pair[1].do("EXISTS", b+":cart") != int64(0) {
					t.Fatal("库存、订单、余额或购物车状态不符")
				}
			}
			check(nodes)
			if mode == "wait" {
				check(replicas)
			}
			if mode == "tracking" {
				nodes[1].do("SET", b+":credit", "100")
				c.invalidated(b + ":credit")
			}
			t.Logf("order mode=%s elapsed_ns=%d", mode, elapsed.Nanoseconds())
		})
	}
}
