package topom

import (
	stdcontext "context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/utils/redis"
)

const valkeyParameterPolicy = "valkey-settings"

type valkeyNode struct {
	engineNode
	Status  string                `json:"status"`
	RunID   string                `json:"run_id,omitempty"`
	Version string                `json:"version,omitempty"`
	Meta    map[string]valkeyMeta `json:"metadata,omitempty"`
	Current map[string]string     `json:"current"`
	Target  map[string]string     `json:"target,omitempty"`
	Drift   []string              `json:"drift,omitempty"`
}
type valkeyChange struct {
	engineNode
	Before map[string]string `json:"before"`
	After  map[string]string `json:"after"`
}
type valkeyBatch struct {
	Revision  int64          `json:"revision"`
	UpdatedAt int64          `json:"updated_at"`
	Rewrite   bool           `json:"rewrite"`
	Rollback  int64          `json:"rollback,omitempty"`
	Changes   []valkeyChange `json:"changes"`
}
type valkeyPlan struct {
	valkeyBatch
	Targets map[string]map[string]string `json:"targets"`
}
type valkeyView struct {
	Definitions map[string]valkeySetting `json:"definitions"`
	Revision    int64                    `json:"revision"`
	Topology    string                   `json:"topology"`
	Nodes       []valkeyNode             `json:"nodes"`
	Next        int                      `json:"next,omitempty"`
	Batches     []valkeyBatch            `json:"batches"`
}
type valkeyCheck struct {
	Group  int               `json:"group"`
	Index  *int              `json:"index"`
	RunID  string            `json:"run_id"`
	Before map[string]string `json:"before"`
}
type valkeyRequest struct {
	Expected *int64            `json:"expected_revision"`
	Topology string            `json:"topology"`
	Nodes    []valkeyCheck     `json:"nodes"`
	Values   map[string]string `json:"values,omitempty"`
	Rollback int64             `json:"rollback,omitempty"`
	Rewrite  bool              `json:"rewrite,omitempty"`
	Confirm  string            `json:"confirm"`
}
type valkeyReceipt struct {
	Revision int64        `json:"revision"`
	Nodes    []valkeyNode `json:"nodes"`
	Complete bool         `json:"complete"`
}

func (n engineNode) targetKey() string { return strconv.Itoa(n.Group) + "@" + n.Address }

func valkeyHistory(h *models.PolicyHistory) (map[string]map[string]string, []valkeyBatch, error) {
	targets := make(map[string]map[string]string)
	var batches []valkeyBatch
	for _, p := range append([]models.Policy{h.Policy}, h.History...) {
		if p.Revision == 0 {
			continue
		}
		var v valkeyPlan
		if p.Kind != valkeyParameterPolicy || json.Unmarshal(p.Rules, &v) != nil || v.Revision != p.Revision || v.Targets == nil || len(v.Changes) == 0 {
			return nil, nil, fmt.Errorf("invalid engine parameter history")
		}
		if p.Revision == h.Revision {
			targets = v.Targets
		}
		batches = append(batches, v.valkeyBatch)
	}
	return targets, batches, nil
}

func (s *Topom) readValkeyParameters(ctx stdcontext.Context, offset int) (*valkeyView, error) {
	snap, e := s.readTopoSnapshot()
	if e != nil {
		return nil, e
	}
	h, e := s.store.LoadPolicy(valkeyParameterPolicy)
	if e != nil {
		return nil, fmt.Errorf("cannot read parameter revision")
	}
	targets, batches, e := valkeyHistory(h)
	if e != nil {
		return nil, e
	}
	nodes := engineNodes(snap)
	if offset < 0 || offset > len(nodes) {
		return nil, fmt.Errorf("invalid page offset")
	}
	end := min(len(nodes), offset+64)
	v := &valkeyView{Definitions: valkeySettings, Revision: h.Revision, Topology: topologyDigest(snap), Batches: batches, Nodes: make([]valkeyNode, end-offset)}
	if end < len(nodes) {
		v.Next = end
	}
	for i, n := range nodes[offset:end] {
		v.Nodes[i] = valkeyNode{engineNode: n, Status: "timeout", Target: targets[n.targetKey()]}
	}
	engineParallel(ctx, len(v.Nodes), 8, func(i int) {
		n := &v.Nodes[i]
		c, info, status := s.openEngineNode(ctx, n.engineNode)
		n.Status = status
		if c == nil {
			return
		}
		defer c.Close()
		n.RunID, n.Version = info["run_id"], info["valkey_version"]
		meta, current, err := valkeyConfig(c)
		if err != nil {
			n.Status = diagnosticFailure(err)
			return
		}
		n.Meta, n.Current = meta, current
		for k, x := range n.Target {
			if y, ok := current[k]; !ok || y != x {
				n.Drift = append(n.Drift, k)
			}
		}
		slices.Sort(n.Drift)
		if !inspectableGroup(snap.group[n.Group]) {
			n.Status = "unstable"
		}
	})
	if !s.IsOnline() || topologyDigest(s.topo.Load()) != v.Topology {
		return nil, fmt.Errorf("topology changed, refresh first")
	}
	return v, nil
}

