package redis

import (
	"context"
	"strings"
	"time"
)

// ObserveElection 使用独立的只读订阅，额外频道被拒绝时不影响原来的 +switch-master 流程。
// 每台 Sentinel 单独配对。换连接就丢弃未完成的配对，避免把两次故障算成一次。
func (s *Sentinel) ObserveElection(addr string, observe func(string, time.Duration), failed func()) {
	for !s.IsCanceled() {
		err := s.dispatch(s.Context, addr, 15*time.Minute, func(c *Client) error {
			ctx, cancel := c.context()
			defer cancel()
			sub := c.client.Subscribe(ctx, "+sdown", "-sdown", "+odown", "-odown", "+try-failover", "+elected-leader", "-failover-abort-not-elected", "+switch-master")
			closed := make(chan struct{})
			stop := context.AfterFunc(ctx, func() {
				_ = sub.Close()
				close(closed)
			})
			defer func() {
				if stop() {
					_ = sub.Close()
				} else {
					<-closed
				}
			}()
			pending := make(map[int]sentinelTiming)
			for {
				msg, e := sub.ReceiveMessage(ctx)
				if e != nil {
					if ctx.Err() == context.DeadlineExceeded {
						// 按期轮换订阅，无需等待错误退避。
						return nil
					}
					return e
				}
				s.observeTiming(pending, msg.Channel, msg.Payload, time.Now(), observe)
			}
		})
		if s.IsCanceled() {
			return
		}
		if err == nil {
			continue
		}
		failed()
		select {
		case <-s.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

type sentinelTiming struct{ suspect, election time.Time }

func (s *Sentinel) observeTiming(pending map[int]sentinelTiming, channel, payload string, now time.Time, observe func(string, time.Duration)) {
	first, tail, ok := strings.Cut(payload, " ")
	if !ok {
		return
	}
	name := first
	if channel != "+switch-master" {
		if first != "master" && first != "primary" {
			return
		}
		name, _, _ = strings.Cut(tail, " ")
	}
	id, ok := s.isSameProduct(name)
	if !ok {
		return
	}
	v := pending[id]
	switch channel {
	case "+sdown":
		v.suspect = now
	case "-sdown", "-odown":
		// 计划切换可以在选举过程中解除下线标志，此时仍需等待投票结果。
		v.suspect = time.Time{}
	case "+switch-master":
		delete(pending, id)
		return
	case "+odown":
		if !v.suspect.IsZero() {
			observe("detection", now.Sub(v.suspect))
			v.suspect = time.Time{}
		}
	case "+try-failover":
		v.election = now
	case "+elected-leader", "-failover-abort-not-elected":
		if !v.election.IsZero() {
			stage := "election"
			if channel != "+elected-leader" {
				stage = "not_elected"
			}
			observe(stage, now.Sub(v.election))
			v.election = time.Time{}
		}
	default:
		return
	}
	if v == (sentinelTiming{}) {
		delete(pending, id)
	} else {
		pending[id] = v
	}
}
