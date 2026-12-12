package proxy

import (
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/utils/httpx"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

type ReplicaSample struct {
	Group    int    `json:"group"`
	Primary  string `json:"primary"`
	Address  string `json:"address"`
	State    string `json:"state"`
	Identity string `json:"identity,omitempty"`
	Local    bool   `json:"local"`
	Lag      int64  `json:"lag_bytes"`
	Until    int64  `json:"until_ms"`
	Sampled  int64  `json:"sampled_ms"`
}
type ReplicaSamples struct {
	PolicyVersion
	Start string          `json:"start_time"`
	Epoch int64           `json:"epoch"`
	At    int64           `json:"at_ms"`
	Nodes []ReplicaSample `json:"nodes"`
}
type ReplicaView struct {
	Weight   int    `json:"weight_percent"`
	Failures uint64 `json:"failures"`
	ReplicaSample
	Reads uint64 `json:"reads"`
}
type replicaCandidate struct {
	ReplicaSample
	health *replicaHealth
	points [4]replicaPoint
	salt   uint32
}
type replicaSet struct {
	at, until, epoch int64
	topology         uint64
	nodes            map[string]*replicaCandidate
}

func (d *Router) replicaView() []ReplicaView {
	p := d.readPolicy.Load()
	if p == nil {
		return nil
	}
	v := p.samples.Load()
	if v == nil {
		return nil
	}
	now := time.Now().UnixMilli()
	rows := make([]ReplicaView, 0, len(v.nodes))
	for _, a := range slices.Sorted(maps.Keys(v.nodes)) {
		n := v.nodes[a]
		row := ReplicaView{ReplicaSample: n.ReplicaSample, Reads: n.health.reads.Load(), Weight: n.weight(nil), Failures: n.health.failures.Load()}
		if v.topology != d.topoVersion.Load() {
			row.State = "topology"
		} else if now >= v.until || now < v.at-1000 || now >= n.Until && row.State == "ready" {
			row.State = "stale"
		}
		if row.State != "ready" {
			row.Weight = 0
		} else if row.Weight == 0 {
			row.State = "probation"
		}
		rows = append(rows, row)
	}
	return rows
}

func (s *Proxy) applyReplicaSamples(u ReplicaSamples) error {
	d := s.router
	now := time.Now().UnixMilli()
	if u.Start != s.model.StartTime || u.Revision <= 0 || u.At < now-9000 || u.At > now+1000 || len(u.Nodes) > 8192 {
		return fmt.Errorf("stale or invalid replica report")
	}
	d.mu.RLock()
	epoch, topo := d.proxyMaxEpoch, d.topoVersion.Load()
	d.mu.RUnlock()
	d.policies.mu.Lock()
	defer d.policies.mu.Unlock()
	p := d.readPolicy.Load()
	if p == nil || d.policies.values[ReadRoutingPolicy].PolicyVersion != u.PolicyVersion || u.Epoch < epoch {
		return fmt.Errorf("read policy or topology changed")
	}
	old := p.samples.Load()
	if old == nil {
		old = p.previous
	}
	if old != nil && (old.epoch > u.Epoch || old.epoch == u.Epoch && old.at >= u.At) {
		return fmt.Errorf("replica report out of order")
	}
	next := &replicaSet{topology: topo, at: u.At, until: u.At + 10000, epoch: u.Epoch, nodes: make(map[string]*replicaCandidate, len(u.Nodes))}
	for _, v := range u.Nodes {
		if v.Group < 1 || v.Group > models.MaxGroupId || v.Address == "" || v.Primary == "" || v.Primary == v.Address || next.nodes[v.Address] != nil || v.Lag < 0 || v.State == "ready" && (v.Identity == "" || v.Until > v.Sampled+30000 || v.Sampled > u.At+1000 || v.Until <= u.At) {
			return fmt.Errorf("invalid replica sample")
		}
		next.nodes[v.Address] = newReplicaCandidate(v, old, next)
	}
	p.samples.Store(next)
	p.previous = nil
	return nil
}
func (a *apiServer) ReplicaSamples(w http.ResponseWriter, r *http.Request) {
	if e := a.verifyXAuth(r); e != nil {
		a.writeError(w, e)
		return
	}
	var u ReplicaSamples
	b, e := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<20))
	if e != nil || httpx.DecodeStrictJSON(b, &u) != nil {
		a.writeError(w, fmt.Errorf("invalid replica report"))
		return
	}
	if e = a.proxy.applyReplicaSamples(u); e != nil {
		a.writeError(w, e)
		return
	}
	a.writeJSON(w, "OK")
}
func (c *ApiClient) ReplicaSamples(u ReplicaSamples) error {
	return rpc.ApiPutJsonWithTimeout(c.encodeURL("/api/proxy/read-routing/samples/%s", c.xauth), u, nil, c.timeout)
}
