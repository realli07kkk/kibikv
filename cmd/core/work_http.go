package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/realli07kkk/kibikv/pkg/backup"
	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/models/etcd"
	"github.com/realli07kkk/kibikv/pkg/ops"
	"github.com/realli07kkk/kibikv/pkg/topom"
	"github.com/realli07kkk/kibikv/pkg/utils/httpx"
)

// 诊断和原证据核对须能在 recovery_only 工作，不能先要求所有旧记录都已处理。
func (t *tenure) serveWork(w http.ResponseWriter, r *http.Request, id consoleauth.Identity, term models.Term, path, auth string) bool {
	tasks, recovery, ack, audit := "/api/topom/tasks/"+auth, "/api/topom/recovery/"+auth, "/api/topom/recovery/ack/"+auth, "/api/topom/audit/operations/"+auth
	read := r.Method == http.MethodGet
	if read && strings.HasPrefix(path, "/api/topom/tasks/archive/"+auth+"/") {
		t.checkArchive(w, r, term, strings.TrimPrefix(path, "/api/topom/tasks/archive/"+auth+"/"))
		return true
	}
	if !(read && (path == tasks || path == recovery || path == audit) || r.Method == http.MethodPut && (path == tasks || path == ack)) {
		return false
	}
	if !read && id.Role != consoleauth.Admin && id.Role != consoleauth.CLI {
		problem(w, 403, "forbidden")
		return true
	}
	c := t.controller
	ctx, cancel := context.WithTimeout(r.Context(), min(c.plan.Limit(), 5*time.Second))
	defer cancel()
	if !t.enter(ctx) {
		problem(w, 503, "leadership_uncertain")
		return true
	}
	defer t.leave()
	valid := func() bool { return t.valid() && t.view.Load().Term == term }
	if !valid() || term.Phase != models.Ready && term.Phase != models.RecoveryOnly && term.Phase != models.Degraded {
		problem(w, 503, "recovering")
		return true
	}
	lower, err := minimumRevision(r)
	if err != nil || !read && r.URL.RawQuery != "" {
		problem(w, 400, "invalid_revision")
		return true
	}
	snap, err := c.currentSnapshot(ctx, term, lower)
	if err != nil {
		operationError(w, err)
		return true
	}
	shared, err := snap.Work()
	if err != nil {
		operationError(w, err)
		return true
	}
	w.Header().Set("X-Kibikv-Leader", c.plan.Nodes[term.NodeID])
	w.Header().Set("X-Kibikv-Cluster-Id", term.ID)
	w.Header().Set("X-Kibikv-Generation", strconv.FormatUint(term.Generation, 10))
	w.Header().Set("X-Kibikv-Epoch", strconv.FormatInt(term.Epoch, 10))
	w.Header().Set("X-Kibikv-Revision", strconv.FormatInt(snap.Revision(), 10))
	if read {
		if !valid() {
			problem(w, 503, "leadership_uncertain")
			return true
		}
		switch path {
		case tasks:
			replyTasks(w, term, c.plan.Work, snap, shared, !t.ready() || snapBlocked(snap, term))
		case recovery:
			replyRecovery(w, term, c.plan.Work.Parallel, snap, shared)
		case audit:
			reply(w, 200, map[string]any{"cluster_id": term.ID, "generation": term.Generation, "events": shared.Audit, "sequence": shared.Sequence, "truncated": shared.Sequence > int64(len(shared.Audit))})
		}
		return true
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 32<<10))
	op := models.OperationReceipt{ClusterIdentity: term.ClusterIdentity, Actor: id.User, Role: id.Role, ID: r.Header.Get(consoleauth.OperationHeader)}
	if err != nil || op.ID == "" {
		problem(w, 400, "operation_id_and_body_required")
		return true
	}
	w.Header().Set(consoleauth.OperationHeader, op.ID)
	op.Digest = consoleauth.OperationDigest(r.Method, r.URL.RequestURI(), raw)
	var result models.OperationReceipt
	if path == ack {
		var x topom.RecoveryAck
		if httpx.DecodeStrictJSON(raw, &x) != nil {
			problem(w, 400, "invalid_ack")
			return true
		}
		op.Action = "recovery/ack"
		result, err = c.data.ReviewOperation(ctx, term, snap, op, x.ID, x.Epoch, x.Version, valid)
	} else {
		var x ops.SharedChange
		if httpx.DecodeStrictJSON(raw, &x) != nil {
			problem(w, 400, "invalid_task")
			return true
		}
		if x.Action != "ack" && x.Action != "cancel" && (!t.ready() || snapBlocked(snap, term) || t.top == nil || t.top.Refresh(snap, term) != nil) {
			c.rejected.task.Add(1)
			problem(w, 409, "scope_blocked")
			return true
		}
		op.Action = "tasks/" + x.Action
		result, err = c.data.ChangeTask(ctx, term, snap, op, x, valid)
	}
	if err != nil {
		if errors.Is(err, models.ErrResultUnknown) {
			c.unknown.Add(1)
			w.Header().Set("X-Kibikv-Outcome", "unknown")
		}
		if errors.Is(err, ops.ErrWorkConflict) {
			c.rejected.conflict.Add(1)
		}
		if errors.Is(err, ops.ErrWorkFull) {
			c.workStats.refused.Add(1)
		}
		operationError(w, err)
		return true
	}
	c.revisions.note(result.Revision)
	w.Header().Set("X-Kibikv-Revision", strconv.FormatInt(result.Revision, 10))
	if path == tasks {
		// 写请求只返回定长字段的受理结果，列表按确认版本另读。唤醒一次调度检查。
		if last := t.work.Load(); last != nil {
			sample := *last
			sample.due = 1
			t.work.Store(&sample)
		}
		reply(w, 200, result)
		return true
	}
	reply(w, 200, "OK")
	return true
}

