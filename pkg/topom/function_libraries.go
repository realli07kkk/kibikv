package topom

import (
	stdcontext "context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/realli07kkk/kibikv/pkg/utils/redis"
)

type functionLibrary struct {
	Hash      string `json:"hash"`
	Engine    string `json:"engine"`
	Functions int    `json:"functions"`
	Bytes     int    `json:"bytes"`
}
type functionNode struct {
	engineNode
	Run       string                     `json:"run_id,omitempty"`
	Status    string                     `json:"status"`
	Libraries map[string]functionLibrary `json:"libraries,omitempty"`
	Drift     []string                   `json:"drift,omitempty"`
}
type functionView struct {
	Enabled  bool                       `json:"enabled"`
	Backfill bool                       `json:"backfill"`
	Topology string                     `json:"topology"`
	Revision int64                      `json:"revision"`
	Targets  map[string]functionTargets `json:"targets,omitempty"`
	Versions []functionVersion          `json:"versions"`
	Nodes    []functionNode             `json:"nodes"`
	Next     int                        `json:"next,omitempty"`
}
type functionReceipt struct {
	Revision int64          `json:"revision"`
	Complete bool           `json:"complete"`
	Nodes    []functionNode `json:"nodes"`
}

// 原始脚本只在本次校验中参与摘要，禁止回显或写入事件、命令错误。
func readLibraries(c *redis.Client, info map[string]string) (map[string]functionLibrary, string) {
	count, used := persistenceNumber(info, "number_of_libraries"), persistenceNumber(info, "used_memory_functions")
	if count < 0 || count > 256 || used < 0 || used > 8<<20 {
		return nil, "unsupported"
	}
	v, e := c.Do("FUNCTION", "LIST", "WITHCODE")
	if e != nil {
		return nil, diagnosticFailure(e)
	}
	data, ok := v.([]any)
	if !ok || len(data) > 256 {
		return nil, "malformed"
	}
	libs := make(map[string]functionLibrary, len(data))
	for _, raw := range data {
		f, ok := engineReplyFields(raw)
		name, nok := f["library_name"].(string)
		engine, eok := f["engine"].(string)
		list, lok := f["functions"].([]any)
		code, cok := f["library_code"].(string)
		if !ok || !nok || !eok || !lok || !cok || name == "" || len(name) > 1024 || len(engine) > 128 || len(code) == 0 || libs[name].Hash != "" {
			return nil, "malformed"
		}
		libs[name] = functionLibrary{libraryDigest(code), engine, len(list), len(code)}
	}
	return libs, "ok"
}

func actualLibrary(hash string) string {
	if hash == removedLibrary {
		return ""
	}
	return hash
}

func (s *Topom) inspectFunctions(ctx stdcontext.Context, n engineNode, plan functionPlan) functionNode {
	result := functionNode{engineNode: n}
	c, info, status := s.openEngineNode(ctx, n)
	result.Status = status
	if c == nil {
		return result
	}
	defer c.Close()
	result.Run = info["run_id"]
	result.Libraries, result.Status = readLibraries(c, info)
	if result.Status != "ok" {
		return result
	}
	for name, t := range plan.Targets {
		if expected := t.forGroup(n.Group); expected != "" && actualLibrary(expected) != result.Libraries[name].Hash {
			result.Drift = append(result.Drift, name)
		}
	}
	slices.Sort(result.Drift)
	return result
}

func (s *Topom) readFunctions(ctx stdcontext.Context, offset int) (*functionView, error) {
	snap, e := s.readTopoSnapshot()
	if e != nil {
		return nil, e
	}
	h, plans, e := s.functionPlans()
	if e != nil {
		return nil, e
	}
	nodes := engineNodes(snap)
	if offset < 0 || offset > len(nodes) {
		return nil, fmt.Errorf("invalid function page offset")
	}
	end := min(len(nodes), offset+64)
	v := &functionView{Enabled: true, Backfill: s.config.FunctionBackfillEnabled, Topology: topologyDigest(snap), Revision: h.Revision, Nodes: make([]functionNode, end-offset), Targets: plans[0].Targets}
	if end < len(nodes) {
		v.Next = end
	}
	for _, p := range plans {
		if p.Revision > 0 {
			v.Versions = append(v.Versions, p.functionVersion)
		}
	}
	for i, n := range nodes[offset:end] {
		v.Nodes[i] = functionNode{engineNode: n, Status: "timeout"}
	}
	engineParallel(ctx, len(v.Nodes), 8, func(i int) {
		n := nodes[offset+i]
		v.Nodes[i] = s.inspectFunctions(ctx, n, plans[0])
		if !inspectableGroup(snap.group[n.Group]) {
			v.Nodes[i].Status = "unstable"
		}
	})
	if !s.IsOnline() || topologyDigest(s.topo.Load()) != v.Topology {
		return nil, fmt.Errorf("refresh changed topology")
	}
	return v, nil
}

