package cluster

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
)

// ProxyResources 沿用 /proxy 的采样值和时间。缺失的运行时数据不能当成零。
type ProxyResources struct {
	Sessions struct {
		Total int64 `json:"total"`
		Alive int64 `json:"alive"`
	} `json:"sessions"`
	Rusage struct {
		Now string  `json:"now"`
		CPU float64 `json:"cpu"`
		Mem int64   `json:"mem"`
	} `json:"rusage"`
	Runtime *struct {
		Goroutines int `json:"num_goroutines"`
	} `json:"runtime,omitempty"`
}

// ProxyView 是 /proxy 中与压测相关的字段白名单，不记录完整配置和策略匹配条件。
type ProxyView struct {
	LocalProcess bool   `json:"-"`
	Version      string `json:"version"`
	Model        struct {
		Address string `json:"proxy_addr"`
		Product string `json:"product_name"`
		Start   string `json:"start_time"`
		PID     int    `json:"pid"`
	} `json:"model"`
	Stats struct {
		ProxyResources
		Online  bool `json:"online"`
		Closed  bool `json:"closed"`
		Backend struct {
			PrimaryOnly bool `json:"primary_only"`
		} `json:"backend"`
		ACL         bool                     `json:"acl_auth_enabled"`
		ACLRevision int64                    `json:"acl_revision"`
		Policies    map[string]PolicyVersion `json:"policies,omitempty"`
		QPS         struct {
			Revision int64  `json:"revision"`
			Limit    int64  `json:"limit"`
			Rejected uint64 `json:"rejected"`
		} `json:"qps_limit"`
		HotKey struct {
			Enabled bool   `json:"enabled"`
			Hits    uint64 `json:"hits"`
			Misses  uint64 `json:"misses"`
		} `json:"hot_key_cache"`
		Mirror struct {
			Enabled  bool   `json:"enabled"`
			Commands uint64 `json:"commands"`
			Dropped  uint64 `json:"dropped"`
			Lost     uint64 `json:"lost"`
		} `json:"mirror"`
	} `json:"stats"`
}

type PolicyVersion struct {
	Revision int64  `json:"revision"`
	Digest   string `json:"digest"`
}

func (c *Control) proxyView(p ProxySpec, topology *Topology) (ProxyView, error) {
	var raw struct {
		ProxyView
		Slots []slotRow `json:"slots"`
	}
	if err := readJSON(c.ProxyHTTP, c.proxyURL(p.ConnectAdminAddr(), "/proxy"), &raw); err != nil {
		return ProxyView{}, err
	}
	if !raw.Stats.Online || raw.Stats.Closed || ConnectAddr(raw.Model.Address) != p.ConnectAddr() ||
		(c.Spec.Product != "" && raw.Model.Product != c.Spec.Product) {
		return ProxyView{}, fmt.Errorf("offline or address/product mismatch")
	}
	if err := topology.checkProxySlots(raw.Slots); err != nil {
		return ProxyView{}, err
	}
	raw.LocalProcess = p.Local() && p.PID > 0 && p.PID == raw.Model.PID
	return raw.ProxyView, nil
}

// Snapshot 在测量窗口外获取。采样前后比较进程、slot 归属和配置版本，
// 只对同一进程、同一版本的累计量求差。
type Snapshot struct {
	Proxies     map[string]ProxyView       `json:"proxies,omitempty"`
	ReadRouting map[string]RoutingCounters `json:"read_routing,omitempty"`
}

type RoutingCounters struct {
	Matched  uint64 `json:"matched"`
	Rejected uint64 `json:"rejected"`
	Primary  uint64 `json:"primary"`
	Replica  uint64 `json:"replica"`
	Local    uint64 `json:"local"`
	Fallback uint64 `json:"fallback"`
	Reduced  uint64 `json:"reduced"`
}

type ProxyDelta struct {
	QPSRejected    uint64           `json:"qps_rejected"`
	CacheHits      uint64           `json:"cache_hits"`
	CacheMisses    uint64           `json:"cache_misses"`
	MirrorCommands uint64           `json:"mirror_commands"`
	MirrorDropped  uint64           `json:"mirror_dropped"`
	MirrorLost     uint64           `json:"mirror_lost"`
	Reads          *RoutingCounters `json:"read_routing,omitempty"`
}

