package proxy

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
	"github.com/realli07kkk/kibikv/pkg/utils/httpx"
	client "github.com/realli07kkk/kibikv/pkg/utils/redis"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

type MemoryCandidate struct {
	CaptureID string `json:"capture_id"`
	ID        string `json:"id"`
	DB        int32  `json:"db"`
	Slot      int    `json:"slot"`
}

type MemoryRequest struct {
	MemoryCandidate
	Group   int    `json:"group"`
	Primary string `json:"primary"`
}

type MemoryResult struct {
	MemoryCandidate
	Group      int    `json:"group"`
	Status     string `json:"status"`
	Bytes      int64  `json:"bytes"`
	AtMS       int64  `json:"at_ms"`
	DeadlineMS int64  `json:"deadline_ms"`
}

// 采集记录只保存指纹。在下一次命中时借用请求，最多复制一份 4 KiB 的键给异步探测。
type memoryWatch struct {
	digest [16]byte
	route  *slotState
	result atomic.Pointer[MemoryResult]
}

func (w *memoryWatch) status(now time.Time) *MemoryResult {
	if w == nil {
		return nil
	}
	v := *w.result.Load()
	if (v.Status == "waiting" || v.Status == "checking") && now.UnixMilli() >= v.DeadlineMS {
		v.Status = "expired"
	}
	return &v
}

func (d *Router) armMemoryCheck(u MemoryRequest, now time.Time) (*MemoryResult, error) {
	d.traffic.checkMu.Lock()
	defer d.traffic.checkMu.Unlock()
	store := d.traffic.active.Load()
	if store == nil || store.run.id != u.CaptureID || store.run.end <= now.UnixMilli() || store.run.topo != d.topoVersion.Load() ||
		u.DB < 0 || u.DB >= d.config.BackendNumberDatabases || u.Slot < 0 || u.Slot >= MaxSlotNum || u.Group <= 0 || len(u.ID) != 32 {
		return nil, fmt.Errorf("invalid candidate, expired capture or changed topology")
	}
	st := d.slots[u.Slot].state.Load()
	if st.locked || st.switched || st.migrateBC != nil || st.backendBC == nil || st.backendID != u.Group || st.backendBC.Addr() != u.Primary {
		return nil, fmt.Errorf("unstable slot")
	}
	w := &memoryWatch{route: st}
	if _, e := hex.Decode(w.digest[:], []byte(u.ID)); e != nil {
		return nil, fmt.Errorf("invalid fingerprint")
	}
	id := trafficKeyID{w.digest, u.DB}
	// 只接受当前仍在本机候选堆内的指纹，不允许提供任意明文键。
	sh := &store.shards[u.Slot%trafficShards]
	sh.mu.Lock()
	found := false
	for _, window := range sh.windows {
		if window == nil || window.epoch <= now.Unix()/trafficPeriod-trafficPeriods {
			continue
		}
		x := window.freq.items[id]
		if x == nil {
			x = window.volume.items[id]
		}
		if x != nil && x.key.Slot == u.Slot {
			found = true
			break
		}
	}
	sh.mu.Unlock()
	if !found {
		return nil, fmt.Errorf("candidate unavailable")
	}
	if prev := store.run.memory.Load().status(now); prev != nil && (prev.Status == "waiting" || prev.Status == "checking") {
		if prev.MemoryCandidate == u.MemoryCandidate {
			return prev, nil
		}
		return nil, fmt.Errorf("another memory check is pending")
	}
	if now.Sub(d.traffic.lastCheck) < 5*time.Second {
		return nil, fmt.Errorf("wait five seconds before checking another key")
	}
	d.traffic.lastCheck = now
	v := &MemoryResult{MemoryCandidate: u.MemoryCandidate, Group: u.Group, Status: "waiting", AtMS: now.UnixMilli(), DeadlineMS: min(store.run.end, now.Add(30*time.Second).UnixMilli())}
	w.result.Store(v)
	store.run.memory.Store(w)
	return w.status(now), nil
}

