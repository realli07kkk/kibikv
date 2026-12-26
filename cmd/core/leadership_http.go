package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/models/etcd"
	"github.com/realli07kkk/kibikv/pkg/ops"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/topom"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func problem(w http.ResponseWriter, status int, code string) {
	reply(w, status, map[string]string{"error": code})
}

func (n *CoreNode) nodeRequest(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodGet || r.URL.Path != r.URL.EscapedPath() || r.URL.RawQuery != "" {
		return false
	}
	switch r.URL.Path {
	case "/health/live", "/health/ready":
		if r.URL.Path == "/health/ready" && n.manifest.RebalanceMasters {
			w.Header().Set(placementHeader, placementProtocol)
			w.Header().Set(placementBootHeader, n.boot)
		}
		available := r.URL.Path == "/health/live" || n.routing.Load()
		if r.URL.Path == "/health/live" {
			for _, rt := range n.routes() {
				rt.mu.RLock()
				c := rt.election
				rt.mu.RUnlock()
				if c != nil && c.status.Load() != "control_changed" && time.Since(time.Unix(0, c.heartbeat.Load())) > max(30*time.Second, 4*c.plan.Limit()) {
					available = false
				}
			}
		}
		if available {
			w.WriteHeader(200)
		} else {
			w.WriteHeader(503)
		}
	case "/api/v1/clusters":
		if !n.routing.Load() {
			problem(w, 503, "routing_unavailable")
			return true
		}
		n.serveDirectory(w, r)
	default:
		return false
	}
	return true
}
func (n *CoreNode) leaderProbe(w http.ResponseWriter, name string) {
	if rt := n.routes()[name]; rt != nil {
		rt.mu.RLock()
		defer rt.mu.RUnlock()
		if rt.election != nil && rt.election.ready() || rt.topom != nil && rt.topom.IsOnline() {
			w.WriteHeader(200)
			return
		}
	}
	w.WriteHeader(503)
}

func (c *clusterElection) directoryChanged(w http.ResponseWriter, r *http.Request, err error) bool {
	if errors.Is(err, etcd.ErrControlChanged) {
		// 已加载的旧路由也可能刚刚被撤销。用各集群自身的只读权限核对身份和授权。
		lookup, stop := context.WithTimeout(r.Context(), time.Second)
		active, _, checkErr := c.control.Listed(lookup, 0, c.dynamic)
		stop()
		if checkErr == nil && !active {
			http.NotFound(w, r)
			return true
		}
		problem(w, 503, "directory_uncertain")
		return true
	}
	return false
}