func replyTasks(w http.ResponseWriter, t models.Term, policy models.WorkPolicy, snap *etcd.Snapshot, work *ops.Shared, restricted bool) {
	type target struct {
		Token   string `json:"token"`
		Address string `json:"address"`
	}
	list, err := models.NewStore(snap, t.Name).ListProxy()
	if err != nil {
		problem(w, 503, "inventory_unavailable")
		return
	}
	var targets []target
	for _, p := range models.SortProxy(list) {
		targets = append(targets, target{p.Token, p.ProxyAddr})
	}
	reply(w, 200, struct {
		*ops.SharedReport
		Proxies    []target          `json:"proxies"`
		Policies   map[string]any    `json:"policies"`
		Policy     models.WorkPolicy `json:"policy"`
		Restricted bool              `json:"restricted"`
		Epoch      int64             `json:"epoch"`
	}{work.Report(t, policy.Parallel), targets, map[string]any{}, policy, restricted, t.Epoch})
}

func replyRecovery(w http.ResponseWriter, t models.Term, limit int, snap *etcd.Snapshot, work *ops.Shared) {
	ledger, err := snap.Operations()
	if err != nil {
		operationError(w, err)
		return
	}
	v := topom.RecoveryView{Epoch: t.Epoch, Owner: true, Sampled: time.Now().Unix(), Operations: ledger, Shared: work.Report(t, limit), Restrictions: ledger.Restrictions(t.Epoch)}
	for _, r := range v.Restrictions {
		v.Review = append(v.Review, r.ID)
	}
	if err := v.LoadLeaseInventory(snap, t.Name); err != nil {
		problem(w, 503, "inventory_unavailable")
		return
	}
	reply(w, 200, v)
}

// 文件可能很大，不在控制面写入临界区做哈希，也不把路径作为参数。
func (t *tenure) checkArchive(w http.ResponseWriter, r *http.Request, term models.Term, id string) {
	c := t.controller
	if !c.plan.Work.Archive || term.Phase != models.Ready && term.Phase != models.RecoveryOnly && term.Phase != models.Degraded || !t.valid() || t.view.Load().Term != term {
		problem(w, 409, "scope_blocked")
		return
	}
	if !t.checkingArchive.CompareAndSwap(false, true) {
		problem(w, 429, "archive_check_busy")
		return
	}
	defer t.checkingArchive.Store(false)
	ctx, stop := context.WithTimeout(r.Context(), 25*time.Second)
	defer stop()
	minRev, err := minimumRevision(r)
	if err != nil {
		problem(w, 400, "invalid_revision")
		return
	}
	snap, err := c.currentSnapshot(ctx, term, minRev)
	if err != nil {
		operationError(w, err)
		return
	}
	work, err := snap.Work()
	if err != nil {
		operationError(w, err)
		return
	}
	for _, run := range work.Runs {
		if run.Artifact == nil || run.Artifact.ID != id {
			continue
		}
		state := "origin_only"
		if run.Node == term.NodeID {
			state = "unverified"
			if backup.VerifyManaged(ctx, c.config.Options, term.Name, id, run.Artifact.Digest) {
				state = "verified"
			}
		}
		if !t.valid() || t.view.Load().Term != term || ctx.Err() != nil {
			problem(w, 503, "verification_incomplete")
			return
		}
		w.Header().Set("X-Kibikv-Revision", strconv.FormatInt(snap.Revision(), 10))
		reply(w, 200, map[string]any{"archive_id": id, "node": run.Node, "file_status": state, "scheduled_at": run.At})
		return
	}
	problem(w, 404, "archive_not_found")
}
