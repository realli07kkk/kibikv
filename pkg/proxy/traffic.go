package proxy

import (
	"cmp"
	"container/heap"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/rand/v2"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

const (
	trafficShards         = 16
	trafficTopPerShard    = 32
	trafficActorsPerShard = 32
	trafficPeriod         = 10
	trafficPeriods        = 6
	MaxTrafficKeys        = 256
)

type TrafficPolicy struct {
	SampleEvery int `json:"sample_every"`
	Seconds     int `json:"seconds"`
}

func (p TrafficPolicy) Validate() error {
	if p.SampleEvery == 0 && p.Seconds == 0 {
		return nil
	}
	if p.SampleEvery < 1 || p.SampleEvery > 1000000 || p.Seconds < 10 || p.Seconds > 3600 {
		return fmt.Errorf("sample_every must be in [1,1000000], seconds in [10,3600] or both zero")
	}
	return nil
}

// salt 仅经管理面发到本轮采样节点。响应仅返回该轮标识，任何一端都不保留明文键。
type TrafficCapture struct {
	TrafficPolicy
	Salt string `json:"salt"`
}

func (p TrafficCapture) Validate() error {
	if err := p.TrafficPolicy.Validate(); err != nil {
		return err
	}
	if b, err := hex.DecodeString(p.Salt); p.SampleEvery > 0 && (err != nil || len(b) != 32) {
		return fmt.Errorf("invalid traffic capture salt")
	}
	return nil
}

type TrafficCount struct {
	Reads       uint64 `json:"reads"`
	Writes      uint64 `json:"writes"`
	Input       uint64 `json:"input"`
	Output      uint64 `json:"output"`
	Hits        uint64 `json:"cache_hits"`
	NilReads    uint64 `json:"nil_reads"`
	StringReads uint64 `json:"string_reads"`
	MaxRequest  uint64 `json:"max_request"`
	MaxReply    uint64 `json:"max_reply"`
	Errors      uint64 `json:"errors"`
}

func (c TrafficCount) Visits() uint64 { return c.Reads + c.Writes }
func (c TrafficCount) Bytes() uint64  { return c.Input + c.Output }

func (c *TrafficCount) Add(x TrafficCount) {
	c.Reads += x.Reads
	c.Writes += x.Writes
	c.Input += x.Input
	c.Output += x.Output
	c.Hits += x.Hits
	c.NilReads += x.NilReads
	c.StringReads += x.StringReads
	c.Errors += x.Errors
	c.MaxRequest = max(c.MaxRequest, x.MaxRequest)
	c.MaxReply = max(c.MaxReply, x.MaxReply)
}

type TrafficOwner struct {
	User    string `json:"user"`
	Command string `json:"command"`
	DB      int32  `json:"db"`
}

type TrafficActor struct {
	TrafficOwner
	Requests uint64 `json:"requests"`
	TrafficCount
}

func (a *TrafficActor) Add(x TrafficActor) {
	a.Requests += x.Requests
	a.TrafficCount.Add(x.TrafficCount)
}

type TrafficSlot struct {
	ID       int  `json:"id"`
	Group    int  `json:"group"`
	Unstable bool `json:"unstable,omitempty"`
	TrafficCount
	Latency LatencyHistogram `json:"latency"`
}

func (s *TrafficSlot) Merge(x TrafficSlot) {
	if s.Visits() > 0 && s.Group != x.Group {
		s.Unstable = true
	}
	s.ID = x.ID
	s.Group = x.Group
	s.Unstable = s.Unstable || x.Unstable
	s.TrafficCount.Add(x.TrafficCount)
	s.Latency.Merge(x.Latency)
}

type TrafficKey struct {
	ID   string `json:"id"`
	DB   int32  `json:"db"`
	Slot int    `json:"slot"`
	TrafficCount
	Owner    TrafficOwner `json:"owner"`
	Balance  uint64       `json:"balance"`
	LastSeen int64        `json:"last_seen"`
	MaxUS    int64        `json:"max_us"`
}

// 用多数投票保留主要调用者候选。多方混合时不声称候选占比。
func (k *TrafficKey) Merge(x TrafficKey) {
	k.ID = x.ID
	k.DB = x.DB
	k.Slot = x.Slot
	k.TrafficCount.Add(x.TrafficCount)
	k.LastSeen = max(k.LastSeen, x.LastSeen)
	k.MaxUS = max(k.MaxUS, x.MaxUS)
	switch {
	case k.Owner == x.Owner:
		k.Balance += x.Balance
	case k.Balance >= x.Balance:
		k.Balance -= x.Balance
	default:
		k.Owner = x.Owner
		k.Balance = x.Balance - k.Balance
	}
}

// 分别按次数与字节数维护 Space-Saving 最小堆。用于淘汰的权重包含
// 被替换条目的误差，展示的计数只保留本键实际观察值，绝不转嫁其他键的流量。
type trafficKeyID struct {
	digest [16]byte
	db     int32
}

func trafficDigest(salt [32]byte, key []byte) [16]byte {
	var input [64]byte
	h := sha256.Sum256(key)
	copy(input[:32], salt[:])
	copy(input[32:], h[:])
	digest := sha256.Sum256(input[:])
	return [16]byte(digest[:16])
}

func TrafficFingerprint(salt [32]byte, key []byte) string {
	digest := trafficDigest(salt, key)
	return hex.EncodeToString(digest[:])
}

type trafficEntry struct {
	id     trafficKeyID
	key    TrafficKey
	weight uint64
	index  int
}

type trafficHeap []*trafficEntry

func (h trafficHeap) Len() int           { return len(h) }
func (h trafficHeap) Less(i, j int) bool { return h[i].weight < h[j].weight }
func (h trafficHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i]; h[i].index = i; h[j].index = j }
func (h *trafficHeap) Push(x any)        { e := x.(*trafficEntry); e.index = len(*h); *h = append(*h, e) }
func (h *trafficHeap) Pop() any {
	n := len(*h) - 1
	e := (*h)[n]
	(*h)[n] = nil
	*h = (*h)[:n]
	return e
}

