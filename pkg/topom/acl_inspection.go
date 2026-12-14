package topom

import (
	stdcontext "context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"
)

type aclInspection struct {
	At       int64               `json:"at"`
	Topology string              `json:"topology"`
	Revision int64               `json:"revision"`
	Baseline bool                `json:"baseline"`
	Pending  bool                `json:"pending"`
	Distinct int                 `json:"distinct"`
	Nodes    []aclInspectionNode `json:"nodes"`
}
type aclInspectionNode struct {
	engineNode
	RunID   string           `json:"run_id,omitempty"`
	Digest  string           `json:"digest,omitempty"`
	Status  string           `json:"status"`
	Drift   bool             `json:"drift"`
	Missing int              `json:"missing"`
	Roles   []aclRoleSummary `json:"roles,omitempty"`
}
type aclRepair struct {
	Group    int    `json:"group"`
	Index    *int   `json:"index"`
	RunID    string `json:"run_id"`
	Digest   string `json:"digest"`
	Topology string `json:"topology"`
	Expected int64  `json:"expected_revision"`
	Confirm  string `json:"confirm"`
}

func (s *Topom) inspectACL(parent stdcontext.Context, scheduled bool) (*aclInspection, error) {
	snap, e := s.readTopoSnapshot()
	if e != nil {
		return nil, e
	}
	if scheduled && !hasManagedACL(snap) {
		return nil, nil
	}
	ctx, cancel := stdcontext.WithTimeout(parent, 8*time.Second)
	defer cancel()
	expected := s.managedACLBaseline(snap.acl.Revision)
	servers := engineNodes(snap)
	v := &aclInspection{Topology: topologyDigest(snap), Revision: snap.acl.Revision, At: time.Now().Unix(), Baseline: expected != "", Pending: snap.aclPending, Nodes: make([]aclInspectionNode, len(servers))}
	cache := map[string]aclInspectionNode{}
	if prev := s.aclInspection.Load(); scheduled && prev != nil && prev.Revision == v.Revision && prev.Topology == v.Topology && prev.Baseline == v.Baseline {
		for _, n := range prev.Nodes {
			if n.Status == "ok" {
				cache[n.Address] = n
			}
		}
	}
	for i, n := range servers {
		v.Nodes[i] = aclInspectionNode{engineNode: n, Status: "timeout"}
	}
	engineParallel(ctx, len(servers), 4, func(i int) {
		n := &v.Nodes[i]
		c, info, status := s.openEngineNode(ctx, n.engineNode)
		n.Status = status
		if c == nil {
			return
		}
		defer c.Close()
		n.RunID = info["run_id"]
		digest, e := aclDigest(c)
		if e != nil {
			n.Status = diagnosticFailure(e)
			return
		}
		n.Digest = digest
		if !hasManagedACL(snap) {
			n.Status = "unmanaged"
			return
		}
		// 定时任务在相同进程、修订和全量摘要下复用结果。手工巡检始终重新读取受管对象。
		if old, ok := cache[n.Address]; ok && old.Digest == digest && old.RunID == n.RunID {
			*n = old
			return
		}
		fp, e := readManagedACL(c, snap.acl)
		if e != nil {
			n.Status = diagnosticFailure(e)
			return
		}
		if last, e := aclDigest(c); e != nil || last != digest {
			n.Status = "changed"
			return
		}
		n.Roles, n.Missing = fp.Roles, fp.Missing
		n.Drift = fp.Missing > 0 || expected != "" && fp.Hash != expected
		if expected == "" {
			n.Status = "no_baseline"
		}
	})
	latest := s.topo.Load()
	if !s.IsOnline() || latest == nil || topologyDigest(latest) != v.Topology || latest.acl.Revision != v.Revision || latest.aclPending != v.Pending {
		return nil, fmt.Errorf("ACL or topology changed during inspection")
	}
	unique := map[string]bool{}
	for _, n := range v.Nodes {
		if n.Digest != "" && n.Status != "changed" {
			unique[n.Digest] = true
		}
	}
	v.Distinct = len(unique)
	s.aclInspection.Store(v)
	return v, nil
}

func (s *Topom) refreshACLInspection() {
	if !s.aclWriteMu.TryLock() {
		return
	}
	defer s.aclWriteMu.Unlock()
	_, _ = s.inspectACL(stdcontext.Background(), true)
}

func getEngineNode(snap *topoSnapshot, group, index int) (engineNode, bool) {
	for _, n := range engineNodes(snap) {
		if n.Group == group && n.Index == index {
			return n, true
		}
	}
	return engineNode{}, false
}

