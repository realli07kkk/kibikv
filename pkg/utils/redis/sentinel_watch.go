package redis

import (
	"time"

	"github.com/realli07kkk/kibikv/pkg/utils"
)

// WatchMasters 由 Proxy 和 Dashboard 各自登记为后台任务。订阅与查询分开，
// 突发通知合并为一次补查。Cancel 立即中断订阅、查询和退避，返回前收回订阅协程。
func (s *Sentinel) WatchMasters(servers []string, apply func(map[int]string, map[int]int64, *Sentinel) error) {
	defer utils.Recover("sentinel masters watcher")
	trigger := make(chan struct{}, 1)
	done := make(chan struct{})
	notify := func() {
		select {
		case trigger <- struct{}{}:
		default:
		}
	}
	go func() {
		defer close(done)
		defer close(trigger)
		defer utils.Recover("sentinel subscribe watcher")
		for !s.IsCanceled() {
			retryAt := time.Now().Add(10 * time.Second)
			if s.Subscribe(servers, 15*time.Minute, notify) {
				notify()
			} else if !s.wait(time.Until(retryAt)) {
				return
			}
		}
	}()
	defer func() { s.Cancel(); <-done }()
	for range trigger {
		success := 0
		for i := 0; i < 10 && success < 2 && !s.IsCanceled(); i++ {
			masters, epochs, err := s.MastersWithEpoch(servers, 5*time.Second)
			if s.IsCanceled() {
				return
			}
			if err != nil {
				s.errorf(err, "fetch group masters failed")
			} else if err := apply(masters, epochs, s); err != nil {
				s.errorf(err, "publish sentinel masters failed")
			} else {
				success++
			}
			if !s.wait(5 * time.Second) {
				return
			}
		}
	}
}

func (s *Sentinel) wait(d time.Duration) bool {
	select {
	case <-s.Done():
		return false
	case <-time.After(d):
		return true
	}
}
