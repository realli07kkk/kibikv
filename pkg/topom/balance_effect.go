package topom

import (
	"net/http"
	"slices"
	"time"

	"github.com/realli07kkk/kibikv/pkg/balance"
	"github.com/realli07kkk/kibikv/pkg/models"
)

// 只保留最近一次确认并写入队列的计算依据。重启、其他动作和拓扑变化不可混作同一次效果。
type balanceBaseline struct {
	plan   *balance.Result
	target string
	at     int64
}
type balanceOutcome struct {
	Status    string                 `json:"status"`
	At        int64                  `json:"at,omitempty"`
	Total     int                    `json:"total"`
	Completed int                    `json:"completed"`
	Traffic   bool                   `json:"traffic"`
	Groups    []balanceObservedGroup `json:"groups"`
}
type balanceObservedGroup struct {
	ID          int          `json:"id"`
	Before      balance.Load `json:"before"`
	Expected    balance.Load `json:"expected"`
	Current     balance.Load `json:"current"`
	MemoryReady bool         `json:"memory_ready"`
}

func (s *Topom) trackBalance(v *balancePreview, prev *topoSnapshot) {
	next := *prev
	next.slots = slices.Clone(prev.slots)
	for _, m := range v.Plan.Moves {
		next.slots[m.ID] = &models.SlotMapping{Id: m.ID, GroupId: m.To}
	}
	s.lastBalance.Store(&balanceBaseline{plan: v.Plan, at: time.Now().Unix(), target: topologyDigest(&next)})
}
func (s *Topom) balanceEffect() (*balanceOutcome, error) {
	b := s.lastBalance.Load()
	if b == nil {
		return &balanceOutcome{Status: "missing"}, nil
	}
	snap, e := s.readTopoSnapshot()
	if e != nil {
		return nil, e
	}
	v := &balanceOutcome{At: b.at, Total: len(b.plan.Moves), Status: "changed"}
	busy := false
	for _, m := range b.plan.Moves {
		if m.ID >= len(snap.slots) || snap.slots[m.ID] == nil {
			return v, nil
		}
		x := snap.slots[m.ID]
		switch {
		case x.GroupId == m.To && x.Action.State == "":
			v.Completed++
		case x.GroupId == m.From && x.Action.TargetId == m.To && x.Action.State != "" && x.Action.Blocked == "":
			busy = true
		default:
			return v, nil
		}
	}
	if busy {
		v.Status = "moving"
		return v, nil
	}
	if b.target != topologyDigest(snap) {
		return v, nil
	}
	v.Status = "ready"
	var traffic *TrafficView
	if usesTraffic(b.plan.Mode) {
		traffic, e = s.trafficReport(nil, 60, false)
		if e != nil {
			return nil, e
		}
		v.Traffic = traffic.Comparable && traffic.StartMS >= b.at*1000 && traffic.EndMS-traffic.StartMS >= 10000 && traffic.Topology == b.target && traffic.Active == len(snap.proxy) && traffic.Active > 0
		if !v.Traffic {
			v.Status = "sampling"
		}
	}
	now := time.Now().Unix()
	st := s.readStatsView()
	groups := map[int]balance.Load{}
	for _, m := range snap.slots {
		l := groups[m.GroupId]
		l.Slots++
		if v.Traffic {
			slot := traffic.Slots[m.Id]
			duration := float64(traffic.EndMS-traffic.StartMS) / 1000
			l.QPS += float64(slot.Visits()) / duration
			l.Bandwidth += float64(slot.Bytes()) / duration
		}
		groups[m.GroupId] = l
	}
	for _, g := range b.plan.Groups {
		member := snap.group[g.ID]
		if member == nil || len(member.Servers) == 0 {
			return &balanceOutcome{Status: "changed"}, nil
		}
		cur := balanceObservedGroup{ID: g.ID, Before: g.Before, Expected: g.After, Current: groups[g.ID]}
		row := groupCapacity(member, st, now, int64(max(10*time.Second, 3*s.statsRefreshPeriod()).Seconds()))
		if row.Status == "ready" && st.servers[member.Servers[0].Addr].UnixTime > max(b.at, snap.publishedUnix) {
			cur.MemoryReady = true
			cur.Current.Memory = *row.Used
		} else if v.Status == "ready" {
			v.Status = "stats"
		}
		v.Groups = append(v.Groups, cur)
	}
	if current, e := s.readTopoSnapshot(); e != nil || topologyDigest(current) != b.target || s.lastBalance.Load() != b {
		return &balanceOutcome{Status: "changed"}, nil
	}
	return v, nil
}
func (a *apiServer) BalanceEffect(w http.ResponseWriter, r *http.Request) {
	if e := a.verifyXAuth(r); e != nil {
		a.writeError(w, e)
		return
	}
	v, e := a.topom.balanceEffect()
	if e != nil {
		a.writeError(w, e)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	a.writeJSON(w, v)
}
