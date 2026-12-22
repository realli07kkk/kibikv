package masterprobe

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/realli07kkk/kibikv/internal/oteltest"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
	"github.com/realli07kkk/kibikv/pkg/telemetry"
	"github.com/realli07kkk/kibikv/pkg/utils/redis"
)

// 虚拟时钟下令两轮同时等待，验证名额按实例共享，整轮截止不会逐地址累加。
func TestProbeSharedBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := New()
		defer p.Close()
		var addresses []string
		for i := range 64 {
			addresses = append(addresses, fmt.Sprint(i))
		}
		var active atomic.Int64
		read := func(ctx context.Context, addr string) string {
			if n := active.Add(1); n > parallelism {
				t.Errorf("并发失控 %d", n)
			}
			defer active.Add(-1)
			<-ctx.Done()
			return "late"
		}
		start := time.Now()
		var wg sync.WaitGroup
		for range 2 {
			wg.Go(func() {
				for _, id := range p.resolve(nil, addresses, read) {
					if id != "" {
						t.Error("接纳了截止后的探测")
					}
				}
			})
		}
		synctest.Wait()
		if active.Load() != parallelism {
			t.Fatalf("实际并发 %d", active.Load())
		}
		wg.Wait()
		n, left := p.timedOut.Load(), p.skipped.Load()
		if took := time.Since(start); took != roundTimeout || n == 0 || left == 0 || n+left != 128 || active.Load() != 0 || len(p.slots) != 0 {
			t.Fatalf("整轮用时 %v 超时 %d 跳过 %d 在途 %d", took, n, left, active.Load())
		}
	})
}

func TestProbeCanceled(t *testing.T) {
	for _, cancelSource := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			source := redis.NewSentinel("test", "")
			defer source.Cancel()
			p := New()
			defer p.Close()
			start := time.Now()
			done := make(chan struct{})
			go func() {
				defer close(done)
				p.resolve(source, []string{"blocked"}, func(ctx context.Context, _ string) string {
					<-ctx.Done()
					return "late"
				})
			}()
			synctest.Wait()
			if cancelSource {
				source.Cancel()
			} else {
				p.Close()
			}
			<-done
			if p.canceled.Load() != 1 || len(p.slots) > 0 || time.Since(start) != 0 {
				t.Fatal("未及时结束探测")
			}
		})
	}
}

func TestProbeTimeoutDoesNotLoseSuccessfulPeers(t *testing.T) {
	p := New()
	defer p.Close()
	release := make(chan struct{})
	defer close(release)
	stalled := redistest.NewServer(t, func(args []string) *redistest.Resp {
		if strings.EqualFold(args[0], "INFO") {
			<-release
			return redistest.Bulk("run_id:late\r\n")
		}
		return redistest.OK()
	})
	ready := redistest.NewServer(t, func(args []string) *redistest.Resp {
		if strings.EqualFold(args[0], "INFO") {
			return redistest.Bulk("run_id:ready\r\n")
		}
		return redistest.OK()
	})
	ids := p.Resolve(nil, redis.RedisAuthIdentity{}, []string{stalled.Addr(), ready.Addr(), stalled.Addr()})
	if ids[ready.Addr()] != "ready" || ids[stalled.Addr()] != "" || stalled.CountCommand("INFO") != 1 ||
		p.timedOut.Load() != 1 || p.ok.Load() != 1 || len(p.slots) != 0 {
		t.Fatalf("超时处理错误，结果 %v 超时 %d 失败 %d", ids, p.timedOut.Load(), p.failed.Load())
	}
}

func TestOTelIdentityProbes(t *testing.T) {
	recv := oteltest.Start(t)
	p := New()
	defer p.Close()
	good := redistest.NewServer(t, func(args []string) *redistest.Resp {
		if strings.EqualFold(args[0], "INFO") {
			return redistest.Bulk("run_id:private-id\r\n")
		}
		return redistest.OK()
	})
	bad := redistest.NewServer(t, func(args []string) *redistest.Resp {
		return redistest.Error("ERR private-err")
	})
	ids := p.Resolve(nil, redis.RedisAuthIdentity{}, []string{good.Addr(), bad.Addr(), good.Addr()})
	if len(ids) != 2 || ids[good.Addr()] != "private-id" || ids[bad.Addr()] != "" || p.failed.Load() != 1 || good.CountCommand("INFO") != 1 {
		t.Fatalf("去重或失败处理错误 %v", ids)
	}
	p.Discard()
	provider, err := telemetry.Open("proxy", "test", p.Collect)
	if err != nil {
		t.Fatal(err)
	}
	provider.Close()
	recv.Close()
	if recv.HistogramCount("kibikv_ha_identity_probe_duration_seconds") != 1 || recv.Sum("kibikv_ha_identity_stale_total") != 1 || recv.Sum("kibikv_ha_identity_addresses_total") != 2 || recv.Contains("private-") || recv.Contains(good.Addr()) {
		t.Fatal("探测指标错误或包含地址、身份信息")
	}
}
