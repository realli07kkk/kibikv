package topom

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
)

// 只读已有周期采样。缺少同一复制历史、上游、加载状态或偏移量时均拒绝副本。
func replicaSample(g *models.Group, r *models.GroupServer, stats *statsSnapshot, now time.Time, fresh time.Duration) proxy.ReplicaSample {
	primary := g.Servers[0].Addr
	v := proxy.ReplicaSample{Group: g.Id, Address: r.Addr, Primary: primary, State: "topology"}
	if g.Promoting.State != models.ActionNothing || g.PitrJobID != "" || g.OutOfSync || r.Action.State == models.ActionSyncing || r.Action.State == models.ActionPending {
		return v
	}
	a, b := stats.servers[primary], stats.servers[r.Addr]
	v.State = "unavailable"
	if a == nil || b == nil || a.Error != nil || b.Error != nil || a.Timeout || b.Timeout || a.Stats == nil || b.Stats == nil {
		return v
	}
	v.Sampled = min(a.sampled.UnixMilli(), b.sampled.UnixMilli())
	v.Until = v.Sampled + fresh.Milliseconds()
	if v.Until <= now.UnixMilli() || a.sampled.After(now.Add(time.Second)) || b.sampled.After(now.Add(time.Second)) {
		v.State = "stale"
		return v
	}
	m, n := a.Stats, b.Stats
	switch {
	case (m["role"] != "master" && m["role"] != "primary") || (n["role"] != "slave" && n["role"] != "replica") || n["master_addr"] != primary:
		v.State = "upstream"
	case m["loading"] != "0" || n["loading"] != "0" || n["master_sync_in_progress"] != "0":
		v.State = "sync"
	case n["master_link_status"] != "up":
		v.State = "disconnected"
	case m["run_id"] == "" || n["run_id"] == "" || m["run_id"] == n["run_id"] || m["master_replid"] == "" || m["master_replid"] != n["master_replid"]:
		v.State = "identity"
	default:
		left, e1 := strconv.ParseInt(m["master_repl_offset"], 10, 64)
		right, e2 := strconv.ParseInt(n["slave_repl_offset"], 10, 64)
		if e1 != nil || e2 != nil || right < 0 || left < 0 {
			v.State = "offset"
			return v
		}
		// 先采主、后采从可能造成轻微倒挂。不能将负数当成确定无延迟。
		if right > left {
			v.State = "offset"
			return v
		}
		v.Lag = left - right
		v.State = "ready"
		v.Identity = fmt.Sprintf("%x", sha256.Sum256([]byte(m["run_id"]+"\x00"+n["run_id"]+"\x00"+m["master_replid"])))
	}
	return v
}
func (s *Topom) sendReplicaSamples() {
	snap := s.topo.Load()
	if snap == nil || len(snap.proxy) == 0 || !s.IsOnline() {
		return
	}
	h := snap.policies[proxy.ReadRoutingPolicy]
	if h == nil || h.Revision == 0 {
		return
	}
	var rules []proxy.ReadRoute
	if json.Unmarshal(h.Rules, &rules) != nil || len(rules) == 0 {
		return
	}
	now := time.Now()
	fresh := min(30*time.Second, max(10*time.Second, 3*s.statsRefreshPeriod()))
	stats := s.readStatsView()
	nodes := []proxy.ReplicaSample{}
	dcs := map[string]string{}
	for _, g := range models.SortGroup(snap.group) {
		if len(g.Servers) < 2 {
			continue
		}
		for _, r := range g.Servers[1:] {
			if !r.ReplicaGroup {
				continue
			}
			nodes = append(nodes, replicaSample(g, r, stats, now, fresh))
			dcs[r.Addr] = r.DataCenter
		}
	}
	version := proxy.PolicyVersion{Revision: h.Revision, Digest: h.Digest()}
	tokens := slices.Sorted(maps.Keys(snap.proxy))
	proxyFanout(tokens, 2*time.Second, func(token string, budget time.Duration) bool {
		p := snap.proxy[token]
		if s.closedFlag.Load() || s.topo.Load() != snap || p.ReinitRequired || !slices.ContainsFunc(rules, func(r proxy.ReadRoute) bool {
			return !r.Disabled && r.Route != "primary_only" && (len(r.Targets) == 0 || slices.Contains(r.Targets, token)) && r.StartsAt <= now.Unix() && (r.ExpiresAt == 0 || r.ExpiresAt > now.Unix())
		}) {
			return false
		}
		u := proxy.ReplicaSamples{PolicyVersion: version, At: now.UnixMilli(), Start: p.StartTime, Epoch: s.lockRevision.Load(), Nodes: slices.Clone(nodes)}
		for i, n := range u.Nodes {
			u.Nodes[i].Local = p.DataCenter != "" && p.DataCenter == dcs[n.Address]
		}
		c := s.newProxyClient(p)
		c.SetTimeout(budget)
		return c.ReplicaSamples(u) == nil
	})
}
