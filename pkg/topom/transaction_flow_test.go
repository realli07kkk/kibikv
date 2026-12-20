package topom

import (
	"fmt"
	"reflect"
	"strconv"
	"testing"
	"time"

	shakeconfig "github.com/realli07kkk/kibikv/pkg/shake/config"
	"github.com/realli07kkk/kibikv/pkg/shake/entry"
	"github.com/realli07kkk/kibikv/pkg/shake/writer"
)

// 只重放一笔含 20 个明细的同分片订单，计时从交给写端到 EXEC 逐项核对完成。
func TestMigrationTransactionValkey(t *testing.T) {
	prev := shakeconfig.Opt
	t.Cleanup(func() { shakeconfig.Opt = prev })
	for _, mode := range []string{"default", "unlimited"} {
		t.Run(mode, func(t *testing.T) {
			shakeconfig.Opt = shakeconfig.Default()
			if mode == "unlimited" {
				shakeconfig.Opt.Advanced.TargetRedisMaxQPS = 0
			}
			node := startMigrationRedis(t, migrationServerBinary(t), "--codis-enabled", "yes")
			w := writer.NewRedisStandaloneWriter(t.Context(), &writer.RedisWriterOptions{Address: node.addr})
			w.StartWrite(t.Context())
			defer w.Close()
			applied := make(chan struct{})
			txn := &entry.Entry{CmdName: "MULTI", Applied: func() { close(applied) }}
			add := func(args ...string) {
				sub := &entry.Entry{Argv: args}
				sub.Parse()
				txn.Transaction = append(txn.Transaction, sub)
			}
			add("SET", "{order}:state", "creating")
			var want []any
			for i := 1; i <= 20; i++ {
				sku := fmt.Sprintf("sku-%02d", i)
				add("HSET", "{order}:items", sku, strconv.Itoa(i))
				add("INCRBY", "{order}:total", strconv.Itoa(i))
				add("RPUSH", "{order}:list", sku)
				want = append(want, sku)
			}
			add("SET", "{order}:state", "ready")
			start := time.Now()
			w.Write(txn)
			select {
			case <-applied:
			case <-time.After(5 * time.Second):
				t.Fatal("等待事务应答超时")
			}
			elapsed := time.Since(start)
			if node.get("{order}:state") != "ready" || node.get("{order}:total") != "210" ||
				!reflect.DeepEqual(node.do("LRANGE", "{order}:list", 0, -1), want) ||
				node.do("HLEN", "{order}:items") != int64(len(want)) {
				t.Fatal("订单状态、金额或明细顺序错误")
			}
			items, ok := node.do("HMGET", append([]any{"{order}:items"}, want...)...).([]any)
			if !ok || len(items) != len(want) {
				t.Fatal("明细数量不符", items)
			}
			for i, item := range items {
				if item != strconv.Itoa(i+1) {
					t.Fatalf("明细 %d 数量错误 %v", i, item)
				}
			}
			t.Logf("transaction mode=%s commands=%d elapsed_ns=%d", mode, len(txn.Transaction), elapsed.Nanoseconds())
		})
	}
}