func applyLibrary(c *redis.Client, name, from, to, code string) string {
	if actualLibrary(to) == from {
		return "ok"
	}
	var err error
	switch {
	case to == removedLibrary:
		_, err = c.Do("FUNCTION", "DELETE", name)
	case !validLibrary(name, code) || libraryDigest(code) != to:
		return "invalid"
	case from == "":
		_, err = c.Do("FUNCTION", "LOAD", code)
	default:
		_, err = c.Do("FUNCTION", "LOAD", "REPLACE", code)
	}
	if err != nil {
		if redis.IsRedisCommandError(err) {
			return "rejected"
		}
		return "unknown"
	}
	return "ok"
}

func (s *Topom) writeLibrary(ctx stdcontext.Context, n engineNode, check functionCheck, q functionRequest, p functionPlan, apply bool) string {
	c, info, status := s.openEngineNode(ctx, n)
	if c == nil {
		return status
	}
	defer c.Close()
	if info["run_id"] != check.Run {
		return "stale"
	}
	libs, status := readLibraries(c, info)
	if status != "ok" {
		return status
	}
	if libs[q.Name].Hash != check.Before || !s.IsOnline() || topologyDigest(s.topo.Load()) != q.Topology {
		return "stale"
	}
	if !apply {
		return "ok"
	}
	want := p.Targets[q.Name].forGroup(n.Group)
	return applyLibrary(c, q.Name, check.Before, want, p.Sources[want])
}

