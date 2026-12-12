package topom

import (
	"cmp"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/utils/redis"
)

type trafficControl struct {
	mu       sync.Mutex
	salt     [32]byte
	topology string
	cpu      map[string]trafficCPU
}

type trafficCPU struct {
	at      time.Time
	id      string
	seconds float64
}

type TrafficSource struct {
	Memory          *proxy.MemoryResult `json:"memory,omitempty"`
	Address         string              `json:"address"`
	Status          string              `json:"status"`
	SampleEvery     int                 `json:"sample_every"`
	TopologyVersion uint64              `json:"topology_version"`
	TopologyChanged bool                `json:"topology_changed"`
	StartMS         int64               `json:"start_ms"`
	EndMS           int64               `json:"end_ms"`
	ExpiresMS       int64               `json:"expires_ms"`
	Requests        uint64              `json:"requests"`
	Dropped         uint64              `json:"dropped"`
}

type TrafficNode struct {
	DiagnosticNode
	redis.HotKeys
	Status      string          `json:"status"`
	CollectedMS int64           `json:"collected_ms"`
	StaleMS     int64           `json:"stale_ms"`
	Keys        []BackendHotKey `json:"keys"`
	StatsMS     int64           `json:"stats_ms"`
	CPUCores    *float64        `json:"cpu_cores,omitempty"`
	InputKBPS   string          `json:"input_kbps,omitempty"`
	OutputKBPS  string          `json:"output_kbps,omitempty"`
	UsedBytes   uint64          `json:"used_bytes"`
	MaxBytes    uint64          `json:"max_bytes"`
}

type BackendHotKey struct {
	ID       string `json:"id"`
	DB       int    `json:"db"`
	Slot     int    `json:"slot"`
	QPS      int    `json:"qps"`
	Mismatch bool   `json:"mismatch"`
}

type HotSlot struct {
	ID       int  `json:"id"`
	Group    int  `json:"group"`
	Unstable bool `json:"unstable"`
	proxy.TrafficCount
	P99US   int64  `json:"p99_us"`
	Samples uint64 `json:"samples"`
}

type HotGroup struct {
	Group         int    `json:"group"`
	Slots         int    `json:"slots"`
	ActiveSlots   int    `json:"active_slots"`
	Busiest       int    `json:"busiest"`
	BusiestVisits uint64 `json:"busiest_visits"`
	proxy.TrafficCount
}

type HotKeyView struct {
	SourceToken string `json:"source_token,omitempty"`
	proxy.TrafficKey
	Group      int    `json:"group"`
	Suggestion string `json:"suggestion"`
}

type TrafficView struct {
	proxy.LargeCommands
	AtMS            int64                 `json:"at_ms"`
	StartMS         int64                 `json:"start_ms"`
	EndMS           int64                 `json:"end_ms"`
	Window          int                   `json:"window"`
	Topology        string                `json:"topology"`
	TopologyChanged bool                  `json:"topology_changed"`
	CaptureID       string                `json:"capture_id"`
	SampleEvery     int                   `json:"sample_every"`
	Comparable      bool                  `json:"comparable"`
	Responded       int                   `json:"responded"`
	Active          int                   `json:"active"`
	CollectingNodes int                   `json:"collecting_nodes"`
	Proxies         []TrafficSource       `json:"proxies"`
	Nodes           []TrafficNode         `json:"nodes"`
	Slots           []HotSlot             `json:"slots"`
	Groups          []HotGroup            `json:"groups"`
	Keys            []HotKeyView          `json:"keys"`
	Clients         []proxy.TrafficActor  `json:"clients"`
	Series          []proxy.TrafficPeriod `json:"series"`
	Totals          proxy.TrafficPeriod   `json:"totals"`
}