func (c *clusterElection) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if consoleauth.CheckHeaders(r) != nil || r.URL.RawPath != "" || r.URL.Path != strings.TrimSuffix(r.URL.Path, "/") {
		problem(w, 400, "ambiguous_target")
		return
	}
	id, ok := c.verifier.Verify(r, time.Now())
	if ok && id.Role == consoleauth.HA {
		c.rejectedHA.Add(1)
	}
	if !ok || id.Role == consoleauth.HA {
		problem(w, 403, "forbidden")
		return
	}
	_, path := consoleauth.SplitClusterPath(r.URL.Path)
	auth := rpc.NewXAuth(c.plan.Name)
	hop := r.Header.Get(consoleauth.HopHeader)
	if strings.HasPrefix(path, "/api/v1/operations/") && r.Method == http.MethodGet {
		if hop != "" {
			problem(w, 409, "unexpected_hop")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		rec, err := c.data.Receipt(ctx, strings.TrimPrefix(path, "/api/v1/operations/"), id.User, id.Role)
		if c.directoryChanged(w, r, err) {
			return
		}
		if err != nil {
			operationError(w, err)
			return
		}
		c.revisions.note(rec.Revision)
		w.Header().Set("X-Kibikv-Revision", strconv.FormatInt(rec.Revision, 10))
		reply(w, 200, rec)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Second)
	observed, err := c.control.Observe(ctx)
	cancel()
	if c.directoryChanged(w, r, err) {
		return
	}
	overview := path == "/api/topom/leadership/overview/"+auth && r.Method == http.MethodGet
	if hop == "" && (path == "/api/topom/leadership/"+auth && r.Method == http.MethodGet || overview && (err != nil || observed.Term.Epoch == 0)) {
		c.leadershipStatus(w, observed, err)
		return
	}
	if err != nil {
		problem(w, 503, "leadership_uncertain")
		return
	}
	leader := observed.Term
	if leader.Epoch == 0 {
		problem(w, 503, "no_leader")
		return
	}
	if leader.NodeID != c.n.manifest.NodeID {
		if hop != "" {
			problem(w, 503, "not_leader")
			return
		}
		c.forward(w, r, leader)
		return
	}
	if hop != "" && !rpc.ConstantTimeCompareString(hop, c.verifier.Root.Hop(r, leader.NodeID, leader.Epoch)) {
		problem(w, 409, "invalid_hop")
		return
	}
	if overview {
		c.leadershipStatus(w, observed, nil)
		return
	}
	t := c.current.Load()
	if t == nil || !t.view.Load().Term.SameOwner(leader) || !t.valid() {
		problem(w, 503, "leadership_uncertain")
		return
	}
	if r.Method == http.MethodPut && id.Role == consoleauth.Proxy && path == "/api/topom/proxy/stopped/"+auth {
		ctx, cancel := context.WithTimeout(r.Context(), time.Second)
		defer cancel()
		if !t.enter(ctx) {
			problem(w, 503, "leadership_uncertain")
			return
		}
		defer t.leave()
		if !t.valid() || t.view.Load().Term != leader {
			problem(w, 503, "not_leader")
			return
		}
		snap, err := c.currentSnapshot(ctx, leader, 0)
		if err != nil {
			operationError(w, err)
			return
		}
		c.stopNotification(ctx, w, r, t, snap, id.User)
		return
	}
	if r.Method == http.MethodPut && path == "/api/topom/slot-move/"+auth {
		t.startSlotMove(w, r, id, leader)
		return
	}
	if c.plan.Work.Enabled && t.serveWork(w, r, id, leader, path, auth) {
		return
	}
	scoped := leader.Phase == models.Degraded && r.Method == http.MethodPut && strings.HasPrefix(path, "/api/topom/group/") && c.plan.MetadataWrites
	if !scoped && !t.ready() {
		problem(w, 503, "recovering")
		return
	}
	ctx, cancel = context.WithTimeout(r.Context(), min(c.plan.Limit(), 6*time.Second))
	defer cancel()
	if !t.enter(ctx) {
		problem(w, 503, "leadership_uncertain")
		return
	}
	defer t.leave()
	if (!scoped && !t.ready()) || !t.valid() || t.view.Load().Term != leader || t.top == nil {
		problem(w, 503, "not_leader")
		return
	}
	minRev, err := minimumRevision(r)
	if err != nil {
		problem(w, 400, "invalid_revision")
		return
	}
	snap, err := c.currentSnapshot(ctx, leader, minRev)
	if err != nil {
		operationError(w, err)
		return
	}
	refreshErr := t.top.Refresh(snap, leader)
	if scoped {
		var scopes *topom.LeaseScopes
		if !errors.As(refreshErr, &scopes) || !t.valid() || t.scopes.Load() == nil {
			problem(w, 409, "scope_blocked")
			return
		}
		t.write(ctx, w, r, id, leader, snap, path, auth, scopes)
		return
	}
	if err := refreshErr; err != nil {
		t.blocker.Store(err.Error())
		t.progressOK.Store(false)
		problem(w, 503, "recovering")
		return
	}
	if !t.ready() {
		problem(w, 503, "leadership_uncertain")
		return
	}
	t.appliedRevision(snap.Revision())
	w.Header().Set("X-Kibikv-Leader", c.plan.Nodes[leader.NodeID])
	w.Header().Set("X-Kibikv-Cluster-Id", leader.ID)
	w.Header().Set("X-Kibikv-Generation", strconv.FormatUint(leader.Generation, 10))
	w.Header().Set("X-Kibikv-Epoch", strconv.FormatInt(leader.Epoch, 10))
	w.Header().Set("X-Kibikv-Revision", strconv.FormatInt(snap.Revision(), 10))
	if (r.Method == http.MethodGet || r.Method == http.MethodHead) && safeRead(path, auth) {
		t.top.ServeHTTP(w, r)
		return
	}
	if r.Method != http.MethodPut {
		problem(w, 409, "scope_blocked")
		return
	}
	t.write(ctx, w, r, id, leader, snap, path, auth, nil)
}
func (c *clusterElection) stopNotification(ctx context.Context, w http.ResponseWriter, r *http.Request, t *tenure, snap *etcd.Snapshot, actor string) {
	var proof proxy.StopReceipt
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
	if err != nil || r.URL.RawQuery != "" {
		problem(w, 400, "invalid_body")
		return
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&proof) != nil || d.Decode(new(any)) != io.EOF || models.ValidateProduct(proof.Token) != nil {
		problem(w, 409, "invalid_stop_proof")
		return
	}
	p, err := models.NewStore(snap, c.plan.Name).LoadProxy(proof.Token, true)
	if err != nil || !proof.Matches(p) || proof.Epoch <= 0 || p.AdmissionEpoch != proof.Epoch || p.AdmissionDigest != proof.Digest {
		problem(w, 409, "stale_stop_proof")
		return
	}
	op := models.OperationReceipt{ClusterIdentity: c.plan.ClusterIdentity, ID: r.Header.Get(consoleauth.OperationHeader), Actor: actor, Role: consoleauth.Proxy, Digest: consoleauth.OperationDigest(r.Method, r.URL.RequestURI(), raw)}
	w.Header().Set(consoleauth.OperationHeader, op.ID)
	receipt, err := c.data.RecordProxyStop(ctx, t.view.Load().Term, snap, p, op, proof.Proof, t.valid)
	if errors.Is(err, models.ErrResultUnknown) {
		c.unknown.Add(1)
		w.Header().Set("X-Kibikv-Outcome", "unknown")
		t.progressOK.Store(false)
	}
	if err != nil {
		operationError(w, err)
		return
	}
	t.blocker.Store("proxy_stopped")
	t.progressOK.Store(false)
	c.revisions.note(receipt.Revision)
	w.Header().Set("X-Kibikv-Revision", strconv.FormatInt(receipt.Revision, 10))
	reply(w, 200, "OK")
}