type trafficRank struct {
	items        map[trafficKeyID]*trafficEntry
	order        trafficHeap
	replacements uint64
}

func (h *trafficRank) observe(id trafficKeyID, key TrafficKey, weight uint64) {
	if weight == 0 {
		return
	}
	if h.items == nil {
		h.items = make(map[trafficKeyID]*trafficEntry)
	}
	if e := h.items[id]; e != nil {
		e.weight += weight
		e.key.Merge(key)
		heap.Fix(&h.order, e.index)
		return
	}
	if len(h.items) < trafficTopPerShard {
		e := &trafficEntry{id: id, key: key, weight: weight}
		heap.Push(&h.order, e)
		h.items[id] = e
		return
	}
	e := h.order[0]
	delete(h.items, e.id)
	e.id, e.key, e.weight = id, key, e.weight+weight
	h.items[id] = e
	h.replacements++
	heap.Fix(&h.order, 0)
}

type TrafficPeriod struct {
	Start            int64  `json:"start"`
	Requests         uint64 `json:"requests"`
	UnassignedInput  uint64 `json:"unassigned_input"`
	UnassignedOutput uint64 `json:"unassigned_output"`
	Sampled          uint64 `json:"sampled"`
	Replacements     uint64 `json:"replacements"`
	TrafficCount
}

func (p *TrafficPeriod) Merge(x TrafficPeriod) {
	p.Requests += x.Requests
	p.UnassignedInput += x.UnassignedInput
	p.UnassignedOutput += x.UnassignedOutput
	p.Sampled += x.Sampled
	p.Replacements += x.Replacements
	p.TrafficCount.Add(x.TrafficCount)
}

type trafficWindow struct {
	large        LargeCommands
	epoch        int64
	slots        [MaxSlotNum / trafficShards]TrafficSlot
	clients      map[TrafficOwner]*TrafficActor
	freq, volume trafficRank
	totals       TrafficPeriod
}

