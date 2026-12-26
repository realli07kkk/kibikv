package proxy

import (
	"crypto/tls"
	"net"
	"time"

	"github.com/realli07kkk/kibikv/pkg/utils/log"
)

// 仅约束关闭时等待业务会话和主动发送停服回执的总时间。不能越过 slot 屏障强行释放。
const proxyStopWindow = 10 * time.Second

func (r *clientSessionRegistry) stopping() bool {
	r.RLock()
	defer r.RUnlock()
	return r.drained != nil
}

// 关停与滚动排空都在注册锁下判定。关停不可撤销，滚动排空仍可按原协议撤销或到期。
func (r *clientSessionRegistry) stopAccepting() []net.Conn {
	r.Lock()
	defer r.Unlock()
	if r.drained != nil {
		return nil
	}
	r.drained = make(chan struct{})
	if len(r.sessions) == 0 {
		close(r.drained)
		return nil
	}
	var sockets []net.Conn
	for _, s := range r.sessions {
		// Reactor 持有描述符，必须由事件循环撤销。Legacy 可能还在初始化，
		// 这里只打断底层 I/O，两侧的缓冲仍由各自的 goroutine 归还。
		if s.reactorStopping == nil && s.Conn != nil {
			c := s.Conn.Sock
			if tlsConn, ok := c.(*tls.Conn); ok {
				c = tlsConn.NetConn()
			}
			if c != nil {
				sockets = append(sockets, c)
			}
		}
	}
	return sockets
}

func (s *Proxy) beginShutdown() {
	s.shutdownOnce.Do(func() {
		s.shutdownAt = time.Now()
		if d := s.router; d != nil {
			sockets := d.sessions.registry.stopAccepting()
			d.cancelBackends()
			// 独享阻塞命令也可能占用 FillSlots 所等待的路由引用。
			d.dedicated.shutdown()
			for _, conn := range sockets {
				_ = conn.Close()
			}
		}
		s.stopEvent("admission_closed")
	})
}

func (s *Proxy) stopEvent(phase string) {
	if d := s.router; d != nil {
		remaining := d.remainingWork()
		log.Warnf("proxy shutdown phase=%s elapsed=%s sessions=%d in_flight=%d pending_bytes=%d reply_bytes=%d dedicated=%d waiting=%d blocked=%d", phase, time.Since(s.shutdownAt), d.sessions.registry.count(), remaining.InFlight, remaining.PendingBytes, remaining.ReplyBytes, remaining.Dedicated, remaining.Waiting, remaining.Blocked)
	}
	if s.shutdownStep != nil {
		s.shutdownStep(phase)
	}
}

type RemainingWork struct {
	ReplyBytes   int64 `json:"reply_bytes,omitempty"`
	Blocked      int   `json:"blocked,omitempty"`
	InFlight     int64 `json:"in_flight"`
	PendingBytes int64 `json:"pending_bytes,omitempty"`
	Dedicated    int   `json:"dedicated,omitempty"`
	Waiting      int   `json:"waiting,omitempty"`
}

func (d *Router) remainingWork() RemainingWork {
	var v RemainingWork
	for i := range d.slots {
		v.InFlight += d.slots[i].inflightTotal()
	}
	v.PendingBytes = d.pipeline.live.Load()
	registry := &d.sessions.registry
	registry.RLock()
	for _, session := range registry.sessions {
		v.ReplyBytes += session.pipeline.output.Load()
		if session.blocked.Load() {
			v.Blocked++
		}
	}
	registry.RUnlock()
	p := &d.dedicated
	p.mu.Lock()
	v.Dedicated = len(p.entries)
	for l := range p.entries {
		if l.waiting {
			v.Waiting++
		}
	}
	p.mu.Unlock()
	return v
}

func (s *Proxy) confirmDrained(deadline time.Time) bool {
	d := s.router
	if d == nil {
		return true
	}
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	select {
	case <-d.sessions.registry.drained:
		return time.Now().Before(deadline) && d.remainingWork() == (RemainingWork{})
	case <-timer.C:
		return false
	}
}
