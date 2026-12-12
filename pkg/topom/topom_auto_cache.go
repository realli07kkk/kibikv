package topom

import (
	"encoding/json"
	"maps"
	"slices"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy"
)

// 只有全体注册代理都能处理写后失效，才为自动读缓存续租。
// 观察模式独立运行。不依赖页面访问，也不持有拓扑锁等待网络。
func (s *Topom) renewAutoCache() {
	snap := s.topo.Load()
	if snap == nil || s.closedFlag.Load() || len(snap.proxy) == 0 {
		return
	}
	h := snap.policies[proxy.AutoCachePolicy]
	if h == nil || h.Revision == 0 {
		return
	}
	var scopes []proxy.RuleScope
	if json.Unmarshal(h.Rules, &scopes) != nil {
		return
	}
	now := time.Now()
	if !slices.ContainsFunc(scopes, func(q proxy.RuleScope) bool {
		return q.Mode == "enforce" && !q.Disabled && q.StartsAt <= now.Unix() && (q.ExpiresAt == 0 || q.ExpiresAt > now.Unix())
	}) {
		return
	}
	version := proxy.PolicyVersion{Revision: h.Revision, Digest: h.Digest()}
	stats := s.readStatsView()
	deadline := now.Add(12 * time.Second).UnixMilli()
	for token, p := range snap.proxy {
		st := stats.proxies[token]
		if p.ReinitRequired || st == nil || st.Error != nil || st.Timeout || now.Sub(st.sampled) > min(10*time.Second, 3*s.statsCollectTimeout()) || st.Stats == nil {
			deadline = 0
			break
		}
		x := st.Stats
		if !x.Online || x.Closed || x.Policies[proxy.AutoCachePolicy] != version || x.BroadcastDashboard == nil || *x.BroadcastDashboard != s.model.AdminAddr || x.AutoCacheBlockedUntil > now.UnixMilli() || x.AutoCacheProcess != p.StartTime {
			deadline = 0
			break
		}
	}
	tokens := slices.Sorted(maps.Keys(snap.proxy))
	proxyFanout(tokens, 2*time.Second, func(token string, budget time.Duration) bool {
		if s.closedFlag.Load() || s.topo.Load() != snap {
			return false
		}
		node := snap.proxy[token]
		c := s.newProxyClient(node)
		c.SetTimeout(budget)
		return c.AutoCacheLease(proxy.AutoCacheLease{PolicyVersion: version, Start: node.StartTime, Until: deadline}) == nil
	})
}