func (s *Topom) repairACL(ctx stdcontext.Context, q aclRepair) error {
	if q.Index == nil || q.Confirm != "REPAIR" || q.Expected < 1 || q.RunID == "" || q.Digest == "" {
		return fmt.Errorf("invalid ACL repair request")
	}
	if !s.aclWriteMu.TryLock() {
		return fmt.Errorf("ACL publication busy")
	}
	defer s.aclWriteMu.Unlock()
	s.topoWriteMu.Lock()
	defer s.topoWriteMu.Unlock()
	snap, e := s.readTopoSnapshot()
	if e != nil {
		return e
	}
	n, ok := getEngineNode(snap, q.Group, *q.Index)
	if !ok || !inspectableGroup(snap.group[q.Group]) || !hasManagedACL(snap) || snap.aclPending || snap.acl.Revision != q.Expected || topologyDigest(snap) != q.Topology {
		return fmt.Errorf("ACL revision, recovery state or topology changed")
	}
	baseline := s.managedACLBaseline(q.Expected)
	if baseline == "" {
		return fmt.Errorf("no verified ACL baseline, sync the current revision first")
	}
	c, info, status := s.openEngineNode(ctx, n)
	if c == nil {
		return fmt.Errorf("ACL target %s", status)
	}
	defer c.Close()
	before, e := aclDigest(c)
	if e != nil || info["run_id"] != q.RunID || before != q.Digest {
		return fmt.Errorf("ACL node changed, inspect again")
	}
	fp, e := readManagedACL(c, snap.acl)
	if e != nil || fp.Hash == baseline && fp.Missing == 0 {
		return fmt.Errorf("no confirmed managed ACL difference")
	}
	// 定向修复只重放已托管对象，不删除额外账号或角色，不重置服务身份。
	cmds := make([]aclPipelineCommand, 0, len(snap.acl.Roles)+len(snap.acl.Users))
	for _, role := range snap.acl.Roles {
		cmds = append(cmds, aclSetRoleCommand(role))
	}
	for _, user := range snap.acl.Users {
		cmds = append(cmds, aclSetUserCommand(user))
	}
	if last, e := aclDigest(c); e != nil || last != q.Digest || !s.IsOnline() || topologyDigest(s.topo.Load()) != q.Topology {
		return fmt.Errorf("ACL changed, inspect again")
	}
	s.aclInspection.Store(nil)
	if _, _, e := executeACLPipeline(c, cmds); e != nil {
		return fmt.Errorf("ACL repair incomplete, inspect again")
	}
	current, e := readManagedACL(c, snap.acl)
	if e != nil || current.Missing != 0 || current.Hash != baseline {
		return fmt.Errorf("ACL repair could not be verified")
	}
	s.recordEvent("acl", "server/"+n.Address, "managed ACL repair confirmed")
	return nil
}

func (a *apiServer) InspectACL(w http.ResponseWriter, r *http.Request) {
	if !a.engineRequest(w, r, nil, 0) {
		return
	}
	s := a.topom
	if !s.aclWriteMu.TryLock() {
		a.writeError(w, fmt.Errorf("ACL publication busy"))
		return
	}
	defer s.aclWriteMu.Unlock()
	v, e := s.inspectACL(r.Context(), false)
	if e != nil {
		a.writeError(w, e)
		return
	}
	a.writeJSON(w, v)
}

func (a *apiServer) RepairACL(w http.ResponseWriter, r *http.Request) {
	var q aclRepair
	if !a.engineRequest(w, r, &q, 4096) {
		return
	}
	ctx, cancel := stdcontext.WithTimeout(r.Context(), 6*time.Second)
	defer cancel()
	if e := a.topom.repairACL(ctx, q); e != nil {
		a.writeError(w, e)
		return
	}
	a.writeJSON(w, map[string]string{"status": "verified"})
}

// 不回传 object、client-info 或用户名。认证失败时内核里的用户名可能来自任意输入。
type aclDenial struct {
	Count   int64  `json:"count"`
	At      int64  `json:"at_ms"`
	Reason  string `json:"reason"`
	Context string `json:"context"`
}

func parseACLDenials(raw any) ([]aclDenial, bool) {
	list, ok := raw.([]any)
	if !ok || len(list) > 32 {
		return nil, false
	}
	out := make([]aclDenial, 0, len(list))
	for _, row := range list {
		m, ok := engineReplyFields(row)
		if !ok {
			return nil, false
		}
		cnt, _ := m["count"].(int64)
		at, _ := m["timestamp-last-updated"].(int64)
		reason, _ := m["reason"].(string)
		scope, _ := m["context"].(string)
		if cnt < 1 || at < 1 {
			return nil, false
		}
		if !slices.Contains([]string{"command", "key", "channel", "auth", "database", "tls-cert"}, reason) {
			reason = "unknown"
		}
		if !slices.Contains([]string{"script", "lua", "module", "multi", "toplevel"}, scope) {
			scope = "unknown"
		}
		out = append(out, aclDenial{cnt, at, reason, scope})
	}
	return out, true
}
func (a *apiServer) ACLLog(w http.ResponseWriter, r *http.Request) {
	if !a.engineRequest(w, r, nil, 0) {
		return
	}
	gid, e1 := strconv.Atoi(r.URL.Query().Get("group"))
	index, e2 := strconv.Atoi(r.URL.Query().Get("index"))
	snap, e := a.topom.readTopoSnapshot()
	if e1 != nil || e2 != nil || e != nil {
		a.writeError(w, fmt.Errorf("invalid ACL log target"))
		return
	}
	n, ok := getEngineNode(snap, gid, index)
	if !ok {
		a.writeError(w, fmt.Errorf("unknown ACL log target"))
		return
	}
	ctx, cancel := stdcontext.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	c, _, status := a.topom.openEngineNode(ctx, n)
	if c == nil {
		a.writeError(w, fmt.Errorf("ACL log %s", status))
		return
	}
	defer c.Close()
	raw, e := c.Do("ACL", "LOG", 32)
	if e != nil {
		a.writeError(w, fmt.Errorf("ACL log %s", diagnosticFailure(e)))
		return
	}
	v, ok := parseACLDenials(raw)
	if !ok {
		a.writeError(w, fmt.Errorf("invalid ACL log reply"))
		return
	}
	a.writeJSON(w, v)
}

func (s *Topom) currentACLInspection(topology string, revision, at int64) *aclInspection {
	v := s.aclInspection.Load()
	if v == nil || v.Revision != revision || v.Topology != topology || at-v.At > 150 || v.At > at+1 {
		return nil
	}
	return v
}
