package proxy

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
)

func migrationTestRouter(t *testing.T, method int, reply redistest.Handler) (*Router, *Slot, *redistest.Server, *redistest.Server) {
	t.Helper()
	source := redistest.NewServer(t, reply)
	target := redistest.NewServer(t, func([]string) *redistest.Resp { return redistest.Int("1") })
	cfg := newProxyConfig()
	cfg.BackendNumberDatabases = 1
	router := NewRouter(cfg)
	t.Cleanup(router.Close)
	sid := int(Hash([]byte("counter")) % MaxSlotNum)
	if err := router.FillSlot(&models.Slot{
		Id: sid, BackendAddr: target.Addr(), MigrateFrom: source.Addr(), ForwardMethod: method,
	}); err != nil {
		t.Fatal(err)
	}
	router.Start()
	return router, &router.slots[sid], source, target
}

func TestMigrationRetryReleasesOldRoute(t *testing.T) {
	for _, raw := range []bool{false, true} {
		t.Run(map[bool]string{false: "decoded", true: "raw"}[raw], func(t *testing.T) {
			release := make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			defer unblock()
			router, slot, source, target := migrationTestRouter(t, models.ForwardSemiAsync, func([]string) *redistest.Resp {
				<-release
				return redistest.Array(redistest.Int("1"), redistest.Error("the specified key is being migrated"))
			})
			c := newWireSession(t, router, func(cfg *Config) {
				cfg.ProxyRawPassthrough = raw
				cfg.SessionBreakOnFailure = false
			})
			c.send(rawRespCommand("INCR", "counter"))
			waitUntil(t, func() bool { return source.CountCommand("SLOTSMGRT-EXEC-WRAPPER") == 1 })
			done := make(chan error, 1)
			go func() { done <- router.FillSlot(&models.Slot{Id: slot.id, BackendAddr: target.Addr()}) }()
			waitSlotLocked(t, slot)
			unblock()
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(time.Second):
				t.Fatal("源端持续要求重试，旧路由无法释放")
			}
			if got := string(c.readN(1)); got != "-TRYAGAIN slot is locked\r\n" {
				t.Fatalf("切换 slot 回执 %q", got)
			}
			if slot.inflightTotal() != 0 || source.CountCommand("SLOTSMGRT-EXEC-WRAPPER") != 1 || target.CountCommand("INCR") != 0 {
				t.Fatal("切换 slot 期间泄漏请求或重复执行了写入")
			}
			if got := string(c.roundTrip(rawRespCommand("INCR", "counter"))); got != ":1\r\n" || target.CountCommand("INCR") != 1 {
				t.Fatalf("客户端重试未转到新路由 %q", got)
			}
		})
	}
}

func TestMigrationRetryBudget(t *testing.T) {
	var attempts atomic.Int32
	router, slot, _, target := migrationTestRouter(t, models.ForwardSemiAsync, func([]string) *redistest.Resp {
		attempts.Add(1)
		return redistest.Array(redistest.Int("1"), redistest.Error("the specified key is being migrated"))
	})
	r := newRequest()
	r.Multi = redisMultiBulk("INCR", "counter")
	done := make(chan error, 1)
	started := time.Now()
	go func() { done <- router.dispatchByHashKey(r, []byte("counter")) }()
	select {
	case err := <-done:
		if err != errSlotLocked || time.Since(started) < 3*time.Second || attempts.Load() < 2 || slot.inflightTotal() != 0 || target.CountCommand("INCR") != 0 {
			t.Fatalf("重试预算或路由计数异常 err=%v attempts=%d", err, attempts.Load())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("后端持续回围栏时无限重试")
	}
}

func TestMigrationRejectsNegativeTagCount(t *testing.T) {
	router, slot, _, target := migrationTestRouter(t, models.ForwardSync, func([]string) *redistest.Resp {
		return redistest.Int("-1")
	})
	r := newRequest()
	r.Multi = redisMultiBulk("INCR", "counter")
	err := router.dispatchByHashKey(r, []byte("counter"))
	// 本地拒绝的原命令不入队，不能收到后端完成标记。
	r.Batch.Wait()
	if err == nil || r.IsDone() || r.SlotStripe != nil || slot.inflightTotal() != 0 || target.CountCommand("INCR") != 0 {
		t.Fatalf("收到无效迁移计数后仍向目标发出写入 err=%v", err)
	}
}

func TestMigrationRetryPreservesResolvedReply(t *testing.T) {
	for _, status := range []string{"0", "2"} {
		t.Run(status, func(t *testing.T) {
			var attempts atomic.Int32
			router, slot, _, target := migrationTestRouter(t, models.ForwardSemiAsync, func([]string) *redistest.Resp {
				if attempts.Add(1) <= 2 {
					return redistest.Array(redistest.Int("1"), redistest.Error("the specified key is being migrated"))
				}
				return redistest.Array(redistest.Int(status), redistest.Int("8"))
			})
			c := newWireSession(t, router, nil)
			got := string(c.roundTrip(rawRespCommand("INCR", "counter")))
			want, forwarded := ":8\r\n", 0
			if status == "0" {
				want, forwarded = ":1\r\n", 1
			}
			if got != want || attempts.Load() != 3 || target.CountCommand("INCR") != forwarded || slot.inflightTotal() != 0 {
				t.Fatalf("围栏解除后投递错误 reply=%q attempts=%d target=%d", got, attempts.Load(), target.CountCommand("INCR"))
			}
		})
	}
}