type trafficShard struct {
	mu      sync.Mutex
	windows [trafficPeriods]*trafficWindow
}

func (sh *trafficShard) window(epoch int64) *trafficWindow {
	i := epoch % trafficPeriods
	w := sh.windows[i]
	if w != nil && w.epoch > epoch {
		return nil
	}
	if w == nil || w.epoch != epoch {
		w = &trafficWindow{epoch: epoch}
		sh.windows[i] = w
	}
	return w
}

type trafficRun struct {
	memory atomic.Pointer[memoryWatch]
	TrafficPolicy
	salt       [32]byte
	id         string
	start, end int64
	topo       uint64
	expired    atomic.Bool
	dropped    atomic.Uint64
}

type trafficStore struct {
	run    *trafficRun
	shards [trafficShards]trafficShard
}

type trafficRecorder struct {
	checkMu   sync.Mutex
	lastCheck time.Time
	active    atomic.Pointer[trafficStore]
}

func (d *Router) configureTraffic(p TrafficCapture, now time.Time) {
	if p.SampleEvery == 0 {
		d.traffic.active.Store(nil)
		return
	}
	run := &trafficRun{TrafficPolicy: p.TrafficPolicy, start: now.UnixMilli(), end: now.Add(time.Duration(p.Seconds) * time.Second).UnixMilli(), topo: d.topoVersion.Load()}
	_, _ = hex.Decode(run.salt[:], []byte(p.Salt))
	run.id = TrafficFingerprint(run.salt, nil)
	d.traffic.active.Store(&trafficStore{run: run})
}

var trafficProbes = sync.Pool{New: func() any { return new(trafficProbe) }}

type trafficProbe struct {
	watch     *memoryWatch
	checkKey  []byte
	run       *trafficRun
	router    *Router
	start     time.Time
	keys      requestKeys
	input     uint64
	rawSlot   int
	rawDigest [16]byte
	cached    bool
	cacheBits []uint64
	sampled   bool
}

// 在原始帧的所有权交给后端之前读取。请求池不额外保留业务键或回复对象。
func (d *Router) startTraffic(r *Request) {
	store := d.traffic.active.Load()
	if store == nil || r.traffic != nil || store.run.expired.Load() {
		return
	}
	run := store.run
	now := time.Now()
	if now.UnixMilli() >= run.end {
		run.expired.Store(true)
		return
	}
	keys := r.keysForPolicy()
	if keys.n == 0 {
		return
	}
	p := trafficProbes.Get().(*trafficProbe)
	*p = trafficProbe{run: run, router: d, start: now, keys: keys, input: uint64(r.inputSize()), rawSlot: -1,
		sampled: run.SampleEvery == 1 || rand.IntN(run.SampleEvery) == 0}
	if w := run.memory.Load(); w != nil {
		p.watchMemory(w, r)
	}
	if r.rawRequest {
		p.rawSlot = int(Hash(keys.raw) % MaxSlotNum)
		if p.sampled {
			p.rawDigest = trafficDigest(run.salt, keys.raw)
		}
		p.keys.raw = nil
	}
	r.traffic = p
}

func (p *trafficProbe) hit(i int) {
	if p == nil {
		return
	}
	if p.keys.n == 1 {
		p.cached = true
		return
	}
	if p.cacheBits == nil {
		p.cacheBits = make([]uint64, (p.keys.n+63)/64)
	}
	p.cacheBits[i>>6] |= 1 << (i & 63)
}

func (p *trafficProbe) cacheHit(i int) bool {
	return p.cached || len(p.cacheBits) > 0 && p.cacheBits[i>>6]&(1<<(i&63)) != 0
}

