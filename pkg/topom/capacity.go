package topom

import (
	"cmp"
	stdcontext "context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/monitor"
)

type capacityQuery struct {
	Window int64 `json:"window_seconds"`
	Target int   `json:"target_percent"`
	Days   int   `json:"days"`
	Remove int   `json:"remove"`
}
type capacityGroup struct {
	ID         int             `json:"id"`
	Slots      int             `json:"slots"`
	Status     string          `json:"status"`
	Trend      string          `json:"trend"`
	Boundary   string          `json:"boundary,omitempty"`
	Used       *float64        `json:"used_bytes,omitempty"`
	Limit      *float64        `json:"capacity_bytes,omitempty"`
	Percent    *float64        `json:"percent,omitempty"`
	QPS        *float64        `json:"qps,omitempty"`
	Points     []monitor.Point `json:"points,omitempty"`
	Daily      *float64        `json:"growth_per_day,omitempty"`
	Fit        *float64        `json:"fit,omitempty"`
	FullDays   *float64        `json:"days_to_full,omitempty"`
	Forecast   *float64        `json:"projected_bytes,omitempty"`
	generation string
	serverKey  string
	evicted    *float64
}
type capacitySlot struct {
	Slot    int     `json:"slot"`
	Group   int     `json:"group"`
	QPS     float64 `json:"key_qps"`
	Traffic float64 `json:"bytes_per_second"`
}
type capacityReport struct {
	capacityQuery
	At          int64           `json:"at"`
	Topology    string          `json:"topology"`
	History     string          `json:"history"`
	Traffic     string          `json:"traffic"`
	Groups      []capacityGroup `json:"groups"`
	Hot         []capacitySlot  `json:"hot"`
	Skew        *float64        `json:"memory_peak_ratio,omitempty"`
	LoadSkew    *float64        `json:"qps_peak_ratio,omitempty"`
	Complete    int             `json:"complete"`
	Predicted   int             `json:"predicted"`
	Used        float64         `json:"used_bytes"`
	Limit       float64         `json:"capacity_bytes"`
	CurrentGap  *float64        `json:"current_gap_bytes,omitempty"`
	ForecastGap *float64        `json:"forecast_gap_bytes,omitempty"`
	Remaining   *float64        `json:"remaining_bytes,omitempty"`
	Risk        string          `json:"risk"`
	Changing    bool            `json:"changing"`
}

func parseCapacity(v url.Values) (capacityQuery, error) {
	q := capacityQuery{Window: 86400, Days: 7, Target: 75}
	for k, values := range v {
		if k == "forward" {
			continue
		}
		if len(values) != 1 {
			return q, fmt.Errorf("duplicate option")
		}
		if k == "range" {
			q.Window = map[string]int64{"1h": 3600, "6h": 21600, "1d": 86400, "7d": 604800, "30d": 2592000}[values[0]]
			if q.Window == 0 {
				return q, fmt.Errorf("invalid range")
			}
			continue
		}
		n, e := strconv.Atoi(values[0])
		if e != nil {
			return q, fmt.Errorf("invalid capacity option")
		}
		switch k {
		case "target":
			q.Target = n
		case "days":
			q.Days = n
		case "remove":
			q.Remove = n
		default:
			return q, fmt.Errorf("unknown capacity option")
		}
	}
	if q.Target < 10 || q.Target > 95 || q.Days < 1 || q.Days > 90 || q.Remove < 0 || q.Remove > models.MaxGroupId {
		return q, fmt.Errorf("invalid target, horizon or group")
	}
	return q, nil
}
func capacityPrimary(m map[string]string) bool {
	return m["loading"] == "0" && (m["role"] == "master" || m["role"] == "primary")
}
func capacityGeneration(m map[string]string) string {
	if m["run_id"] == "" || !capacityPrimary(m) {
		return ""
	}
	h := sha256.Sum256([]byte(m["run_id"]))
	return hex.EncodeToString(h[:12])
}
func finiteNumber(n float64) *float64 {
	if math.IsNaN(n) || math.IsInf(n, 0) {
		return nil
	}
	return &n
}
func groupCapacity(g *models.Group, st *statsSnapshot, now int64, fresh int64) capacityGroup {
	v := capacityGroup{ID: g.Id, Status: "missing", Trend: "insufficient"}
	if len(g.Servers) == 0 {
		return v
	}
	addr := g.Servers[0].Addr
	x := st.servers[addr]
	if x == nil || x.Error != nil || x.Timeout || x.Stats == nil {
		return v
	}
	if x.UnixTime <= 0 || now-x.UnixTime > fresh || x.UnixTime > now+1 {
		v.Status = "stale"
		return v
	}
	m := x.Stats
	if master := st.masters[g.Id]; master != "" && master != addr || !capacityPrimary(m) {
		v.Status = "role"
		return v
	}
	if q, ok := infoNumber(m, "instantaneous_ops_per_sec"); ok && q >= 0 {
		v.QPS = &q
	}
	used, u := infoNumber(m, "used_memory")
	if !u || used < 0 || used > math.MaxInt64 {
		return v
	}
	v.Used = &used
	limit, l := infoNumber(m, "maxmemory")
	if !l || limit < 1 || limit > math.MaxInt64 {
		v.Status = "unlimited"
		return v
	}
	v.Limit = &limit
	v.Percent = finiteNumber(100 * used / limit)
	v.Status = "ready"
	v.generation = capacityGeneration(m)
	v.serverKey = "server/" + addr
	if evicted, ok := infoNumber(m, "evicted_keys"); ok {
		v.evicted = &evicted
	}
	if used >= limit {
		v.FullDays = finiteNumber(0)
	}
	return v
}