func minimumRevision(r *http.Request) (int64, error) {
	header := r.Header.Get(consoleauth.RevisionHeader)
	values := r.URL.Query()["min_revision"]
	if len(values) > 0 {
		if header != "" || len(values) != 1 || values[0] == "" {
			return 0, etcd.ErrConflict
		}
		header = values[0]
	}
	if header == "" {
		return 0, nil
	}
	n, e := strconv.ParseInt(header, 10, 64)
	if e != nil || n < 0 {
		return 0, etcd.ErrConflict
	}
	return n, nil
}
func safeRead(path, auth string) bool {
	switch path {
	case "/topom", "/topom/model", "/topom/stats", "/topom/slots", "/api/topom/model":
		return true
	}
	for _, op := range []string{"xping", "stats", "topology", "slots", "health", "acl", "proxy/qps-limit"} {
		if path == "/api/topom/"+op+"/"+auth {
			return true
		}
	}
	return false
}
func (c *clusterElection) leadershipStatus(w http.ResponseWriter, v etcd.LeadershipView, err error) {
	status := map[string]any{"cluster_id": c.plan.ID, "generation": c.plan.Generation, "node_id": c.n.manifest.NodeID, "role": c.status.Load(), "sample_time": time.Now().UTC(), "source": "local", "stale": err != nil, "last_loss": c.loss.Load(), "confirmed": err == nil, "metadata_writes": c.plan.MetadataWrites, "write_ready": false, "leader_ready": false, "candidates": c.plan.Nodes}
	status["cluster_name"] = c.plan.Name
	peers := c.n.peers.read()
	status["candidate_ready"] = peers.readyAt(time.Now())
	status["rebalance_masters"] = c.n.manifest.RebalanceMasters
	status["placement_compatible"] = peers.canRelocate(c.plan.Nodes, time.Now())
	if placement := c.placement.Load(); placement != nil && err == nil && v.Term.Epoch == 0 {
		status["placement_version"] = placement.Version
		status["placement_target"] = placement.Targets[c.plan.ID]
		status["placement_blocked"] = placement.Targets == nil
		status["placement_reason"] = placement.Reason
		status["placement_message"] = conditionText[placement.Reason]
		status["placement_steps"] = placement.Steps
		if status["role"] == "capacity_exhausted" {
			if reason, ok := c.capacityReason.Load().(string); ok {
				status["reservation_reason"] = reason
				status["reservation_message"] = conditionText[reason]
				if reason == placementFull {
					status["reservation_message"] = "本节点剩余容量不足。请核对其他候选和完整试排结果。"
				}
			}
		}
	}
	status["directory_revision"] = c.control.DirectoryRevision()
	status["confirmed_revision"] = c.revisions.confirmed.Load()
	if c.n.catalog.client != nil {
		status["catalog_observed_revision"] = c.n.catalog.high.Load()
		status["catalog_applied_revision"] = c.n.routeView().revision
	}
	status["renew_deadline_ms"] = c.plan.Deadline * 1000
	status["shared_tasks"] = c.plan.Work.Enabled
	status["online_slot_moves"] = c.plan.OnlineSlotMoves
	status["failover_mode"] = c.plan.Failover.EffectiveMode()
	if err == nil {
		status["maintenance_node"] = v.Maintenance
		if v.Term.Epoch > 0 {
			ctx, cancel := context.WithTimeout(c.ctx, 500*time.Millisecond)
			history, historyErr := c.control.History(ctx, v.Term)
			cancel()
			status["history_unavailable"] = historyErr != nil
			if historyErr == nil {
				status["history"] = history
			}
		}
		status["leader"] = v.Term
		status["revision"] = v.Revision
	}
	t := c.current.Load()
	if t != nil && err == nil && t.view.Load().Term == v.Term {
		status["applied_revision"] = t.applied.Load()
		status["blocked"] = t.blocker.Load()
		status["blocked_scopes"] = t.scopes.Load()
		status["draining"] = t.draining.Load()
		if elapsed := t.recoveryTime.Load(); elapsed > 0 {
			status["recovery_ms"] = time.Duration(elapsed).Milliseconds()
		}
		status["failover"] = t.ha.Status()
		status["lease_age_ms"] = t.age(&t.lastLease).Milliseconds()
		status["ownership_age_ms"] = t.age(&t.lastKV).Milliseconds()
		status["progress_age_ms"] = t.age(&t.lastProgress).Milliseconds()
		if t.reportReady() && v.Term == t.view.Load().Term && t == c.current.Load() {
			status["leader_ready"] = true
			status["write_ready"] = t.metadataReady()
		}
	}
	checks := c.conditions(v, err, t, peers, time.Now(), status["leader_ready"] == true, status["write_ready"] == true)
	status["conditions"] = checks
	status["features"] = c.featureStatus(status["leader_ready"] == true, status["write_ready"] == true, status["draining"] == true, status["placement_compatible"] == true, checks)
	reply(w, 200, status)
}