func (p *trafficProbe) finish(r *Request, typ redis.RespType, resp *redis.Resp, frame []byte) {
	if p == nil {
		return
	}
	defer func() {
		r.traffic = nil
		*p = trafficProbe{}
		trafficProbes.Put(p)
	}()
	store := p.router.traffic.active.Load()
	if store == nil || store.run != p.run {
		return
	}
	now := time.Now()
	if now.UnixMilli() >= p.run.end {
		p.run.dropped.Add(1)
		return
	}
	if p.watch != nil {
		p.completeMemory(r, typ)
	}
	epoch := now.Unix() / trafficPeriod
	duration := now.Sub(p.start).Microseconds()
	owner := TrafficOwner{User: r.trafficUser(), DB: r.Database, Command: r.OpStr}
	out := uint64(len(frame))
	if frame == nil {
		out = uint64(mirrorRespSize(resp))
	}
	total := TrafficActor{TrafficOwner: owner, Requests: 1}
	singleSlot := -1
	for i := range p.keys.n {
		slot, digest := p.rawSlot, p.rawDigest
		var key []byte
		if slot < 0 {
			key = p.keys.at(i)
			slot = int(Hash(key) % MaxSlotNum)
			if p.sampled {
				digest = trafficDigest(p.run.salt, key)
			}
		}
		var count TrafficCount
		if r.IsReadOnly() {
			count.Reads = 1
		} else {
			count.Writes = 1
		}
		if typ == redis.TypeError || typ == redis.TypeBlobError {
			count.Errors = 1
		}
		if p.keys.n == 1 {
			singleSlot = slot
			count.Input = p.input
			count.Output = out
		} else {
			// 数组头、命令名、脚本等共享参数单列，不能平均分摊。
			count.Input = uint64(mirrorRespSize(redis.NewBulkBytes(key)))
			if r.OpStr == "MSET" {
				count.Input += uint64(mirrorRespSize(r.Multi[2*i+2]))
			}
		}
		if r.OpStr == "GET" || r.OpStr == "MGET" {
			item := resp
			if r.OpStr == "MGET" {
				item = nil
				if resp != nil && resp.IsArray() && i < len(resp.Array) {
					item = resp.Array[i]
					if p.keys.n > 1 {
						count.Output = uint64(mirrorRespSize(item))
					}
				}
			}
			if typ != redis.TypeError && typ != redis.TypeBlobError {
				if p.cacheHit(i) {
					count.Hits = 1
				}
				// RESP3 的 Null 与 RESP2 的 nil bulk 都是空读，零长度 bulk 仍是字符串。
				if item != nil && (item.Type == redis.TypeNull || item.IsBulkBytes() && item.Value == nil) {
					count.NilReads = 1
				} else if item != nil && item.IsBulkBytes() {
					count.StringReads = 1
				} else if typ == redis.TypeBulkBytes && frame != nil {
					if len(frame) == 5 && string(frame) == "$-1\r\n" {
						count.NilReads = 1
					} else {
						count.StringReads = 1
					}
				}
			}
		}
		count.MaxRequest = count.Input
		count.MaxReply = count.Output
		total.TrafficCount.Add(count)
		st := p.router.slots[slot].state.Load()
		sh := &store.shards[slot%trafficShards]
		sh.mu.Lock()
		if w := sh.window(epoch); w != nil {
			sc := &w.slots[slot/trafficShards]
			sc.ID = slot
			sc.Unstable = sc.Unstable || st.locked || st.migrateBC != nil || st.backendBC == nil || sc.Visits() != 0 && sc.Group != st.backendID
			sc.Group = st.backendID
			sc.TrafficCount.Add(count)
			if p.sampled {
				sc.Latency.Observe(duration)
				id := trafficKeyID{digest, r.Database}
				entry := TrafficKey{Slot: slot, DB: r.Database, TrafficCount: count, Owner: owner, Balance: 1, LastSeen: now.Unix(), MaxUS: duration}
				w.freq.observe(id, entry, 1)
				w.volume.observe(id, entry, count.Bytes())
			}
		} else {
			p.run.dropped.Add(1)
		}
		sh.mu.Unlock()
	}
	// 整个请求只计一次，保留无法归属的字节。状态按有界业务维度合并。
	sh := &store.shards[r.Seed16()%trafficShards]
	sh.mu.Lock()
	defer sh.mu.Unlock()
	w := sh.window(epoch)
	if w == nil {
		p.run.dropped.Add(1)
		return
	}
	w.totals.Requests++
	w.totals.UnassignedInput += p.input - min(total.Input, p.input)
	w.totals.UnassignedOutput += out - min(total.Output, out)
	if p.sampled {
		w.totals.Sampled += total.Visits()
		w.large.observe(LargeCommand{TrafficOwner: owner, AtMS: now.UnixMilli(), Keys: p.keys.n, Slot: singleSlot, Input: p.input, Output: out})
	}
	total.MaxRequest, total.MaxReply = p.input, out
	w.totals.TrafficCount.Add(total.TrafficCount)
	total.Input = p.input
	total.Output = out
	if w.clients == nil {
		w.clients = make(map[TrafficOwner]*TrafficActor)
	}
	if w.clients[owner] == nil && len(w.clients) >= trafficActorsPerShard {
		owner = TrafficOwner{User: "(other)", Command: "*", DB: -1}
	}
	if w.clients[owner] == nil {
		w.clients[owner] = &TrafficActor{TrafficOwner: owner}
	}
	w.clients[owner].Add(total)
}

