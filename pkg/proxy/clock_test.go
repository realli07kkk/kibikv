// Copyright 2016 CodisLabs. All Rights Reserved.
// Licensed under the MIT (MIT-LICENSE.txt) license.

package proxy

import (
	"runtime"
	"testing"
	"testing/synctest"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
	"github.com/realli07kkk/kibikv/pkg/utils/assert"
)

// TestCoarseClockSafeBeforeStart keeps the "no clock, no surprise" contract:
// before the ticker exists every reader falls back to time.Now().
func TestCoarseClockSafeBeforeStart(t *testing.T) {
	// Start from the "no clock published" state regardless of what earlier
	// tests left behind.
	redis.PublishCoarseClock(nil)
	if redis.CoarseClockRunning() {
		t.Fatal("a coarse clock is still published")
	}
	if d := time.Duration(redis.NowUnixNano() - time.Now().UnixNano()); d > 2*time.Millisecond || d < -2*time.Millisecond {
		t.Fatalf("NowUnixNano() before start is %v away from time.Now()", d)
	}
	if d := redis.NowUnix() - time.Now().Unix(); d > 0 || d < -1 {
		t.Fatalf("NowUnix() before start is %d seconds away from time.Now()", d)
	}
	if d := redis.Now().Sub(time.Now()); d > 2*time.Millisecond || d < -2*time.Millisecond {
		t.Fatalf("Now() before start is %v away from time.Now()", d)
	}
}

// 同一进程的其它测试或宿主机调度暂停可能让发布协程错过多个周期。
// 用可控时间核对每一次发布的精确时刻，真实迟到的 tick 另由 TestCoarseClockLateTick 覆盖。
func TestCoarseClockAdvancesMonotonically(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		time.Sleep(975 * time.Millisecond) // 覆盖跨秒更新
		c := newCoarseClock()
		c.Start()
		defer c.Close()
		synctest.Wait()
		start := time.Now()
		for i := range 50 {
			want := start.Add(time.Duration(i) * time.Millisecond)
			time.Sleep(500 * time.Microsecond)
			synctest.Wait()
			if redis.NowUnixNano() != want.UnixNano() || redis.NowUnix() != want.Unix() {
				t.Fatalf("第 %d 个周期的采样为 %v，期望 %v", i, redis.Now(), want)
			}
			time.Sleep(500 * time.Microsecond)
			synctest.Wait()
		}
	})
}

// TestCoarseClockStopsAndDoesNotLeak is the lifecycle contract: Close stops the
// ticker, waits for it, unpublishes the sample, and leaves no goroutine behind.
func TestCoarseClockStopsAndDoesNotLeak(t *testing.T) {
	base := runtime.NumGoroutine()

	c := newCoarseClock()
	c.Start()
	if !redis.CoarseClockRunning() {
		t.Fatal("clock did not publish a sample on Start")
	}
	// Start is idempotent while the loop runs.
	c.Start()

	time.Sleep(5 * time.Millisecond)
	c.Close()
	if redis.CoarseClockRunning() {
		t.Fatal("clock kept its sample after Close")
	}
	// After Close a reader is back on time.Now(), not on a frozen stamp.
	if d := time.Duration(redis.NowUnixNano() - time.Now().UnixNano()); d > 2*time.Millisecond || d < -2*time.Millisecond {
		t.Fatalf("NowUnixNano() after Close is %v away from time.Now()", d)
	}
	// A second tick must not appear after Close.
	closed := redis.NowUnixNano()
	time.Sleep(10 * time.Millisecond)
	if redis.NowUnixNano() <= closed {
		t.Fatalf("coarse clock kept ticking after Close")
	}
	// Close is idempotent.
	c.Close()

	deadline := time.Now().Add(2 * time.Second)
	for runtime.NumGoroutine() > base {
		if time.Now().After(deadline) {
			t.Fatalf("goroutines: %d before, %d after Start/Close", base, runtime.NumGoroutine())
		}
		time.Sleep(time.Millisecond)
	}
}

// TestProxyLifecycleOwnsCoarseClock proves the clock is started and stopped
// with a real Proxy: it must be running while the proxy is up and stopped once
// Close returns.
func TestProxyLifecycleOwnsCoarseClock(t *testing.T) {
	if redis.CoarseClockRunning() {
		t.Skip("another test left a coarse clock running")
	}
	s, _ := openStartedProxy(t, newProxyConfig())
	assert.Must(t, redis.CoarseClockRunning())

	assert.MustNoError(t, s.Close())
	assert.Must(t, !redis.CoarseClockRunning())
	if d := time.Duration(redis.NowUnixNano() - time.Now().UnixNano()); d > 2*time.Millisecond || d < -2*time.Millisecond {
		t.Fatalf("NowUnixNano() after Proxy.Close() is %v away from time.Now()", d)
	}
}
func TestCoarseClockLateTick(t *testing.T) {
	sample := &redis.CoarseClockSample{}
	redis.PublishCoarseClock(sample)
	defer redis.PublishCoarseClock(nil)
	ticks, stop, done := make(chan time.Time), make(chan struct{}), make(chan struct{})
	go func() { defer close(done); publishTicks(sample, ticks, stop) }()
	before := time.Now()
	ticks <- before.Add(-time.Hour)
	close(stop)
	<-done
	if got := redis.NowUnixNano(); got < before.UnixNano() || got > time.Now().UnixNano() {
		t.Fatal("expired scheduled time was published", got)
	}
}
