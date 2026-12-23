package topom

import (
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/realli07kkk/kibikv/pkg/balance"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
)

// 记录原始键在对应 slot 的估算内存。不要对展示用的截短名称计算哈希。
// 完成解析后作为不可变对象发布，源文件和键名都不进入均衡报告。
type rdbFootprint struct {
	at, used int64
	slots    [models.MaxSlotNum]int64
	invalid  bool
}

func (x *rdbFootprint) aux(k, v string) {
	var dst *int64
	switch k {
	case "ctime":
		dst = &x.at
	case "used-mem":
		dst = &x.used
	default:
		return
	}
	n, e := strconv.ParseInt(v, 10, 64)
	if e != nil || n <= 0 || *dst != 0 {
		x.invalid = true
		return
	}
	*dst = n
}
func (x *rdbFootprint) add(key string, size int64) {
	id := proxy.Hash([]byte(key)) % models.MaxSlotNum
	if size <= 0 || x.slots[id] > math.MaxInt64-size {
		x.invalid = true
		return
	}
	x.slots[id] += size
}

type balanceEvidence struct {
	ID         int     `json:"id"`
	Job        string  `json:"job,omitempty"`
	State      string  `json:"state"`
	SnapshotAt int64   `json:"snapshot_at,omitempty"`
	Used       float64 `json:"used_bytes"`
	Limit      float64 `json:"capacity_bytes"`
	generation string
	footprint  *rdbFootprint
	total      int64
	count      int64
}
type balanceData struct {
	rows     []balanceEvidence
	limits   map[int]balance.CapacityLimit
	bytes    [models.MaxSlotNum]float64
	complete bool
}

func (m *RDBAnalysisManager) latestSizes(topology string) map[int]balanceEvidence {
	out := map[int]balanceEvidence{}
	if m == nil {
		return out
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, j := range m.jobs {
		j.mu.Lock()
		o := j.origin
		if j.Status == RDBAnalysisStatusDone && o.primary && o.group > 0 && o.topology == topology && j.Options.Regex == "" && !j.Options.IncludeExpired && j.footprint != nil && !j.footprint.invalid {
			if prev, ok := out[o.group]; !ok || prev.SnapshotAt < j.SnapshotAt || prev.SnapshotAt == j.SnapshotAt && prev.Job < j.ID {
				out[o.group] = balanceEvidence{ID: o.group, Job: j.ID, SnapshotAt: j.SnapshotAt, total: j.TotalSize, count: j.ObjectsRead, footprint: j.footprint}
			}
		}
		j.mu.Unlock()
	}
	return out
}

func liveKeyCount(m map[string]string) (int64, bool) {
	var total int64
	for k, v := range m {
		if !strings.HasPrefix(k, "db") {
			continue
		}
		if _, e := strconv.ParseUint(k[2:], 10, 32); e != nil {
			continue
		}
		head, _, _ := strings.Cut(v, ",")
		value, ok := strings.CutPrefix(head, "keys=")
		n, e := strconv.ParseInt(value, 10, 64)
		if e != nil || !ok || n < 0 || math.MaxInt64-total < n {
			return 0, false
		}
		total += n
	}
	return total, true
}

func (s *Topom) balanceSizes(snap *topoSnapshot, now time.Time) *balanceData {
	sizes := s.rdbAnalysis.latestSizes(topologyDigest(snap))
	d := &balanceData{complete: true, limits: map[int]balance.CapacityLimit{}}
	st := s.readStatsView()
	for _, g := range models.SortGroup(snap.group) {
		if len(g.Servers) == 0 {
			continue
		}
		x := sizes[g.Id]
		x.ID = g.Id
		row := groupCapacity(g, st, now.Unix(), int64(max(3*s.statsRefreshPeriod(), 10*time.Second).Seconds()))
		if row.Used != nil {
			x.Used = *row.Used
		}
		if row.Limit != nil {
			x.Limit = *row.Limit
		}
		x.generation = row.generation
		if row.Status != "ready" || row.generation == "" {
			x.State = "stats"
		} else {
			info := st.servers[g.Servers[0].Addr].Stats
			x.State = d.accept(snap, x, info, now.Unix())
		}
		if x.State != "ready" {
			d.complete = false
		} else {
			d.limits[x.ID] = balance.CapacityLimit{Used: x.Used, Limit: x.Limit}
		}
		x.footprint = nil
		d.rows = append(d.rows, x)
	}
	if len(d.rows) < 2 {
		d.complete = false
	}
	return d
}

func (d *balanceData) accept(snap *topoSnapshot, x balanceEvidence, info map[string]string, now int64) string {
	f := x.footprint
	if f == nil {
		return "missing"
	}
	if x.SnapshotAt <= 0 || x.SnapshotAt > now+1 || now-x.SnapshotAt > 3600 {
		return "age"
	}
	if uptime, ok := infoNumber(info, "uptime_in_seconds"); !ok || uptime < float64(now-x.SnapshotAt) {
		return "restart"
	}
	if x.Used <= 0 || f.used <= 0 || math.Abs(float64(f.used)-x.Used) > x.Used*0.15 {
		return "memory_drift"
	}
	count, ok := liveKeyCount(info)
	if !ok || math.Abs(float64(count-x.count)) > float64(x.count)*0.05 {
		return "keys_drift"
	}
	var total int64
	for id, bytes := range f.slots {
		if bytes == 0 {
			continue
		}
		if bytes < 0 || total > math.MaxInt64-bytes || id >= len(snap.slots) || snap.slots[id] == nil || snap.slots[id].GroupId != x.ID {
			return "ownership"
		}
		total += bytes
	}
	if total != x.total || total == 0 && x.count != 0 {
		return "inconsistent"
	}
	if total > 0 {
		dataset, ok := infoNumber(info, "used_memory_dataset")
		if !ok || dataset <= 0 || dataset > x.Used {
			return "dataset"
		}
		// 用当前主库的数据集占用校准对象估计，管理开销留在原组。
		for id, bytes := range f.slots {
			if bytes > 0 {
				d.bytes[id] = dataset * float64(bytes) / float64(total)
			}
		}
	}
	return "ready"
}
