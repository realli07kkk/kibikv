package topom

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/realli07kkk/kibikv/pkg/audit"
	"github.com/realli07kkk/kibikv/pkg/balance"
	"github.com/realli07kkk/kibikv/pkg/models"
)

type balancePreview struct {
	Evidence   []balanceEvidence `json:"evidence"`
	Ticket     string            `json:"ticket,omitempty"`
	Expires    int64             `json:"expires,omitempty"`
	Plan       *balance.Result   `json:"plan,omitempty"`
	Status     string            `json:"status"`
	At         int64             `json:"at"`
	Topology   string            `json:"topology"`
	Capture    string            `json:"capture,omitempty"`
	Seconds    float64           `json:"seconds,omitempty"`
	Proxies    int               `json:"proxies"`
	Responded  int               `json:"responded"`
	Unassigned float64           `json:"unassigned_bps"`
	HotKeySlot *int              `json:"hot_key_slot,omitempty"`
}

func parseBalance(q url.Values) (balance.Options, error) {
	o := balance.Options{Mode: balance.QPS, Limit: 8, Weights: map[int]int{}}
	for k, values := range q {
		if k == "forward" {
			continue
		}
		if len(values) != 1 {
			return o, fmt.Errorf("duplicate option")
		}
		switch k {
		case "mode":
			o.Mode = values[0]
		case "limit":
			v, e := strconv.Atoi(values[0])
			if e != nil {
				return o, fmt.Errorf("invalid move limit")
			}
			o.Limit = v
		case "weights":
			if values[0] == "" {
				continue
			}
			if len(values[0]) > 4096 {
				return o, fmt.Errorf("too many group weights")
			}
			for _, item := range strings.Split(values[0], ",") {
				a, b, _ := strings.Cut(strings.TrimSpace(item), ":")
				gid, e1 := strconv.Atoi(a)
				w, e2 := strconv.Atoi(b)
				if _, exists := o.Weights[gid]; e1 != nil || e2 != nil || exists {
					return o, fmt.Errorf("expected distinct group:weight pairs")
				}
				o.Weights[gid] = w
			}
		default:
			return o, fmt.Errorf("invalid balance option")
		}
	}
	return o, o.Validate()
}