type TrafficSnapshot struct {
	LargeCommands
	Memory *MemoryResult `json:"memory,omitempty"`
	TrafficPolicy
	CaptureID       string          `json:"capture_id,omitempty"`
	Active          bool            `json:"active"`
	StartMS         int64           `json:"start_ms"`
	EndMS           int64           `json:"end_ms"`
	ExpiresMS       int64           `json:"expires_ms"`
	Dropped         uint64          `json:"dropped"`
	TopologyVersion uint64          `json:"topology_version"`
	TopologyChanged bool            `json:"topology_changed"`
	Slots           []TrafficSlot   `json:"slots"`
	Keys            []TrafficKey    `json:"keys"`
	Clients         []TrafficActor  `json:"clients"`
	Series          []TrafficPeriod `json:"series"`
	Totals          TrafficPeriod   `json:"totals"`
}

// 取两个堆中覆盖样本更多的一条，避免同一键重复入账。
func mergeTrafficWindow(w *trafficWindow, slots map[int]*TrafficSlot, keys map[trafficKeyID]*TrafficKey, actors map[TrafficOwner]*TrafficActor, period *TrafficPeriod) {
	period.Merge(w.totals)
	period.Replacements += w.freq.replacements + w.volume.replacements
	for i := range w.slots {
		sc := &w.slots[i]
		if sc.Visits() == 0 {
			continue
		}
		if slots[sc.ID] == nil {
			slots[sc.ID] = new(TrafficSlot)
		}
		slots[sc.ID].Merge(*sc)
	}
	merge := func(id trafficKeyID, e *trafficEntry) {
		if keys[id] == nil {
			keys[id] = new(TrafficKey)
		}
		keys[id].Merge(e.key)
	}
	for id, e := range w.freq.items {
		if alt := w.volume.items[id]; alt != nil && alt.key.Visits() > e.key.Visits() {
			e = alt
		}
		merge(id, e)
	}
	for id, e := range w.volume.items {
		if w.freq.items[id] == nil {
			merge(id, e)
		}
	}
	for owner, x := range w.clients {
		if actors[owner] == nil {
			actors[owner] = &TrafficActor{TrafficOwner: owner}
		}
		actors[owner].Add(*x)
	}
}