func (p *trafficProbe) watchMemory(w *memoryWatch, r *Request) {
	v := w.result.Load()
	if v.Status != "waiting" || v.DB != r.Database || p.start.UnixMilli() >= v.DeadlineMS {
		return
	}
	for i := 0; i < p.keys.n; i++ {
		k := p.keys.at(i)
		if len(k) > 4096 || int(Hash(k)%MaxSlotNum) != v.Slot || trafficDigest(p.run.salt, k) != w.digest {
			continue
		}
		claimed := *v
		claimed.Status = "checking"
		if w.result.CompareAndSwap(v, &claimed) {
			p.watch = w
			p.checkKey = bytes.Clone(k)
		}
		return
	}
}

func (p *trafficProbe) completeMemory(r *Request, typ redis.RespType) {
	w := p.watch
	if typ == redis.TypeError {
		w.finish("request_error", 0)
		clear(p.checkKey)
		return
	}
	// 不能把原始帧或 Request 借给异步协程。身份在授权后只读，过期标志例外。
	go p.router.inspectMemory(p.run, w, p.checkKey, r.ACLIdentity)
}

func (w *memoryWatch) finish(status string, n int64) {
	v := *w.result.Load()
	v.Status, v.Bytes, v.AtMS = status, n, time.Now().UnixMilli()
	if v.AtMS >= v.DeadlineMS {
		v.Status, v.Bytes = "expired", 0
	}
	w.result.Store(&v)
}

func (d *Router) inspectMemory(run *trafficRun, w *memoryWatch, key []byte, identity *SessionACLIdentity) {
	defer clear(key)
	v := w.result.Load()
	valid := func() bool {
		store := d.traffic.active.Load()
		if store == nil || store.run != run || run.memory.Load() != w || time.Now().UnixMilli() >= v.DeadlineMS ||
			d.topoVersion.Load() != run.topo || d.slots[v.Slot].state.Load() != w.route || !d.isOnline() {
			return false
		}
		if identity == nil {
			return !d.aclAuthEnabled()
		}
		snap := d.ACLSnapshot()
		return d.aclAuthEnabled() && snap != nil && !identity.Stale.Load() && identity.Revision == snap.Revision &&
			(identity.ForcedDB == nil || *identity.ForcedDB == int(v.DB))
	}
	if !valid() {
		w.finish("stale", 0)
		return
	}
	auth := d.config.BackendAuthIdentity()
	if identity != nil {
		auth = RedisAuthIdentity{Username: identity.Username, Password: string(identity.Password)}
	}
	c, err := client.NewClientWithAuthIdentity(w.route.backendBC.Addr(), auth, 200*time.Millisecond)
	if err != nil {
		w.finish("unavailable", 0)
		return
	}
	defer c.Close()
	if c.Select(int(v.DB)) != nil {
		w.finish("db_unavailable", 0)
		return
	}
	if !valid() {
		w.finish("stale", 0)
		return
	}
	reply, err := c.Do("MEMORY", "USAGE", key, "SAMPLES", 5)
	n, ok := reply.(int64)
	switch {
	case !valid():
		w.finish("stale", 0)
	case err != nil:
		w.finish("unsupported_or_denied", 0)
	case reply == nil:
		w.finish("missing", 0)
	case !ok || n < 0:
		w.finish("unavailable", 0)
	default:
		w.finish("ok", n)
	}
}

func (s *apiServer) CheckMemory(w http.ResponseWriter, r *http.Request) {
	if e := s.verifyXAuth(r); e != nil {
		s.writeError(w, e)
		return
	}
	var u MemoryRequest
	if e := httpx.DecodeConfigJSON(http.MaxBytesReader(w, r.Body, 4096), &u, "capture_id", "id", "slot", "db", "group", "primary"); e != nil {
		s.writeError(w, e)
		return
	}
	v, e := s.proxy.router.armMemoryCheck(u, time.Now())
	if e != nil {
		s.writeError(w, e)
		return
	}
	s.writeJSON(w, v)
}
func (c *ApiClient) CheckMemory(u MemoryRequest) (*MemoryResult, error) {
	v := new(MemoryResult)
	return v, rpc.ApiPutJsonWithTimeout(c.encodeURL("/api/proxy/traffic/memory/%s", c.xauth), u, v, c.timeout)
}
