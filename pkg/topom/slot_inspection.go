package topom

import (
	stdcontext "context"
	"fmt"
	"maps"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/utils/redis"
)

const maxInspectGroups = 64

type slotInspectRequest struct {
	DB         *int   `json:"db"`
	Group      int    `json:"group,omitempty"`
	After      int    `json:"after,omitempty"`
	Topology   string `json:"topology,omitempty"`
	CheckIndex bool   `json:"check_index,omitempty"`
}

type slotDifference struct {
	Slot  int   `json:"slot"`
	Owner int   `json:"owner"`
	Keys  int64 `json:"keys"`
}

type slotInspectNode struct {
	Group       int                   `json:"group"`
	Address     string                `json:"address"`
	RunID       string                `json:"run_id,omitempty"`
	Status      string                `json:"status"`
	Index       string                `json:"index"`
	AsyncStatus string                `json:"async_status"`
	Async       *redis.AsyncMigration `json:"async,omitempty"`
	Keys        int64                 `json:"keys"`
	Skipped     int64                 `json:"skipped"`
	Misplaced   int64                 `json:"misplaced"`
	Rows        []slotDifference      `json:"rows"`
	Omitted     int                   `json:"omitted"`
}

type slotInspection struct {
	DB         int               `json:"db"`
	At         int64             `json:"at"`
	Topology   string            `json:"topology"`
	Paused     bool              `json:"paused"`
	Incomplete bool              `json:"incomplete"`
	Next       int               `json:"next,omitempty"`
	Nodes      []slotInspectNode `json:"nodes"`
}

func inspectableGroup(g *models.Group) bool {
	return g != nil && len(g.Servers) != 0 && g.Servers[0] != nil && g.Servers[0].Addr != "" && g.Promoting.State == "" && g.PitrJobID == "" && !g.OutOfSync
}

// 只对稳定 slot 作归属判断。迁移中的双份数据、未分配 slot 和维护中的 Group 均不能判为错写。
func (n *slotInspectNode) compare(snap *topoSnapshot, counts map[int]int) bool {
	var total int64
	for sid, count := range counts {
		if sid < 0 || sid >= len(snap.slots) || count < 0 || total > math.MaxInt64-int64(count) {
			return false
		}
		total += int64(count)
	}
	n.Keys = total
	for _, sid := range slices.Sorted(maps.Keys(counts)) {
		m, count := snap.slots[sid], int64(counts[sid])
		if count == 0 {
			continue
		}
		switch {
		case m == nil || m.Action.State != "" || !inspectableGroup(snap.group[m.GroupId]):
			n.Skipped += count
		case m.GroupId != n.Group:
			n.Misplaced += count
			if len(n.Rows) < 128 {
				n.Rows = append(n.Rows, slotDifference{sid, m.GroupId, count})
			} else {
				n.Omitted++
			}
		}
	}
	return true
}

func (s *Topom) inspectSlotNode(ctx stdcontext.Context, snap *topoSnapshot, gid int, q slotInspectRequest) *slotInspectNode {
	n := &slotInspectNode{Group: gid, Status: "unstable", Index: "not_checked", AsyncStatus: "not_checked", Rows: []slotDifference{}}
	g := snap.group[gid]
	if !inspectableGroup(g) {
		return n
	}
	n.Address = g.Servers[0].Addr
	c, e := s.engineClient(ctx, n.Address, 5*time.Second)
	if e != nil {
		n.Status = diagnosticFailure(e)
		return n
	}
	defer c.Close()
	info, e := c.Info()
	if e != nil {
		n.Status = diagnosticFailure(e)
		return n
	}
	if !capacityPrimary(info) || info["run_id"] == "" || info["server_name"] != "valkey" {
		n.Status = "not_primary"
		return n
	}
	n.RunID = info["run_id"]
	if e = c.Select(*q.DB); e != nil {
		n.Status = diagnosticFailure(e)
		return n
	}
	counts, e := c.SlotsInfo()
	if e != nil {
		n.Status = diagnosticFailure(e)
		return n
	}
	if !n.compare(snap, counts) {
		n.Status = "malformed"
		return n
	}
	n.Status = "ok"
	n.Async, e = c.AsyncMigrationStatus()
	switch {
	case e != nil:
		n.AsyncStatus = diagnosticFailure(e)
	case n.Async == nil:
		n.AsyncStatus = "idle"
	case n.Async.Batch == nil:
		n.AsyncStatus = "cached"
	default:
		n.AsyncStatus = "active"
	}
	if q.CheckIndex && (e == nil || redis.IsRedisCommandError(e)) {
		v, err := c.Do("SLOTSCHECK")
		switch {
		case err != nil:
			n.Index = diagnosticFailure(err)
			if redis.IsRedisCommandError(err) && strings.Contains(err.Error(), "codis tag index check failed") {
				n.Index = "failed"
			}
		case v == "OK":
			n.Index = "ok"
		default:
			n.Index = "malformed"
		}
	}
	return n
}