// 保留访问、流量、写入和负查询四个维度的候选，不会用候选之和推算 slot 负载。
func TopTrafficKeys(rows []TrafficKey, limit int) []TrafficKey {
	if limit <= 0 {
		return nil
	}
	type identity struct {
		key string
		db  int32
	}
	seen := make(map[identity]bool)
	out := make([]TrafficKey, 0, min(len(rows), limit))
	rank := func(weight func(TrafficKey) uint64, n int) {
		slices.SortFunc(rows, func(a, b TrafficKey) int {
			return cmp.Or(cmp.Compare(weight(b), weight(a)), cmp.Compare(a.ID, b.ID), cmp.Compare(a.DB, b.DB))
		})
		for _, e := range rows {
			if len(out) >= limit || n <= 0 || weight(e) == 0 {
				break
			}
			id := identity{e.ID, e.DB}
			if !seen[id] {
				seen[id] = true
				out = append(out, e)
				n--
			}
		}
	}
	byCount := func(k TrafficKey) uint64 { return k.Visits() }
	rank(byCount, max(1, limit/2))
	rank(func(k TrafficKey) uint64 { return k.Bytes() }, limit/4)
	rank(func(k TrafficKey) uint64 { return k.Writes }, limit/8)
	rank(func(k TrafficKey) uint64 { return k.NilReads }, limit/8)
	rank(byCount, limit)
	return out
}

func (d *Router) trafficSnapshot(now time.Time, seconds int) TrafficSnapshot {
	var v TrafficSnapshot
	store := d.traffic.active.Load()
	if store == nil {
		return v
	}
	run := store.run
	v.TrafficPolicy = run.TrafficPolicy
	v.CaptureID = run.id
	v.Memory = run.memory.Load().status(now)
	v.ExpiresMS = run.end
	v.Active = now.UnixMilli() < run.end
	v.EndMS = min(now.UnixMilli(), run.end)
	v.Dropped = run.dropped.Load()
	v.TopologyVersion = d.topoVersion.Load()
	v.TopologyChanged = v.TopologyVersion != run.topo
	periodCount := max(1, min(trafficPeriods, seconds/trafficPeriod))
	last := v.EndMS / 1000 / trafficPeriod
	first := max(run.start/1000/trafficPeriod, last-int64(periodCount)+1)
	v.StartMS = max(first*trafficPeriod*1000, run.start)
	if first > last {
		return v
	}
	v.Series = make([]TrafficPeriod, last-first+1)
	for i := range v.Series {
		v.Series[i].Start = (first + int64(i)) * trafficPeriod
	}
	slots := make(map[int]*TrafficSlot)
	keys := make(map[trafficKeyID]*TrafficKey)
	actors := make(map[TrafficOwner]*TrafficActor)
	for i := range store.shards {
		sh := &store.shards[i]
		sh.mu.Lock()
		for _, w := range sh.windows {
			if w != nil && w.epoch >= first && w.epoch <= last {
				mergeTrafficWindow(w, slots, keys, actors, &v.Series[w.epoch-first])
				v.MergeLarge(w.large, "")
			}
		}
		sh.mu.Unlock()
	}
	for _, p := range v.Series {
		v.Totals.Merge(p)
	}
	for _, slot := range slots {
		v.Slots = append(v.Slots, *slot)
	}
	slices.SortFunc(v.Slots, func(a, b TrafficSlot) int { return cmp.Compare(a.ID, b.ID) })
	for id, k := range keys {
		k.ID = hex.EncodeToString(id.digest[:])
		v.Keys = append(v.Keys, *k)
	}
	v.Keys = TopTrafficKeys(v.Keys, MaxTrafficKeys)
	for _, actor := range actors {
		v.Clients = append(v.Clients, *actor)
	}
	slices.SortFunc(v.Clients, func(a, b TrafficActor) int { return cmp.Compare(b.Requests, a.Requests) })
	if len(v.Clients) > MaxTrafficKeys {
		v.Clients = v.Clients[:MaxTrafficKeys]
	}
	return v
}

// 只允许读取固定窗口，不在热路径保存任意时间序列。
func TrafficWindow(value string) (int, error) {
	switch value {
	case "10":
		return 10, nil
	case "30":
		return 30, nil
	case "", "60":
		return 60, nil
	default:
		return 0, fmt.Errorf("window must be 10, 30 or 60")
	}
}
