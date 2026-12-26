package main

import (
	"context"
	"net/http"
	"time"

	"github.com/realli07kkk/kibikv/pkg/utils/log"
)

func (n *CoreNode) stopping() bool { return n != nil && n.catalog.stopping.Load() }

// 只把发布和撤销排在同一顺序。锁内不做 I/O，也不等待选主或 HTTP 退出。
func (n *CoreNode) enableRouting() {
	n.catalog.publishMu.Lock()
	defer n.catalog.publishMu.Unlock()
	if !n.stopping() {
		n.routing.Store(true)
	}
}

func (n *CoreNode) stopEvent(phase string) {
	log.Warnf("managed Core shutdown phase=%s elapsed=%s", phase, time.Since(n.shutdownAt))
	if n.shutdownStep != nil {
		n.shutdownStep(phase)
	}
}

// 仅供整机关闭。单集群维护仍走原有维护键和交回事务，不能影响其他集群。
func (n *CoreNode) beginShutdown() {
	n.shutdownOnce.Do(func() {
		n.catalog.publishMu.Lock()
		n.shutdownAt = time.Now()
		n.catalog.stopping.Store(true)
		n.routing.Store(false)
		cancel := n.catalog.cancel
		n.catalog.publishMu.Unlock()
		if cancel != nil {
			cancel()
		}
		for _, rt := range n.routes() {
			rt.mu.RLock()
			if rt.election != nil {
				rt.election.cancel()
			}
			if rt.starting != nil {
				rt.starting.BeginShutdown()
			}
			if rt.topom != nil {
				rt.topom.BeginShutdown()
			}
			rt.mu.RUnlock()
		}
		n.stopEvent("admission_closed")
	})
}

func (n *CoreNode) shutdownHTTP(srv *http.Server) error {
	n.beginShutdown()
	// 反复调用共用第一次信号的截止。已有工作失权即撤销，不在这里续租。
	deadline, cancel := context.WithDeadline(context.Background(), n.shutdownAt.Add(10*time.Second))
	defer cancel()
	if err := srv.Shutdown(deadline); err != nil {
		n.stopEvent("http_unconfirmed")
		return err
	}
	n.stopEvent("http_closed")
	return nil
}

func (n *CoreNode) close() { n.closeOnce.Do(n.closeResources) }