func (s *Topom) confirmLibrary(ctx stdcontext.Context, n engineNode, p functionPlan, name, run string) functionNode {
	deadline := time.Now().Add(2 * time.Second)
	for {
		v := s.inspectFunctions(ctx, n, p)
		if v.Status != "ok" {
			return v
		}
		if n.Index == 0 && v.Run != run {
			v.Status = "stale"
			return v
		}
		if !slices.Contains(v.Drift, name) {
			return v
		}
		v.Status = "mismatch"
		if n.Index == 0 || time.Now().After(deadline) {
			return v
		}
		select {
		case <-ctx.Done():
			return v
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (s *Topom) writeFunctions(ctx stdcontext.Context, q functionRequest) (*functionReceipt, error) {
	if q.Expected == nil || len(q.Nodes) == 0 || len(q.Nodes) > 256 {
		return nil, fmt.Errorf("expected revision and 1 to 256 primary checks required")
	}
	// 与加组、主库切换和隔离恢复共用拓扑锁，不在 s.mu 内等待引擎回复。
	if !s.topoWriteMu.TryLock() {
		return nil, fmt.Errorf("topology write busy")
	}
	defer s.topoWriteMu.Unlock()
	snap, e := s.readTopoSnapshot()
	if e != nil {
		return nil, e
	}
	h, plans, e := s.functionPlans()
	if e != nil {
		return nil, e
	}
	if q.Topology != topologyDigest(snap) || *q.Expected != h.Revision {
		return nil, fmt.Errorf("function revision or topology changed")
	}
	checks := map[int]functionCheck{}
	for _, n := range q.Nodes {
		if n.Run == "" || !inspectableGroup(snap.group[n.Group]) || checks[n.Group].Run != "" {
			return nil, fmt.Errorf("unstable or duplicate group")
		}
		checks[n.Group] = n
	}
	for _, slot := range snap.slots {
		if slot != nil && slot.Action.State != "" && (checks[slot.GroupId].Run != "" || checks[slot.Action.TargetId].Run != "") {
			return nil, fmt.Errorf("function target is migrating")
		}
	}
	var primaries, nodes []engineNode
	for _, n := range engineNodes(snap) {
		if checks[n.Group].Run == "" {
			if q.All {
				return nil, fmt.Errorf("all requires every current primary")
			}
			continue
		}
		if n.Index == 0 {
			primaries = append(primaries, n)
		}
		nodes = append(nodes, n)
	}
	if len(primaries) != len(q.Nodes) || len(nodes) > 512 {
		return nil, fmt.Errorf("invalid function rollout scope")
	}
	next, p, e := q.next(h, plans)
	if e != nil {
		return nil, e
	}
	for _, check := range q.Nodes {
		old, want := plans[0].Targets[q.Name].forGroup(check.Group), p.Targets[q.Name].forGroup(check.Group)
		if check.Before == "" || check.Before == want {
			continue
		}
		if want == removedLibrary {
			if q.Action != "remove" {
				return nil, fmt.Errorf("removal requires explicit confirmation")
			}
			if old == removedLibrary {
				for _, previous := range plans[1:] {
					old = previous.Targets[q.Name].forGroup(check.Group)
					if actualLibrary(old) != "" {
						break
					}
				}
			}
		}
		if check.Before != old && (q.Action != "repair" || want == removedLibrary) {
			return nil, fmt.Errorf("conflicting unmanaged or changed library, review hashes first")
		}
	}
	statuses := make([]string, len(primaries))
	write := func(apply bool) {
		clear(statuses)
		engineParallel(ctx, len(primaries), 4, func(i int) {
			n := primaries[i]
			statuses[i] = s.writeLibrary(ctx, n, checks[n.Group], q, p, apply)
		})
	}
	write(false)
	for _, status := range statuses {
		if status != "ok" {
			return nil, fmt.Errorf("function preflight failed, refresh nodes and hashes")
		}
	}
	if ctx.Err() != nil {
		return nil, fmt.Errorf("function preflight timed out")
	}
	if next != h {
		if e := s.saveEngineVersion(next, q.Topology); e != nil {
			return nil, e
		}
	}
	write(true)
	result := &functionReceipt{Revision: next.Revision, Complete: true, Nodes: make([]functionNode, len(nodes))}
	byGroup := map[int]string{}
	for i, n := range primaries {
		byGroup[n.Group] = statuses[i]
	}
	for i, n := range nodes {
		result.Nodes[i] = functionNode{engineNode: n, Status: "unconfirmed"}
	}
	engineParallel(ctx, len(nodes), 8, func(i int) {
		n := nodes[i]
		v := s.confirmLibrary(ctx, n, p, q.Name, checks[n.Group].Run)
		if n.Index == 0 && byGroup[n.Group] != "ok" {
			v.Status = byGroup[n.Group]
			if v.Status == "" {
				v.Status = "not_sent"
			}
		}
		result.Nodes[i] = v
	})
	for _, v := range result.Nodes {
		if v.Status != "ok" {
			result.Complete = false
		}
	}
	if !s.IsOnline() || topologyDigest(s.topo.Load()) != q.Topology {
		result.Complete = false
	}
	return result, nil
}

// 仅在首个主库正式登记前补齐缺库。副本由复制链路同步，禁止直接写。
// 调用方持有 topoWriteMu，扩容与发布之间不存在写入窗口。
func (s *Topom) backfillFunctions(n engineNode) error {
	_, plans, err := s.functionPlans()
	if err != nil {
		return err
	}
	p := plans[0]
	if len(p.Targets) == 0 {
		return nil
	}
	ctx, cancel := stdcontext.WithTimeout(stdcontext.Background(), 8*time.Second)
	defer cancel()
	c, info, _ := s.openEngineNode(ctx, n)
	if c == nil {
		return fmt.Errorf("cannot check function coverage")
	}
	defer c.Close()
	libs, status := readLibraries(c, info)
	if status != "ok" {
		return fmt.Errorf("cannot inspect library hashes")
	}
	var missing []string
	for _, name := range slices.Sorted(maps.Keys(p.Targets)) {
		want, got := p.Targets[name].forGroup(n.Group), libs[name].Hash
		if want == "" || got == actualLibrary(want) {
			continue
		}
		if got != "" {
			return fmt.Errorf("library conflict, admission stopped")
		}
		missing = append(missing, name)
	}
	for _, name := range missing {
		want := p.Targets[name].forGroup(n.Group)
		if applyLibrary(c, name, "", want, p.Sources[want]) != "ok" {
			return fmt.Errorf("function backfill incomplete, inspect candidate")
		}
	}
	v := s.inspectFunctions(ctx, n, p)
	if v.Run != info["run_id"] || v.Status != "ok" || len(v.Drift) > 0 {
		return fmt.Errorf("function coverage not confirmed")
	}
	return nil
}

func (a *apiServer) FunctionLibraries(w http.ResponseWriter, r *http.Request) {
	var q functionRequest
	var body any
	if r.Method == http.MethodPut {
		body = &q
	}
	if !a.engineRequest(w, r, body, 128<<10) {
		return
	}
	s := a.topom
	if !s.config.FunctionManagementEnabled {
		if body == nil {
			a.writeJSON(w, functionView{})
			return
		}
		a.writeError(w, fmt.Errorf("function management is disabled"))
		return
	}
	if !s.functionMu.TryLock() {
		a.writeError(w, fmt.Errorf("another function operation is active"))
		return
	}
	defer s.functionMu.Unlock()
	ctx, cancel := stdcontext.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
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
		v, e := s.readFunctions(ctx, offset)
		if e != nil {
			a.writeError(w, e)
			return
		}
		a.writeJSON(w, v)
		return
	}
	result, e := s.writeFunctions(ctx, q)
	if e != nil {
		a.writeError(w, e)
		return
	}
	s.recordEvent("functions", "valkey", fmt.Sprintf("operation=%s revision=%d groups=%d complete=%t", q.Action, result.Revision, len(q.Nodes), result.Complete))
	a.writeJSON(w, result)
}