func topologyDigest(snap *topoSnapshot) string {
	// 排除刷新时间和监控数据。包含主从顺序、迁移状态、成员和槽归属。
	data, _ := json.Marshal(struct {
		Slots   []*models.SlotMapping
		Groups  map[int]*models.Group
		Proxies map[string]*models.Proxy
	}{snap.slots, snap.group, snap.proxy})
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func trafficSuggestion(k proxy.TrafficKey) string {
	switch {
	case k.MaxReply > 64<<10:
		return "large_reply"
	case k.MaxRequest > 64<<10:
		return "large_request"
	case k.Visits() < 3:
		return "observe"
	case k.Errors*2 >= k.Visits():
		return "errors"
	case k.NilReads*2 >= k.Visits():
		return "negative"
	case k.Writes*4 >= k.Visits():
		return "split_writes"
	case k.Hits*2 >= k.Visits():
		return "cached"
	case k.StringReads == k.Visits() && k.MaxReply > 0:
		return "cache_candidate"
	default:
		return "observe"
	}
}

func (s *Topom) readHotKeys(node DiagnosticNode, snap *topoSnapshot, salt [32]byte, budget time.Duration) *TrafficNode {
	v := &TrafficNode{DiagnosticNode: node, Status: "unavailable"}
	defer func() {
		v.CollectedMS = time.Now().UnixMilli()
		v.StaleMS = v.CollectedMS + max(5000, int64(v.WindowSeconds)*2000)
	}()
	c, err := redis.NewClientWithAuthIdentity(node.Address, s.config.BackendAuthIdentity(), max(time.Millisecond, budget/4))
	if err != nil {
		return v
	}
	defer c.Close()
	data, err := c.HotKeys()
	v.HotKeys = data
	v.Rows = nil
	switch {
	case err != nil:
		v.Status = "unsupported_or_denied"
		if data.TopK > 2048 {
			v.Status = "too_many"
		}
	case data.TopK == 0:
		v.Status = "disabled"
	case len(data.Rows) == 0:
		v.Status = "empty"
	default:
		v.Status = "ok"
		for _, x := range data.Rows[:min(len(data.Rows), proxy.MaxTrafficKeys)] {
			id := int(proxy.Hash(x.Key) % models.MaxSlotNum)
			mismatch := id >= len(snap.slots) || snap.slots[id] == nil || snap.slots[id].GroupId != node.Group
			v.Keys = append(v.Keys, BackendHotKey{proxy.TrafficFingerprint(salt, x.Key), x.DB, id, x.QPS, mismatch})
		}
	}
	return v
}

func (s *Topom) trafficNodes(snap *topoSnapshot, v *TrafficView) {
	nodes := diagnosticNodes(snap)
	for addr, node := range nodes {
		if !node.Reads {
			delete(nodes, addr)
		}
	}
	sorted := slices.Sorted(maps.Keys(nodes))
	probes := collectDiagnostic(sorted, func(addr string, budget time.Duration) *TrafficNode {
		return s.readHotKeys(nodes[addr], snap, s.traffic.salt, budget)
	})
	metrics := s.readStatsView()
	next := make(map[string]trafficCPU)
	for _, addr := range sorted {
		n := probes[addr]
		if n == nil {
			n = &TrafficNode{DiagnosticNode: nodes[addr], Status: "timeout"}
		}
		if n.Status == "ok" || n.Status == "empty" {
			v.CollectingNodes++
		}
		if sample := metrics.servers[addr]; sample != nil && sample.Error == nil && !sample.Timeout {
			stats := sample.Stats
			n.StatsMS = sample.UnixTime * 1000
			n.InputKBPS, n.OutputKBPS = stats["instantaneous_input_kbps"], stats["instantaneous_output_kbps"]
			n.UsedBytes, _ = strconv.ParseUint(stats["used_memory"], 10, 64)
			n.MaxBytes, _ = strconv.ParseUint(stats["maxmemory"], 10, 64)
			user, e1 := strconv.ParseFloat(stats["used_cpu_user"], 64)
			sys, e2 := strconv.ParseFloat(stats["used_cpu_sys"], 64)
			if e1 == nil && e2 == nil && !sample.sampled.IsZero() {
				cur := trafficCPU{sample.sampled, stats["run_id"], user + sys}
				prev, ok := s.traffic.cpu[addr]
				if elapsed := cur.at.Sub(prev.at).Seconds(); ok && elapsed > 0 && elapsed <= 120 && cur.id == prev.id && cur.seconds >= prev.seconds {
					cores := (cur.seconds - prev.seconds) / elapsed
					n.CPUCores = &cores
				}
				next[addr] = cur
			}
		}
		v.Nodes = append(v.Nodes, *n)
	}
	s.traffic.cpu = next
}

func mergeTraffic(snap *topoSnapshot, views map[string]*proxy.TrafficSnapshot, window int, expectedID string) *TrafficView {
	v := &TrafficView{AtMS: time.Now().UnixMilli(), Window: window, Topology: topologyDigest(snap), Comparable: len(views) > 0, CaptureID: expectedID}
	slots := make([]proxy.TrafficSlot, models.MaxSlotNum)
	type keyID struct {
		id string
		db int32
	}
	keys := make(map[keyID]*proxy.TrafficKey)
	origins := make(map[keyID]string)
	visits := make(map[keyID]uint64)
	actors := make(map[proxy.TrafficOwner]*proxy.TrafficActor)
	periods := make(map[int64]*proxy.TrafficPeriod)
	var first *proxy.TrafficSnapshot
	for _, token := range slices.Sorted(maps.Keys(views)) {
		r := views[token]
		source := TrafficSource{Address: snap.proxy[token].ProxyAddr, Status: "unavailable"}
		if r == nil {
			v.Comparable = false
			v.Proxies = append(v.Proxies, source)
			continue
		}
		v.Responded++
		source.SampleEvery = r.SampleEvery
		if r.CaptureID == expectedID {
			source.Memory = r.Memory
		}
		source.TopologyVersion, source.TopologyChanged = r.TopologyVersion, r.TopologyChanged
		source.StartMS, source.EndMS, source.ExpiresMS = r.StartMS, r.EndMS, r.ExpiresMS
		source.Requests, source.Dropped = r.Totals.Requests, r.Dropped
		switch {
		case r.SampleEvery == 0:
			source.Status = "off"
		case r.CaptureID != expectedID:
			source.Status = "different_capture"
		case r.Active:
			source.Status = "active"
			v.Active++
		default:
			source.Status = "expired"
		}
		v.Proxies = append(v.Proxies, source)
		if r.SampleEvery == 0 || r.CaptureID != expectedID {
			v.Comparable = false
			continue
		}
		if first == nil {
			first = r
			v.SampleEvery = r.SampleEvery
			v.StartMS = r.StartMS
			v.EndMS = r.EndMS
		}
		if r.TopologyChanged {
			v.TopologyChanged = true
		}
		if r.SampleEvery != v.SampleEvery || r.Dropped != 0 || !r.Active ||
			r.StartMS-first.StartMS > 3000 || first.StartMS-r.StartMS > 3000 ||
			r.EndMS-first.EndMS > 3000 || first.EndMS-r.EndMS > 3000 || r.EndMS > v.AtMS+3000 || r.EndMS < v.AtMS-5000 {
			v.Comparable = false
		}
		v.StartMS = min(v.StartMS, r.StartMS)
		v.EndMS = max(v.EndMS, r.EndMS)
		v.Totals.Merge(r.Totals)
		v.MergeLarge(r.LargeCommands, source.Address)
		for _, row := range r.Slots {
			if row.ID < 0 || row.ID >= len(slots) {
				v.Comparable = false
				continue
			}
			slots[row.ID].Merge(row)
		}
		for _, row := range r.Keys {
			if row.Slot < 0 || row.Slot >= len(slots) {
				v.Comparable = false
				continue
			}
			k := keyID{row.ID, row.DB}
			if r.Active && !r.TopologyChanged && row.Visits() > visits[k] {
				origins[k] = token
				visits[k] = row.Visits()
			}
			if keys[k] == nil {
				keys[k] = new(proxy.TrafficKey)
			}
			keys[k].Merge(row)
		}
		for _, row := range r.Clients {
			if actors[row.TrafficOwner] == nil {
				actors[row.TrafficOwner] = &proxy.TrafficActor{TrafficOwner: row.TrafficOwner}
			}
			actors[row.TrafficOwner].Add(row)
		}
		for _, p := range r.Series {
			if periods[p.Start] == nil {
				periods[p.Start] = &proxy.TrafficPeriod{Start: p.Start}
			}
			periods[p.Start].Merge(p)
		}
	}
	groups := make(map[int]*HotGroup)
	for i, sc := range slots {
		id := 0
		if i < len(snap.slots) && snap.slots[i] != nil {
			id = snap.slots[i].GroupId
			if snap.slots[i].Action.State != "" {
				sc.Unstable = true
			}
		}
		if sc.Visits() > 0 && sc.Group != id {
			sc.Unstable = true
		}
		if sc.Unstable {
			v.TopologyChanged = true
		}
		if groups[id] == nil {
			groups[id] = &HotGroup{Group: id, Busiest: -1}
		}
		g := groups[id]
		g.Slots++
		if sc.Visits() > 0 {
			g.ActiveSlots++
		}
		if sc.Visits() > g.BusiestVisits {
			g.Busiest = i
			g.BusiestVisits = sc.Visits()
		}
		g.Add(sc.TrafficCount)
		v.Slots = append(v.Slots, HotSlot{i, id, sc.Unstable, sc.TrafficCount, sc.Latency.Summary().P99, sc.Latency.Samples})
	}
	for _, id := range slices.Sorted(maps.Keys(groups)) {
		v.Groups = append(v.Groups, *groups[id])
	}
	all := make([]proxy.TrafficKey, 0, len(keys))
	for _, k := range keys {
		all = append(all, *k)
	}
	for _, k := range proxy.TopTrafficKeys(all, proxy.MaxTrafficKeys) {
		v.Keys = append(v.Keys, HotKeyView{SourceToken: origins[keyID{k.ID, k.DB}], TrafficKey: k, Group: v.Slots[k.Slot].Group, Suggestion: trafficSuggestion(k)})
	}
	for _, a := range actors {
		v.Clients = append(v.Clients, *a)
	}
	slices.SortFunc(v.Clients, func(a, b proxy.TrafficActor) int { return cmp.Compare(b.Requests, a.Requests) })
	if len(v.Clients) > proxy.MaxTrafficKeys {
		v.Clients = v.Clients[:proxy.MaxTrafficKeys]
	}
	for _, start := range slices.Sorted(maps.Keys(periods)) {
		v.Series = append(v.Series, *periods[start])
	}
	v.Comparable = v.Comparable && !v.TopologyChanged
	return v
}

func (s *Topom) Traffic(policy *proxy.TrafficPolicy, window int) (*TrafficView, error) {
	return s.trafficReport(policy, window, true)
}

func (s *Topom) trafficReport(policy *proxy.TrafficPolicy, window int, backends bool) (*TrafficView, error) {
	s.traffic.mu.Lock()
	defer s.traffic.mu.Unlock()
	snap, err := s.readTopoSnapshot()
	if err != nil {
		return nil, err
	}
	var capture *proxy.TrafficCapture
	if policy != nil {
		if err := policy.Validate(); err != nil {
			return nil, err
		}
		_, _ = rand.Read(s.traffic.salt[:])
		s.traffic.topology = topologyDigest(snap)
		capture = &proxy.TrafficCapture{TrafficPolicy: *policy, Salt: hex.EncodeToString(s.traffic.salt[:])}
	} else if s.traffic.salt == [32]byte{} {
		_, _ = rand.Read(s.traffic.salt[:])
	}
	id := proxy.TrafficFingerprint(s.traffic.salt, nil)
	readings := collectDiagnostic(slices.Sorted(maps.Keys(snap.proxy)), func(token string, budget time.Duration) *proxy.TrafficSnapshot {
		c := s.newProxyClient(snap.proxy[token])
		c.SetTimeout(budget)
		v, err := c.Traffic(capture, window)
		if err != nil {
			return nil
		}
		return v
	})
	v := mergeTraffic(snap, readings, window, id)
	if policy == nil && backends {
		s.trafficNodes(snap, v)
	}
	if current, err := s.readTopoSnapshot(); err != nil || topologyDigest(current) != v.Topology || s.traffic.topology != "" && s.traffic.topology != v.Topology {
		v.TopologyChanged = true
		v.Comparable = false
	}
	return v, nil
}

func (s *Topom) checkTrafficKey(id string, key []byte) error {
	s.traffic.mu.Lock()
	defer s.traffic.mu.Unlock()
	if s.traffic.salt == [32]byte{} || id != proxy.TrafficFingerprint(s.traffic.salt, key) {
		return fmt.Errorf("key does not match this capture")
	}
	return nil
}
