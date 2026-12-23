package topom

import (
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	rdb "github.com/realli07kkk/kibikv/pkg/utils/redis"
)

// 每条命令都从源端独有的一份数据开始，先在迁移路由执行，再排空并对照独立内核。
func TestValkeyCommandsWhileMigrating(t *testing.T) {
	for _, engine := range []string{proxy.EngineLegacy, proxy.EngineReactor} {
		t.Run(engine, func(t *testing.T) {
			p, nodes := compatibilityProxy(t, func(c *proxy.Config) {
				c.ProxyEngine = engine
				c.ProxyEngineExperimental = engine == proxy.EngineReactor
			})
			src, dst, ref := nodes[0].c, nodes[1].c, startMigrationRedis(t, migrationServerBinary(t), "--codis-enabled", "yes").c
			cli, e := rdb.NewClientNoAuth(p.Model().ProxyAddr, 5*time.Second)
			if e != nil {
				t.Fatal(e)
			}
			defer cli.Close()
			for _, method := range []int{models.ForwardSync, models.ForwardSemiAsync} {
				for _, tc := range []struct {
					cmd  string
					args []any
				}{
					{"INCREX", []any{"BYINT", 5}},
					{"DELIFEQ", []any{"v"}},
					{"PHSET", []any{"/a", "FIELDS", 1, "f", "new"}},
					{"PHMSET", []any{"/a", "FIELDS", 1, "f", "new"}},
					{"PHDEL", []any{"/a"}},
					{"PHPATHDEL", []any{"/a", "WITHSUBPATHS"}},
					{"PHGET", []any{"/a", "f"}},
					{"PHMGET", []any{"/a", "FIELDS", 1, "f"}},
					{"PHGETALL", []any{"/a"}},
					{"PHPATHCOUNT", nil},
					{"PHPATHEXISTS", []any{"/a"}},
					{"PHPATHSCAN", []any{"0"}},
					{"PHPREFIXES", []any{"/a/more"}},
					{"PHSCAN", []any{"/a", "0"}},
				} {
					t.Run(fmt.Sprintf("%d/%s", method, tc.cmd), func(t *testing.T) {
						key := fmt.Sprintf("migrate:%d:%s", method, tc.cmd)
						id := int(proxy.Hash([]byte(key)) % MaxSlotNum)
						for _, c := range []*rdb.Client{ref, src} {
							switch tc.cmd {
							case "INCREX":
								reviewDo(t, c, "SET", key, "7")
							case "DELIFEQ":
								reviewDo(t, c, "SET", key, "v")
							default:
								reviewDo(t, c, "PHSET", key, "/a", "FIELDS", 1, "f", "v")
							}
						}
						if err := p.FillSlot(&models.Slot{Id: id, BackendAddr: dst.Addr, MigrateFrom: src.Addr, ForwardMethod: method}); err != nil {
							t.Fatal(err)
						}
						args := append([]any{key}, tc.args...)
						want := reviewDo(t, ref, tc.cmd, args...)
						if got := reviewDo(t, cli, tc.cmd, args...); !reflect.DeepEqual(got, want) {
							t.Fatalf("迁移中回复 %v，直连 %v", got, want)
						}
						var n int
						var err error
						if method == models.ForwardSync {
							n, err = src.MigrateSlot(id, dst.Addr)
						} else {
							n, err = src.MigrateSlotAsync(id, dst.Addr, &rdb.MigrateSlotAsyncOption{MaxBulks: 500, MaxBytes: 32 << 20, NumKeys: 2000, Timeout: 3 * time.Second})
						}
						if err != nil || n != 0 {
							t.Fatalf("slot 迁移剩余 %d: %v", n, err)
						}
						if err := p.FillSlot(&models.Slot{Id: id, BackendAddr: dst.Addr, ForwardMethod: method}); err != nil {
							t.Fatal(err)
						}
						if reviewDo(t, src, "EXISTS", key) != int64(0) || !reflect.DeepEqual(reviewDo(t, ref, "DUMP", key), reviewDo(t, dst, "DUMP", key)) {
							t.Fatal("源端残留或目标数据不一致")
						}
					})
				}
			}
		})
	}
}