func (c *clusterElection) forward(w http.ResponseWriter, r *http.Request, leader models.Term) {
	addr := c.plan.Nodes[leader.NodeID]
	if addr == "" {
		problem(w, 503, "untrusted_target")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	out := r.Clone(ctx)
	out.RequestURI = ""
	out.URL.Scheme = "http"
	if c.n.tls != nil {
		out.URL.Scheme = "https"
	}
	out.URL.Host = addr
	out.Header = make(http.Header)
	for _, k := range []string{consoleauth.Header, consoleauth.OperationHeader, consoleauth.RevisionHeader, "Content-Type", "X-Kibikv-HTTP-Errors"} {
		if v := r.Header.Get(k); v != "" {
			out.Header.Set(k, v)
		}
	}
	out.Header.Set(consoleauth.HopHeader, c.verifier.Root.Hop(r, leader.NodeID, leader.Epoch))
	c.forwards.Add(1)
	resp, err := c.transport.RoundTrip(out)
	if err != nil {
		if r.Method != http.MethodGet {
			c.unknown.Add(1)
			w.Header().Set("X-Kibikv-Outcome", "unknown")
			w.Header().Set(consoleauth.OperationHeader, r.Header.Get(consoleauth.OperationHeader))
		}
		problem(w, 503, "forward_failed")
		return
	}
	defer resp.Body.Close()
	for k, v := range resp.Header {
		w.Header()[k] = v
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

func (t *tenure) write(ctx context.Context, w http.ResponseWriter, r *http.Request, id consoleauth.Identity, term models.Term, snap *etcd.Snapshot, path, auth string, scopes *topom.LeaseScopes) {
	c := t.controller
	if f, err := snap.Failover(); err != nil || f != nil {
		problem(w, 409, "failover_pending")
		return
	}
	op := models.OperationReceipt{ClusterIdentity: c.plan.ClusterIdentity, Actor: id.User, Role: id.Role, ID: r.Header.Get(consoleauth.OperationHeader)}
	if op.ID == "" {
		problem(w, 409, "operation_id_required")
		return
	}
	w.Header().Set(consoleauth.OperationHeader, op.ID)
	raw, err := io.ReadAll(r.Body)
	if err != nil || r.URL.RawQuery != "" {
		problem(w, 400, "invalid_body")
		return
	}
	op.Digest = consoleauth.OperationDigest(r.Method, r.URL.RequestURI(), raw)
	var gid int
	switch {
	case path == "/api/topom/leadership/step-down/"+auth:
		var body struct {
			Expected int64 `json:"expected_epoch"`
			Confirm  bool  `json:"confirm"`
		}
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&body) != nil || decoder.Decode(new(any)) != io.EOF || !body.Confirm || body.Expected != term.Epoch || (id.Role != consoleauth.Admin && id.Role != consoleauth.CLI) {
			problem(w, 409, "epoch_mismatch")
			return
		}
		op.Action = "step-down"

	case strings.HasPrefix(path, "/api/topom/group/"):
		parts := strings.Split(path, "/")
		if len(parts) != 7 || parts[5] != auth || (parts[4] != "create" && parts[4] != "remove") || r.ContentLength != 0 || r.URL.RawQuery != "" {
			problem(w, 409, "scope_blocked")
			return
		}
		n, err := strconv.Atoi(parts[6])
		if err != nil || strconv.Itoa(n) != parts[6] {
			problem(w, 400, "bad_group")
			return
		}
		gid = n
		op.Action = "group/" + parts[4]

	default:
		problem(w, 409, "scope_blocked")
		return
	}
	valid := t.ready
	if scopes != nil {
		valid = func() bool {
			return t.valid() && t.progressOK.Load() && t.age(&t.lastProgress) < 2*c.plan.Interval() && t.view.Load().Term == term && scopes.AllowsEmptyGroup(gid) && t.scopes.Load().AllowsEmptyGroup(gid)
		}
		if !valid() {
			problem(w, 409, "scope_blocked")
			return
		}
	}
	rec, err := c.data.Submit(ctx, term, snap, op, gid, valid)
	if err != nil {
		if errors.Is(err, models.ErrResultUnknown) {
			c.unknown.Add(1)
			w.Header().Set("X-Kibikv-Outcome", "unknown")
			t.progressOK.Store(false)
		}
		operationError(w, err)
		return
	}
	if op.Action == "step-down" {
		if rec.State != "committed" {
			w.Header().Set("X-Kibikv-Outcome", "unknown")
			problem(w, 503, "handoff_"+rec.State)
			return
		}
		if rec.Epoch == term.Epoch {
			t.cancel(errors.New("step_down"))
		}
	}
	c.revisions.note(rec.Revision)
	w.Header().Set("X-Kibikv-Revision", strconv.FormatInt(rec.Revision, 10))
	reply(w, 200, "OK")
}

func operationError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ops.ErrWorkFull):
		problem(w, 409, "task_capacity_exhausted")
	case errors.Is(err, ops.ErrWorkConflict):
		problem(w, 409, "task_conflict")
	case errors.Is(err, ops.ErrInvalidWork):
		problem(w, 400, "invalid_task")
	case errors.Is(err, etcd.ErrNoReceipt):
		problem(w, 404, "not_found")
	case errors.Is(err, etcd.ErrExpired):
		problem(w, 409, "operation_expired")
	case errors.Is(err, etcd.ErrUnsafe):
		problem(w, 409, "scope_blocked")
	case errors.Is(err, etcd.ErrConflict):
		problem(w, 409, "operation_conflict")
	case errors.Is(err, etcd.ErrStaleRead):
		problem(w, 503, "revision_unavailable")
	case errors.Is(err, models.ErrResultUnknown):
		problem(w, 503, "outcome_unknown")
	default:
		problem(w, 503, "leadership_uncertain")
	}
}