func (q valkeyRequest) change(n engineNode, check valkeyCheck, batches []valkeyBatch) (valkeyChange, error) {
	bad := fmt.Errorf("invalid parameter values or rollback selection")
	change := valkeyChange{engineNode: n, Before: check.Before, After: q.Values}
	if q.Rollback != 0 {
		for _, batch := range batches {
			if batch.Revision != q.Rollback {
				continue
			}
			for _, saved := range batch.Changes {
				if saved.engineNode == n && maps.Equal(check.Before, saved.After) {
					change.After = saved.Before
				}
			}
		}
	}
	if len(change.After) == 0 || len(change.After) > 16 || len(check.Before) != len(change.After) {
		return change, bad
	}
	for k := range change.After {
		if _, ok := check.Before[k]; !ok || valkeySettings[k].Type == "" {
			return change, bad
		}
	}
	return change, nil
}

func validateValkeyChange(c *redis.Client, info map[string]string, change valkeyChange) string {
	meta, current, e := valkeyConfig(c)
	if e != nil {
		return diagnosticFailure(e)
	}
	for key, value := range change.After {
		if !validValkeyValue(key, value, meta[key]) {
			return "invalid_value"
		}
		if old, ok := current[key]; !ok || old != change.Before[key] {
			return "stale"
		}
		current[key] = value
	}
	for _, key := range []string{"maxclients", "maxclients-reserved", "priority-subnets"} {
		if _, updating := change.After[key]; !updating {
			continue
		}
		limit, e1 := strconv.ParseInt(current["maxclients"], 10, 64)
		reserved, e2 := strconv.ParseInt(current["maxclients-reserved"], 10, 64)
		connected, e3 := strconv.ParseInt(info["connected_clients"], 10, 64)
		if e1 != nil || e2 != nil || e3 != nil || connected < 1 || limit-reserved <= connected || reserved > 0 && current["priority-subnets"] == "" {
			return "invalid_reserve"
		}
	}
	return "ok"
}

func (s *Topom) applyValkeyChange(ctx stdcontext.Context, topology string, change valkeyChange, runID string, rewrite, apply bool) valkeyNode {
	result := valkeyNode{engineNode: change.engineNode, Target: change.After}
	c, info, status := s.openEngineNode(ctx, change.engineNode)
	result.Status = status
	if c == nil {
		return result
	}
	defer c.Close()
	if info["run_id"] != runID {
		result.Status = "stale"
		return result
	}
	result.Status = validateValkeyChange(c, info, change)
	if !apply || result.Status != "ok" {
		return result
	}
	if !s.IsOnline() || ctx.Err() != nil || topologyDigest(s.topo.Load()) != topology {
		result.Status = "stale"
		return result
	}
	// 所有字段一次提交。网络错误后禁止盲目重试，以后续独立读取的值判断结果。
	if !maps.Equal(change.Before, change.After) {
		args := []any{"SET"}
		for _, key := range slices.Sorted(maps.Keys(change.After)) {
			args = append(args, key, change.After[key])
		}
		if v, e := c.Do("CONFIG", args...); e != nil || v != "OK" {
			result.Status = "unknown"
			if e != nil && redis.IsRedisCommandError(e) {
				result.Status = "rejected"
			}
			return result
		}
	}
	_, current, e := valkeyConfig(c)
	if e != nil {
		result.Status = "unknown"
		return result
	}
	result.Current = current
	for k, v := range change.After {
		if actual, ok := current[k]; !ok || actual != v {
			result.Status = "mismatch"
			return result
		}
	}
	if rewrite {
		if !s.IsOnline() || topologyDigest(s.topo.Load()) != topology {
			result.Status = "rewrite_skipped"
			return result
		}
		if v, e := c.Do("CONFIG", "REWRITE"); e != nil || v != "OK" {
			result.Status = "rewrite_unconfirmed"
		}
	}
	return result
}