func (s *Topom) capacityReport(ctx stdcontext.Context, q capacityQuery, now time.Time) (*capacityReport, error) {
	snap, e := s.readTopoSnapshot()
	if e != nil {
		return nil, e
	}
	if q.Remove != 0 && snap.group[q.Remove] == nil {
		return nil, fmt.Errorf("unknown group")
	}
	st := s.readStatsView()
	v := &capacityReport{capacityQuery: q, At: now.Unix(), Topology: topologyDigest(snap), History: "disabled", Groups: []capacityGroup{}, Hot: []capacitySlot{}}
	slots := map[int]int{}
	for _, m := range snap.slots {
		if m == nil || m.GroupId == 0 || m.Action.State != models.ActionNothing {
			v.Changing = true
		}
		if m != nil {
			slots[m.GroupId]++
		}
	}
	for _, g := range models.SortGroup(snap.group) {
		if g.OutOfSync || g.Promoting.State != models.ActionNothing || g.PitrJobID != "" {
			v.Changing = true
		}
		row := groupCapacity(g, st, v.At, int64(max(10*time.Second, 3*s.statsRefreshPeriod()).Seconds()))
		row.Slots = slots[g.Id]
		v.Groups = append(v.Groups, row)
	}
	period := int64(s.config.HistoryPeriod.Duration().Seconds())
	v.traffic(snap, s.history.latest.Load(), max(30, 3*period))
	if s.config.HistoryEnabled {
		v.History = "starting"
		if store := s.history.store.Load(); store != nil {
			v.History = "ready"
			if !v.Changing {
				v.trend(ctx, store, period)
			}
		}
		if s.history.degraded.Load() {
			v.History = "storage_error"
		}
	}
	if e := ctx.Err(); e != nil {
		return nil, e
	}
	v.finish()
	return v, nil
}

func (v *capacityReport) traffic(snap *topoSnapshot, f *monitor.Frame, fresh int64) {
	v.Traffic = "missing"
	if f == nil {
		return
	}
	if f.At < v.At-fresh || f.At > v.At+1 {
		v.Traffic = "stale"
		return
	}
	if f.Topology != v.Topology || v.Changing {
		v.Traffic = "topology"
		return
	}
	m := f.Values[clusterResource]
	if f.Dropped > 0 || m["slot_data_stable"] != 1 || len(snap.proxy) == 0 || m["monitor_coverage"] != float64(len(snap.proxy)) {
		v.Traffic = "partial"
		return
	}
	v.Traffic = "ready"
	for _, slot := range snap.slots {
		n := f.Values["slot/"+strconv.Itoa(slot.Id)]
		if n["key_qps"] <= 0 && n["key_bytes_per_second"] <= 0 {
			continue
		}
		v.Hot = append(v.Hot, capacitySlot{Slot: slot.Id, Group: slot.GroupId, QPS: n["key_qps"], Traffic: n["key_bytes_per_second"]})
	}
	slices.SortFunc(v.Hot, func(a, b capacitySlot) int {
		return cmp.Or(cmp.Compare(b.Traffic, a.Traffic), cmp.Compare(b.QPS, a.QPS), cmp.Compare(a.Slot, b.Slot))
	})
	v.Hot = v.Hot[:min(len(v.Hot), 20)]
}

func (a *apiServer) Capacity(w http.ResponseWriter, r *http.Request) {
	if e := a.verifyXAuth(r); e != nil {
		a.writeError(w, e)
		return
	}
	q, e := parseCapacity(r.URL.Query())
	if e != nil {
		a.writeError(w, e)
		return
	}
	v, e := a.topom.capacityReport(r.Context(), q, time.Now())
	if e != nil {
		a.writeError(w, e)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	a.writeJSON(w, v)
}