func (c *Control) Snapshot(t *Topology, targets []string) (*Snapshot, error) {
	if t.Source == "dashboard" {
		now, err := c.FetchTopology()
		if err != nil {
			return nil, err
		}
		if now.SlotDigest != t.SlotDigest || !reflect.DeepEqual(now.Groups, t.Groups) {
			return nil, fmt.Errorf("slot ownership, master or replica list changed since preflight")
		}
	}
	s := &Snapshot{Proxies: map[string]ProxyView{}}
	withReads := false
	for _, p := range c.Spec.Proxies {
		addr := p.ConnectAddr()
		if !slices.Contains(targets, addr) || p.ConnectAdminAddr() == "" {
			continue
		}
		view, err := c.proxyView(p, t)
		if err != nil {
			return nil, fmt.Errorf("proxy %s: %w", addr, err)
		}
		s.Proxies[addr] = view
		if view.Stats.Policies["read-routing"].Revision > 0 {
			withReads = true
		}
	}
	if withReads && c.Spec.Dashboard != nil {
		if err := c.readCounters(s); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func (c *Control) readCounters(s *Snapshot) error {
	var data struct {
		Proxies []struct {
			Address string `json:"address"`
			Status  string `json:"status"`
			PolicyVersion
			Counters []struct {
				Matched  uint64          `json:"matched"`
				Rejected uint64          `json:"rejected"`
				Reads    RoutingCounters `json:"reads"`
			} `json:"counters"`
		} `json:"proxies"`
	}
	if err := c.dashboardView("/api/topom/policies/{xauth}/read-routing", &data); err != nil {
		return fmt.Errorf("read-routing: %w", err)
	}
	s.ReadRouting = map[string]RoutingCounters{}
	for _, p := range data.Proxies {
		addr := ConnectAddr(p.Address)
		view, ok := s.Proxies[addr]
		if !ok {
			continue
		}
		if p.Status != "ready" || p.PolicyVersion != view.Stats.Policies["read-routing"] {
			return fmt.Errorf("proxy %s read-routing revision unconfirmed", addr)
		}
		var sum RoutingCounters
		for _, r := range p.Counters {
			sum.Matched += r.Matched
			sum.Rejected += r.Rejected
			sum.Primary += r.Reads.Primary
			sum.Replica += r.Reads.Replica
			sum.Fallback += r.Reads.Fallback
			sum.Local += r.Reads.Local
			sum.Reduced += r.Reads.Reduced
		}
		s.ReadRouting[addr] = sum
	}
	if len(s.ReadRouting) != len(s.Proxies) {
		return fmt.Errorf("read-routing missing proxy counters")
	}
	return nil
}

func (s *Snapshot) Delta(before *Snapshot) (map[string]ProxyDelta, error) {
	if len(before.Proxies) != len(s.Proxies) {
		return nil, fmt.Errorf("proxy set changed")
	}
	deltas := map[string]ProxyDelta{}
	for addr, p := range s.Proxies {
		old, ok := before.Proxies[addr]
		a, b := p.Stats, old.Stats
		if !ok || p.Model != old.Model || p.Version != old.Version || a.Backend != b.Backend || a.ACL != b.ACL || a.ACLRevision != b.ACLRevision ||
			a.QPS.Revision != b.QPS.Revision || a.QPS.Limit != b.QPS.Limit || !maps.Equal(a.Policies, b.Policies) ||
			a.Mirror.Enabled != b.Mirror.Enabled || a.HotKey.Enabled != b.HotKey.Enabled {
			return nil, fmt.Errorf("proxy %s restarted or policy changed", addr)
		}
		reset := false
		diff := func(after, prior uint64) uint64 {
			if after < prior {
				reset = true
				return 0
			}
			return after - prior
		}
		d := ProxyDelta{
			QPSRejected: diff(a.QPS.Rejected, b.QPS.Rejected),
			CacheHits:   diff(a.HotKey.Hits, b.HotKey.Hits), CacheMisses: diff(a.HotKey.Misses, b.HotKey.Misses),
			MirrorCommands: diff(a.Mirror.Commands, b.Mirror.Commands), MirrorDropped: diff(a.Mirror.Dropped, b.Mirror.Dropped), MirrorLost: diff(a.Mirror.Lost, b.Mirror.Lost),
		}
		x, has := s.ReadRouting[addr]
		y, had := before.ReadRouting[addr]
		if has != had {
			return nil, fmt.Errorf("proxy %s read-routing counters unavailable", addr)
		}
		if has {
			d.Reads = &RoutingCounters{
				Matched: diff(x.Matched, y.Matched), Rejected: diff(x.Rejected, y.Rejected), Primary: diff(x.Primary, y.Primary),
				Replica: diff(x.Replica, y.Replica), Local: diff(x.Local, y.Local), Fallback: diff(x.Fallback, y.Fallback), Reduced: diff(x.Reduced, y.Reduced),
			}
		}
		if reset {
			return nil, fmt.Errorf("proxy %s counters reset", addr)
		}
		deltas[addr] = d
	}
	return deltas, nil
}
