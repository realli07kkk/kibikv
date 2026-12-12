package proxy

import (
	"fmt"
	"net/http"
	"time"

	"github.com/realli07kkk/kibikv/pkg/utils/httpx"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

// 受管理链路保护，短租约只对同一版本、同一进程生效。0 表示暂停。
type AutoCacheLease struct {
	PolicyVersion
	Start string `json:"start_time"`
	Until int64  `json:"until_ms"`
}

func (c *HotKeyCache) broadcastFault() {
	if p := c.auto.Load(); p != nil {
		c.autoBlocked.Store(time.Now().Add(15 * time.Second).UnixMilli())
		p.until.Store(0)
	}
}
func (s *Proxy) grantAutoCache(u AutoCacheLease) error {
	d := s.router
	d.policies.mu.Lock()
	defer d.policies.mu.Unlock()
	h := d.policies.values[AutoCachePolicy]
	p := d.hotKeyCache.auto.Load()
	now := time.Now().UnixMilli()
	if p == nil || h.PolicyVersion != u.PolicyVersion || u.Start != s.model.StartTime || u.Revision == 0 {
		return fmt.Errorf("automatic cache policy or process changed")
	}
	if u.Until != 0 && (u.Until <= now || u.Until > now+20000 || d.hotKeyCache.autoBlocked.Load() > now || !d.hotKeyCacheBroadcast.Enabled()) {
		return fmt.Errorf("automatic cache lease unavailable")
	}
	p.until.Store(u.Until)
	return nil
}

func (s *apiServer) AutoCacheLease(w http.ResponseWriter, req *http.Request) {
	if e := s.verifyXAuth(req); e != nil {
		s.writeError(w, e)
		return
	}
	var u AutoCacheLease
	if e := httpx.DecodeConfigJSON(http.MaxBytesReader(w, req.Body, 2048), &u, "revision", "digest", "start_time", "until_ms"); e != nil {
		s.writeError(w, e)
		return
	}
	if e := s.proxy.grantAutoCache(u); e != nil {
		s.writeError(w, e)
		return
	}
	s.writeJSON(w, "OK")
}
func (c *ApiClient) AutoCacheLease(u AutoCacheLease) error {
	path := c.encodeURL("/api/proxy/auto-cache/lease/%s", c.xauth)
	return rpc.ApiPutJsonWithTimeout(path, u, nil, c.timeout)
}
