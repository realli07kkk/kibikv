// Package masterprobe 只核对地址别名，不判定主库、Sentinel 配置版本或拓扑归属。
package masterprobe

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/realli07kkk/kibikv/pkg/telemetry"
	"github.com/realli07kkk/kibikv/pkg/utils/redis"
	"go.opentelemetry.io/otel/attribute"
)

const (
	parallelism    = 8
	addressTimeout = 100 * time.Millisecond
	roundTimeout   = 500 * time.Millisecond
)

// Prober 按 Router 或 Core 实例共享并发名额，不共享不同轮次的结果。
type Prober struct {
	ctx      context.Context
	cancel   context.CancelFunc
	slots    chan struct{}
	duration telemetry.Durations

	ok, failed, timedOut     atomic.Int64
	skipped, canceled, stale atomic.Int64
}

func New() *Prober {
	ctx, cancel := context.WithCancel(context.Background())
	return &Prober{ctx: ctx, cancel: cancel, slots: make(chan struct{}, parallelism)}
}

func (p *Prober) Close() { p.cancel() }

// Resolve 对同轮的地址去重。拨号、握手、认证和 INFO 共用地址时限，
// 等待并发名额也消耗整轮预算。调用方必须在锁外执行并在提交前重新核对状态。
func (p *Prober) Resolve(source *redis.Sentinel, auth redis.RedisAuthIdentity, addresses []string) map[string]string {
	return p.resolve(source, addresses, func(ctx context.Context, addr string) string {
		c, err := redis.NewClientWithContext(ctx, addr, auth, addressTimeout)
		if err != nil {
			return ""
		}
		defer c.Close()
		info, _ := c.Info()
		return info["run_id"]
	})
}

type lookup func(context.Context, string) string

func (p *Prober) resolve(source *redis.Sentinel, addresses []string, read lookup) map[string]string {
	if len(addresses) == 0 {
		return nil
	}
	start := time.Now()
	ctx, cancel := context.WithTimeout(p.ctx, roundTimeout)
	defer cancel()
	if source != nil {
		stop := context.AfterFunc(source, cancel)
		defer stop()
		if source.IsCanceled() {
			cancel()
		}
	}
	ids := make(map[string]string, len(addresses))
	jobs := make(chan string, len(addresses))
	for _, addr := range addresses {
		if _, ok := ids[addr]; !ok && addr != "" {
			ids[addr] = ""
			jobs <- addr
		}
	}
	close(jobs)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var started atomic.Int64
	for range min(cap(p.slots), len(ids)) {
		wg.Go(func() {
			for addr := range jobs {
				select {
				case <-ctx.Done():
					return
				case p.slots <- struct{}{}:
				}
				if ctx.Err() != nil {
					<-p.slots
					return
				}
				started.Add(1)
				id := p.probe(ctx, read, addr)
				<-p.slots
				if id != "" {
					mu.Lock()
					ids[addr] = id
					mu.Unlock()
				}
			}
		})
	}
	wg.Wait()
	p.skipped.Add(int64(len(ids)) - started.Load())
	p.duration.Observe(time.Since(start))
	return ids
}

func (p *Prober) probe(parent context.Context, read lookup, addr string) string {
	ctx, cancel := context.WithTimeout(parent, addressTimeout)
	defer cancel()
	id := read(ctx, addr)
	// 即使底层读超时先于定时器回调返回，也不能采纳越过时限的身份。
	deadline, _ := ctx.Deadline()
	switch {
	case ctx.Err() == context.Canceled:
		p.canceled.Add(1)
	case !time.Now().Before(deadline):
		p.timedOut.Add(1)
	default:
		if id != "" {
			p.ok.Add(1)
			return id
		}
		p.failed.Add(1)
	}
	return ""
}

// Discard 记录探测后发现监控或拓扑已变的批次。
func (p *Prober) Discard() { p.stale.Add(1) }

func (p *Prober) Collect(m *telemetry.Snapshot) {
	m.Durations("kibikv_ha_identity_probe_duration_seconds", &p.duration)
	m.Counter("kibikv_ha_identity_stale_total", p.stale.Load())
	for result, value := range map[string]*atomic.Int64{
		"ok": &p.ok, "failed": &p.failed, "timeout": &p.timedOut, "skipped": &p.skipped, "canceled": &p.canceled,
	} {
		m.Counter("kibikv_ha_identity_addresses_total", value.Load(), attribute.String("result", result))
	}
}