func (s *Topom) inspectSlots(parent stdcontext.Context, q slotInspectRequest) (*slotInspection, error) {
	if q.DB == nil || *q.DB < 0 || *q.DB > math.MaxInt32 ||
		q.Group < 0 || q.Group > models.MaxGroupId || q.After < 0 || q.After > models.MaxGroupId ||
		q.CheckIndex && q.Group == 0 || q.After != 0 && (q.Group != 0 || q.Topology == "") {
		return nil, fmt.Errorf("specify a DB and one group for index checking")
	}
	if !s.slotInspectMu.TryLock() {
		return nil, fmt.Errorf("slot inspection busy")
	}
	defer s.slotInspectMu.Unlock()
	snap, e := s.readTopoSnapshot()
	if e != nil {
		return nil, e
	}
	if s.pendingSlotCount.Load() != 0 || snap.newContext().checkProxyRouting() != nil {
		return nil, fmt.Errorf("slot routing not synchronized")
	}
	v := &slotInspection{DB: *q.DB, At: time.Now().Unix(), Topology: topologyDigest(snap), Paused: s.GetSlotActionDisabled()}
	if q.Topology != "" && v.Topology != q.Topology {
		return nil, fmt.Errorf("topology changed, refresh before inspection")
	}
	var groups []int
	for _, gid := range slices.Sorted(maps.Keys(snap.group)) {
		if gid <= q.After || q.Group != 0 && q.Group != gid {
			continue
		}
		if len(groups) == maxInspectGroups {
			v.Next = groups[len(groups)-1]
			break
		}
		groups = append(groups, gid)
	}
	if len(groups) == 0 {
		return nil, fmt.Errorf("no matching group")
	}
	ctx, cancel := stdcontext.WithTimeout(parent, 6*time.Second)
	defer cancel()
	v.Nodes = make([]slotInspectNode, len(groups))
	queue := make([]string, len(groups))
	for i, gid := range groups {
		queue[i] = strconv.Itoa(i)
		v.Nodes[i] = slotInspectNode{Group: gid, Status: "timeout"}
	}
	proxyFanout(queue, 6*time.Second, func(index string, _ time.Duration) bool {
		i, _ := strconv.Atoi(index)
		v.Nodes[i] = *s.inspectSlotNode(ctx, snap, groups[i], q)
		return true
	})
	for _, n := range v.Nodes {
		if n.Status != "ok" || n.Skipped > 0 || q.CheckIndex && n.Index != "ok" {
			v.Incomplete = true
		}
	}
	if !s.IsOnline() || s.pendingSlotCount.Load() != 0 || s.topo.Load() != snap {
		return nil, fmt.Errorf("topology changed during inspection, retry")
	}
	s.rememberSlotFindings(v)
	return v, nil
}

type slotWarnings struct {
	topology string
	rows     []slotWarning
}

type slotWarning struct {
	at          int64
	group, db   int
	misplaced   int64
	indexFailed bool
}

// slotInspectMu 保证单写。不同页和不同 DB 不覆盖彼此的告警，节点失联也不等于恢复。
func (s *Topom) rememberSlotFindings(v *slotInspection) {
	next := &slotWarnings{topology: v.Topology}
	for _, n := range v.Nodes {
		if n.Misplaced > 0 || n.Index == "failed" {
			next.rows = append(next.rows, slotWarning{v.At, n.Group, v.DB, n.Misplaced, n.Index == "failed"})
		}
	}
	if old := s.slotWarnings.Load(); old != nil && old.topology == v.Topology {
		for _, row := range old.rows {
			if len(next.rows) >= 1024 {
				break
			}
			if v.At < row.at || v.At-row.at > 300 {
				continue
			}
			if row.db == v.DB {
				for _, n := range v.Nodes {
					if n.Group != row.group {
						continue
					}
					if n.Status == "ok" {
						row.misplaced = 0
					}
					if n.Index == "ok" || n.Index == "failed" {
						row.indexFailed = false
					}
					break
				}
			}
			if row.misplaced != 0 || row.indexFailed {
				next.rows = append(next.rows, row)
			}
		}
	}
	s.slotWarnings.Store(next)
}