func (s *Topom) writeValkeyParameters(ctx stdcontext.Context, q valkeyRequest) (*valkeyReceipt, error) {
	if q.Expected == nil || len(q.Nodes) == 0 || len(q.Nodes) > 32 || (q.Values == nil) != (q.Rollback > 0) || q.Rollback < 0 ||
		q.Rewrite && q.Confirm != "REWRITE" || !q.Rewrite && q.Confirm != "APPLY" {
		return nil, fmt.Errorf("invalid parameter batch or confirmation")
	}
	snap, e := s.readTopoSnapshot()
	if e != nil {
		return nil, e
	}
	h, e := s.store.LoadPolicy(valkeyParameterPolicy)
	if e != nil || *q.Expected != h.Revision || topologyDigest(snap) != q.Topology {
		return nil, fmt.Errorf("parameter revision or topology changed, refresh first")
	}
	targets, batches, e := valkeyHistory(h)
	if e != nil {
		return nil, e
	}
	now := time.Now().Unix()
	plan := valkeyPlan{valkeyBatch: valkeyBatch{Revision: h.Revision + 1, UpdatedAt: now, Rewrite: q.Rewrite, Rollback: q.Rollback}, Targets: map[string]map[string]string{}}
	known := map[[2]int]engineNode{}
	for _, n := range engineNodes(snap) {
		known[[2]int{n.Group, n.Index}] = n
		if old := targets[n.targetKey()]; old != nil {
			plan.Targets[n.targetKey()] = old
		}
	}
	seen := map[string]bool{}
	for _, check := range q.Nodes {
		if check.Index == nil || check.RunID == "" {
			return nil, fmt.Errorf("missing node identity")
		}
		n, ok := known[[2]int{check.Group, *check.Index}]
		if !ok || !inspectableGroup(snap.group[n.Group]) || seen[n.Address] {
			return nil, fmt.Errorf("invalid or unstable parameter target")
		}
		seen[n.Address] = true
		change, e := q.change(n, check, batches)
		if e != nil {
			return nil, e
		}
		plan.Changes = append(plan.Changes, change)
		if plan.Targets[n.targetKey()] == nil {
			plan.Targets[n.targetKey()] = map[string]string{}
		}
		maps.Copy(plan.Targets[n.targetKey()], change.After)
	}
	data, e := json.Marshal(plan)
	if e != nil || len(data) > models.MaxPolicyBytes {
		return nil, fmt.Errorf("parameter revision exceeds 64 KiB")
	}
	result := &valkeyReceipt{Revision: h.Revision, Nodes: make([]valkeyNode, len(q.Nodes))}
	for _, apply := range []bool{false, true} {
		if apply {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if e := s.saveEngineVersion(h.Next(data, now), q.Topology); e != nil {
				return nil, e
			}
			result.Revision = plan.Revision
		}
		for i, change := range plan.Changes {
			result.Nodes[i] = valkeyNode{engineNode: change.engineNode, Status: "not_sent"}
		}
		engineParallel(ctx, len(plan.Changes), 4, func(i int) {
			result.Nodes[i] = s.applyValkeyChange(ctx, q.Topology, plan.Changes[i], q.Nodes[i].RunID, q.Rewrite, apply)
		})
		if slices.ContainsFunc(result.Nodes, func(n valkeyNode) bool { return n.Status != "ok" }) {
			if !apply {
				for i := range result.Nodes {
					if result.Nodes[i].Status == "ok" {
						result.Nodes[i].Status = "not_sent"
					}
				}
			}
			return result, nil
		}
	}
	result.Complete = true
	return result, nil
}

func (a *apiServer) ValkeyParameters(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := stdcontext.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	var body any
	var q valkeyRequest
	if r.Method == http.MethodPut {
		body = &q
	}
	if !a.engineRequest(w, r, body, 128<<10) {
		return
	}
	s := a.topom
	if !s.valkeyParamMu.TryLock() {
		a.writeError(w, fmt.Errorf("engine parameter operation busy"))
		return
	}
	defer s.valkeyParamMu.Unlock()
	if body == nil {
		offset := 0
		if raw := r.URL.Query().Get("offset"); raw != "" {
			n, e := strconv.Atoi(raw)
			if e != nil {
				a.writeError(w, fmt.Errorf("invalid offset"))
				return
			}
			offset = n
		}
		v, e := s.readValkeyParameters(ctx, offset)
		if e != nil {
			a.writeError(w, e)
			return
		}
		a.writeJSON(w, v)
		return
	}
	v, e := s.writeValkeyParameters(ctx, q)
	if e != nil {
		a.writeError(w, e)
		return
	}
	s.recordEvent("parameters", "valkey", fmt.Sprintf("revision=%d nodes=%d complete=%t rewrite=%t", v.Revision, len(v.Nodes), v.Complete, q.Rewrite))
	a.writeJSON(w, v)
}
