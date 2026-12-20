package proxy

import (
	"testing"
	"testing/synctest"
	"time"
)

func TestPreviousRequestDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := new(Session)
		s.Ops.Store(2)
		// 用虚拟时钟验证共享时限最后一段不被轮询粒度放大。
		end := time.Now().Add(150 * time.Microsecond)
		if s.waitForPrevious(end) {
			t.Fatal("前序请求尚未结束")
		}
		if !time.Now().Equal(end) {
			t.Fatalf("排空等待偏离截止时间 %s", time.Since(end))
		}
	})
}

func TestPreviousRequestCompletion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := new(Session)
		s.Ops.Store(1)
		if !s.waitForPrevious(time.Now()) || s.flow.wake != nil {
			t.Fatal("首条请求不应等待")
		}
		start := time.Now()
		ready := make(chan bool, 1)
		wait := func() { ready <- s.waitForPrevious(start.Add(time.Second)) }
		s.Ops.Store(3)
		go wait()
		synctest.Wait()
		s.flow.finish()
		synctest.Wait()
		if len(ready) != 0 {
			t.Fatal("不能越过尚未完成的第二条回复")
		}
		s.flow.finish()
		synctest.Wait()
		if !<-ready || !time.Now().Equal(start) {
			t.Fatal("前序完成未立即唤醒")
		}

		// 上一轮通知和一个新命令交错，不应放行，也不应漏掉真正的完成事件。
		s.flow.notify()
		s.Ops.Store(4)
		go wait()
		synctest.Wait()
		if len(ready) != 0 {
			t.Fatal("迟到的通知越过了第三条回复")
		}
		s.flow.finish()
		if !<-ready || !time.Now().Equal(start) {
			t.Fatal("新一轮通知丢失")
		}
	})
}

func TestPreviousRequestCanceled(t *testing.T) {
	for _, reason := range []string{"disconnect", "drain"} {
		t.Run(reason, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				stop := make(chan struct{})
				s := &Session{reactorDone: stop}
				s.Ops.Store(2)
				start := time.Now()
				ready := make(chan bool, 1)
				go func() { ready <- s.waitForPrevious(start.Add(time.Second)) }()
				synctest.Wait()
				if reason == "disconnect" {
					s.markBroken()
				} else {
					close(stop)
				}
				if <-ready || !time.Now().Equal(start) || s.flow.waiting.Load() != 0 {
					t.Fatal("关停必须立即中止排空并清除目标")
				}
				s.flow.finish()
			})
		})
	}
}

func TestSessionRateAndAdmissions(t *testing.T) {
	s := new(Session)
	for _, sec := range []int64{1, 1, 1, 2} {
		s.recordOperationStart(sec * int64(time.Second))
	}
	s.flow.finished.Add(2)
	if m := s.metrics(2, 4); m.QPS != 3 || m.Pending != 2 {
		t.Fatal(m)
	}
	if s.flow.qps(3) != 1 || s.flow.qps(4) != 0 {
		t.Fatal("stale qps")
	}
	var a admissionWindow
	for _, sec := range []int64{11, 12, 12, 16, 22} {
		a.accepted("[::ffff:127.0.0.1]:1", sec)
	}
	a.accepted("10.0.0.1:1", 15)
	if n, r := a.snapshot(22); n != 4 || len(r) != 2 || r[0].IP != "127.0.0.1" || r[0].Count != 3 {
		t.Fatal(n, r)
	}
	if n, r := a.snapshot(33); n != 0 || len(r) != 0 {
		t.Fatal(n, r)
	}
}