func (b *reportBuilder) slotInspection(v *slotWarnings) {
	if v == nil || b.Topology != v.topology {
		return
	}
	for _, n := range v.rows {
		if b.At < n.at || b.At-n.at > 300 {
			continue
		}
		label := fmt.Sprintf("Group %d · DB %d", n.group, n.db)
		if n.misplaced > 0 {
			b.add("critical", "分片", "misplaced_keys", label, fmt.Sprintf("最近巡检发现 %d 个键位于非归属主库", n.misplaced), "检查 slot 迁移记录和原始写入，核对两端内容后再恢复。")
		}
		if n.indexFailed {
			b.add("critical", "分片", "slot_index", label, "节点本地 SLOTSCHECK 未通过", "核对引擎日志和最近备份，暂停变更。")
		}
	}
}

type asyncControl struct {
	DB       *int   `json:"db"`
	Group    int    `json:"group"`
	Action   string `json:"action"`
	Topology string `json:"topology"`
	RunID    string `json:"run_id"`
	Target   string `json:"target"`
	LastUse  int    `json:"last_use_ms"`
	Confirm  bool   `json:"confirm"`
}

func (s *Topom) controlAsync(parent stdcontext.Context, q asyncControl) (string, error) {
	if q.DB == nil || *q.DB < 0 || *q.DB > math.MaxInt32 || q.Group < 1 || q.Group > models.MaxGroupId || q.RunID == "" || q.Target == "" || q.LastUse <= 0 || !q.Confirm || q.Action != "cancel" && q.Action != "fence" {
		return "", fmt.Errorf("invalid migration control request")
	}
	// 取消只允许在手工暂停期间。和重新启用 Action 串行，短暂保留拓扑写权限，避免操作已离组的地址。
	if q.Action == "cancel" {
		if !s.slotControlMu.TryLock() {
			return "", fmt.Errorf("migration control busy")
		}
		defer s.slotControlMu.Unlock()
		if !s.GetSlotActionDisabled() {
			return "", fmt.Errorf("pause slot actions first")
		}
		if !s.topoWriteMu.TryLock() {
			return "", fmt.Errorf("topology busy")
		}
		defer s.topoWriteMu.Unlock()
	}
	snap, e := s.readTopoSnapshot()
	if e != nil {
		return "", e
	}
	g := snap.group[q.Group]
	if !inspectableGroup(g) || topologyDigest(snap) != q.Topology || s.pendingSlotCount.Load() != 0 || snap.newContext().checkProxyRouting() != nil {
		return "", fmt.Errorf("group changed, inspect again")
	}
	ctx, cancel := stdcontext.WithTimeout(parent, 6*time.Second)
	defer cancel()
	c, e := s.engineClient(ctx, g.Servers[0].Addr, 5*time.Second)
	if e != nil {
		return "", fmt.Errorf("primary connection %s", diagnosticFailure(e))
	}
	defer c.Close()
	info, e := c.Info()
	if e != nil || !capacityPrimary(info) || info["server_name"] != "valkey" || info["run_id"] != q.RunID || c.Select(*q.DB) != nil {
		return "", fmt.Errorf("primary or DB changed")
	}
	status, e := c.AsyncMigrationStatus()
	if e != nil || status == nil || status.Target != q.Target || status.LastUse != q.LastUse || s.topo.Load() != snap || !s.IsOnline() {
		return "", fmt.Errorf("migration changed, inspect again")
	}
	if q.Action == "cancel" {
		v, err := c.Do("SLOTSMGRT-ASYNC-CANCEL")
		if err == nil && v == int64(1) {
			return "cancelled", nil
		}
		if err == nil && v == int64(0) {
			return "idle", nil
		}
	} else if v, err := c.Do("SLOTSMGRT-ASYNC-FENCE"); err == nil && v == "OK" {
		return "fenced", nil
	}
	return "", fmt.Errorf("migration result unknown, inspect again before retry")
}

func (a *apiServer) InspectSlots(w http.ResponseWriter, r *http.Request) {
	var q slotInspectRequest
	if !a.engineRequest(w, r, &q, 4096) {
		return
	}
	v, e := a.topom.inspectSlots(r.Context(), q)
	if e != nil {
		a.writeError(w, e)
		return
	}
	a.writeJSON(w, v)
}
func (a *apiServer) ControlAsync(w http.ResponseWriter, r *http.Request) {
	var q asyncControl
	if !a.engineRequest(w, r, &q, 4096) {
		return
	}
	result, e := a.topom.controlAsync(r.Context(), q)
	if e != nil {
		a.writeError(w, e)
		return
	}
	a.topom.recordEvent("slots", fmt.Sprintf("group/%d", q.Group), fmt.Sprintf("db=%d %s", *q.DB, result))
	a.writeJSON(w, map[string]string{"result": result})
}