func usesTraffic(mode string) bool {
	return mode == balance.QPS || mode == balance.Bandwidth || mode == balance.Composite
}
func planTraffic(snap *topoSnapshot, traffic *TrafficView, o balance.Options, now time.Time, data *balanceData) (*balancePreview, error) {
	v := &balancePreview{At: now.Unix(), Topology: topologyDigest(snap), Status: "topology", Proxies: len(snap.proxy)}
	v.Evidence = data.rows
	ids := make([]int, 0, len(snap.group))
	for _, g := range models.SortGroup(snap.group) {
		if len(g.Servers) == 0 {
			continue
		}
		if g.PitrJobID != "" || g.Promoting.State != models.ActionNothing || g.OutOfSync {
			return v, nil
		}
		for _, member := range g.Servers {
			if member.Action.State == models.ActionSyncing || member.Action.State == models.ActionPending {
				return v, nil
			}
		}
		ids = append(ids, g.Id)
	}
	if len(ids) < 2 || len(snap.slots) != MaxSlotNum {
		return v, nil
	}
	for _, p := range snap.proxy {
		if p.ReinitRequired {
			return v, nil
		}
	}
	for i, m := range snap.slots {
		if m == nil || m.Id != i || m.Action.State != models.ActionNothing || m.Action.Blocked != "" || m.GroupId == 0 {
			return v, nil
		}
	}
	if !data.complete && (o.Mode == balance.Capacity || o.Mode == balance.Composite) {
		v.Status = "sizes_required"
		return v, nil
	}
	if usesTraffic(o.Mode) {
		v.Status = "incomplete"
		if traffic == nil {
			return v, nil
		}
		v.Responded = traffic.Responded
		v.Capture = traffic.CaptureID
		v.Seconds = float64(traffic.EndMS-traffic.StartMS) / 1000
		if !traffic.Comparable || v.Proxies == 0 || traffic.Active != v.Proxies || traffic.Responded != v.Proxies || traffic.TopologyChanged || traffic.Topology != v.Topology || len(traffic.Slots) != MaxSlotNum || v.Capture == "" || traffic.SampleEvery < 1 || traffic.EndMS < now.UnixMilli()-5000 || traffic.EndMS > now.UnixMilli()+3000 {
			return v, nil
		}
		if v.Seconds < 10 {
			v.Status = "warming"
			return v, nil
		}
		for _, p := range traffic.Proxies {
			if p.EndMS-p.StartMS < 10000 {
				v.Status = "warming"
				return v, nil
			}
		}
		v.Unassigned = (float64(traffic.Totals.UnassignedInput) + float64(traffic.Totals.UnassignedOutput)) / v.Seconds
	}
	slots := make([]balance.Slot, 0, MaxSlotNum)
	var total float64
	for i, m := range snap.slots {
		x := balance.Slot{ID: i, From: m.GroupId, Load: balance.Load{Slots: 1}}
		if data.complete {
			x.Memory = data.bytes[i]
		}
		if usesTraffic(o.Mode) {
			row := traffic.Slots[i]
			if row.ID != i || row.Unstable || row.Group != m.GroupId {
				return v, nil
			}
			x.QPS = (float64(row.Reads) + float64(row.Writes)) / v.Seconds
			x.Bandwidth = (float64(row.Input) + float64(row.Output)) / v.Seconds
		}
		switch o.Mode {
		case balance.QPS:
			total += x.QPS
		case balance.Bandwidth:
			total += x.Bandwidth
		default:
			total++
		}
		slots = append(slots, x)
	}
	if total == 0 {
		v.Status = "empty"
		return v, nil
	}
	var limits map[int]balance.CapacityLimit
	if data.complete {
		limits = data.limits
	}
	p, e := balance.PlanWithCapacity(o, ids, slots, limits)
	if e != nil {
		return nil, e
	}
	if traffic != nil && p.DominantSlot != nil {
		id := *p.DominantSlot
		for _, k := range traffic.Keys {
			if k.Slot != id || k.Visits() < 10 {
				continue
			}
			// 热键榜是抽样候选，仅用于建议。slot 的总量直接使用全量键访问计数。
			key, total := float64(k.Visits()), float64(traffic.Slots[id].Visits())
			if o.Mode == balance.Bandwidth {
				key, total = float64(k.Bytes()), float64(traffic.Slots[id].Bytes())
			}
			if key*float64(traffic.SampleEvery) >= total/2 {
				v.HotKeySlot = &id
				break
			}
		}
	}
	v.Status = "ready"
	v.Plan = p
	return v, nil
}

func (s *Topom) previewBalance(o balance.Options, user string) (*balancePreview, error) {
	if !s.balanceMu.TryLock() {
		return nil, fmt.Errorf("balance calculation in progress")
	}
	defer s.balanceMu.Unlock()
	v, err := s.recomputeBalance(o)
	if err == nil && v.Plan != nil && v.Plan.HasCapacity && len(v.Plan.Moves) > 0 {
		s.issueBalanceTicket(v, user)
	}
	return v, err
}

func (s *Topom) recomputeBalance(o balance.Options) (*balancePreview, error) {
	snap, e := s.readTopoSnapshot()
	if e != nil {
		return nil, e
	}
	var traffic *TrafficView
	if usesTraffic(o.Mode) {
		traffic, e = s.trafficReport(nil, 60, false)
		if e != nil {
			return nil, e
		}
	}
	now := time.Now()
	v, e := planTraffic(snap, traffic, o, now, s.balanceSizes(snap, now))
	if e != nil {
		return nil, e
	}
	if current, e := s.readTopoSnapshot(); e != nil || topologyDigest(current) != v.Topology || s.pendingSlotCount.Load() != 0 {
		v.Status = "topology"
		v.Plan = nil
	}
	return v, nil
}
func (a *apiServer) BalancePreview(w http.ResponseWriter, r *http.Request) {
	if e := a.verifyXAuth(r); e != nil {
		a.writeError(w, e)
		return
	}
	o, e := parseBalance(r.URL.Query())
	if e != nil {
		a.writeError(w, e)
		return
	}
	v, e := a.topom.previewBalance(o, audit.Actor(r))
	if e != nil {
		a.writeError(w, e)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	a.writeJSON(w, v)
}
