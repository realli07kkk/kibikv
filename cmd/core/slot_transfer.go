package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/failover"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/models/etcd"
	"github.com/realli07kkk/kibikv/pkg/utils/httpx"
	"github.com/realli07kkk/kibikv/pkg/utils/log"
)

type slotMoveMetrics struct {
	done, aborted, review, cleanup atomic.Int64
}

type slotMoveRequest struct {
	Slot    *int  `json:"slot"`
	From    int   `json:"from"`
	To      int   `json:"to"`
	Epoch   int64 `json:"expected_epoch"`
	Confirm bool  `json:"confirm"`
}

func (t *tenure) startSlotMove(w http.ResponseWriter, r *http.Request, id consoleauth.Identity, term models.Term) {
	c := t.controller
	if id.Role != consoleauth.Admin && id.Role != consoleauth.CLI {
		problem(w, 403, "forbidden")
		return
	}
	if !c.plan.OnlineSlotMoves || !c.plan.MetadataWrites {
		c.rejected.disabledMove.Add(1)
		problem(w, 409, "slot_move_disabled")
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
	var req slotMoveRequest
	if err != nil || r.URL.RawQuery != "" || httpx.DecodeStrictJSON(raw, &req) != nil || !req.Confirm || req.Slot == nil || *req.Slot < 0 || *req.Slot >= models.MaxSlotNum ||
		req.From < 1 || req.From > models.MaxGroupId || req.To < 1 || req.To > models.MaxGroupId || req.From == req.To {
		problem(w, 400, "invalid_slot_move")
		return
	}
	op := models.OperationReceipt{ClusterIdentity: term.ClusterIdentity, ID: r.Header.Get(consoleauth.OperationHeader), Actor: id.User, Role: id.Role, Action: "slot-move", Digest: consoleauth.OperationDigest(r.Method, r.URL.RequestURI(), raw)}
	if op.ID == "" {
		problem(w, 409, "operation_id_required")
		return
	}
	w.Header().Set(consoleauth.OperationHeader, op.ID)
	respond := func(rec models.OperationReceipt) {
		c.revisions.note(rec.Revision)
		w.Header().Set("X-Kibikv-Revision", strconv.FormatInt(rec.Revision, 10))
		reply(w, 200, rec)
	}
	ctx, cancel := context.WithTimeout(r.Context(), min(6*time.Second, c.plan.Limit()))
	defer cancel()
	if rec, err := c.data.Receipt(ctx, op.ID, id.User, id.Role); err == nil {
		if rec.Action != op.Action || rec.Digest != op.Digest {
			operationError(w, etcd.ErrConflict)
			return
		}
		respond(rec)
		return
	} else if !errors.Is(err, etcd.ErrNoReceipt) {
		operationError(w, err)
		return
	}
	if req.Epoch != term.Epoch {
		problem(w, 409, "epoch_mismatch")
		return
	}
	if !t.ready() || !t.enter(ctx) {
		problem(w, 503, "recovering")
		return
	}
	started := false
	defer func() {
		if !started {
			t.leave()
		}
	}()
	valid := func() bool { return t.valid() && t.view.Load().Term == term }
	if !valid() || !t.ready() || !t.metadataReady() || t.top == nil {
		operationError(w, etcd.ErrUnsafe)
		return
	}
	rev, err := minimumRevision(r)
	if err != nil {
		problem(w, 400, "invalid_revision")
		return
	}
	snap, err := c.currentSnapshot(ctx, term, rev)
	if err != nil {
		operationError(w, err)
		return
	}
	if t.top.Refresh(snap, term) != nil {
		operationError(w, etcd.ErrUnsafe)
		return
	}
	m, err := t.top.PlanSlotMove(ctx, term, op.ID, *req.Slot, req.From, req.To)
	if err != nil {
		c.rejected.move.Add(1)
		problem(w, 409, "slot_move_preflight")
		return
	}
	m.Databases, err = failover.CheckSlotPeers(ctx, m, c.config.BackendAuthIdentity())
	if err != nil {
		if errors.Is(err, failover.ErrOccupiedTarget) {
			c.rejected.occupied.Add(1)
			problem(w, 409, "slot_target_not_empty")
		} else {
			c.rejected.peer.Add(1)
			problem(w, 409, "slot_peer_unverified")
		}
		return
	}
	l, err := c.data.StartSlotTransfer(ctx, snap, m, op, valid)
	if err != nil {
		if errors.Is(err, models.ErrResultUnknown) {
			c.unknown.Add(1)
			w.Header().Set("X-Kibikv-Outcome", "unknown")
			t.progressOK.Store(false)
		}
		operationError(w, err)
		return
	}
	// 受理后不再依赖 HTTP 连接。交给受当前租约监督的执行者，退出前一定归还管理许可。
	rec := l.Receipt()
	t.blocker.Store("slot_move_in_progress")
	t.progress()
	started = true
	go t.runSlotMove(l, m)
	respond(rec)
}

func (t *tenure) runSlotMove(l *etcd.SlotTransfer, m models.SlotMove) {
	defer t.leave()
	ctx, cancel := context.WithTimeout(t.ctx, max(30*time.Second, 6*t.controller.plan.Limit()))
	defer cancel()
	stats := &t.controller.moves
	err := t.transferSlot(ctx, l, m)
	if err == nil {
		stats.done.Add(1)
		t.blocker.Store("")
		t.progress()
		return
	}
	if errors.Is(err, models.ErrResultUnknown) {
		t.controller.unknown.Add(1)
	}
	aborted := false
	defer func() {
		if aborted {
			stats.aborted.Add(1)
		} else {
			stats.review.Add(1)
		}
	}()
	t.blocker.Store("migration_review_required")
	t.progressOK.Store(false)
	if !t.valid() {
		return
	}
	next := models.MoveReview
	if l.Permit().Phase == models.MoveCopy {
		next = models.MoveAbort
	}
	check, stop := context.WithTimeout(t.ctx, time.Second)
	defer stop()
	if l.Advance(check, next, nil, "", 0) == nil && next == models.MoveAbort {
		aborted = true
		t.blocker.Store("")
		t.progress()
	}
}

// 每个阶段向完整参与集合派发。部分成功只能留下待核对状态，不能投票绕过失联入口。
func (t *tenure) confirmEntries(ctx context.Context, l *etcd.SlotTransfer, m models.SlotMove) ([]string, error) {
	if err := l.Check(ctx); err != nil {
		return nil, err
	}
	q := l.Permit()
	results := make([]error, len(m.Entries))
	phase, cancel := context.WithTimeout(ctx, time.Duration(t.controller.plan.DrainTimeout)*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for i, entry := range m.Entries {
		wg.Go(func() { results[i] = t.top.ApplySlotMove(phase, m.Term, entry, q) })
	}
	wg.Wait()
	confirmed := make([]string, 0, len(m.Entries))
	for i, err := range results {
		if err == nil {
			confirmed = append(confirmed, m.Entries[i].Token)
		}
	}
	if len(confirmed) != len(m.Entries) {
		if q.Phase != models.MoveCopy {
			_ = l.Advance(ctx, models.MoveReview, confirmed, "", 0)
		}
		return nil, failover.ErrMigrationPending
	}
	return confirmed, nil
}

func (t *tenure) transferSlot(ctx context.Context, l *etcd.SlotTransfer, m models.SlotMove) error {
	image := failover.NewSlotImage(m, t.controller.config.BackendAuthIdentity(), l.Check, t.progress)
	defer image.Close()
	advance := func(next string, entries []string, digest string, keys int) error {
		if err := l.Advance(ctx, next, entries, digest, keys); err != nil {
			return err
		}
		t.progress()
		return nil
	}
	entries, err := t.confirmEntries(ctx, l, m)
	if err != nil {
		return err
	}
	if err = image.Copy(ctx); err != nil {
		return err
	}
	if err = advance(models.MoveFreeze, entries, "", 0); err != nil {
		return err
	}
	entries, err = t.confirmEntries(ctx, l, m)
	if err != nil {
		return err
	}
	digest, keys, err := image.Seal(ctx)
	if err != nil {
		return err
	}
	if err = advance(models.MoveRestore, entries, digest, keys); err != nil {
		return err
	}
	if err = image.Restore(ctx); err != nil {
		return err
	}
	if err = advance(models.MoveStage, nil, digest, keys); err != nil {
		return err
	}
	entries, err = t.confirmEntries(ctx, l, m)
	if err != nil {
		return err
	}
	dir := filepath.Join(t.controller.config.DataMigrationWorkspace, "slot-moves")
	if err = privateDir(dir); err != nil {
		return err
	}
	if err = image.Save(ctx, dir); err != nil {
		return err
	}
	if err = advance(models.MoveClean, entries, digest, keys); err != nil {
		return err
	}
	if err = image.Clean(ctx); err != nil {
		return err
	}
	if err = advance(models.MovePublish, nil, digest, keys); err != nil {
		return err
	}
	entries, err = t.confirmEntries(ctx, l, m)
	if err != nil {
		return err
	}
	if err = image.CheckTarget(ctx); err != nil {
		return err
	}
	if err = advance(models.MoveDone, entries, digest, keys); err != nil {
		return err
	}
	if err = image.RemoveCopy(); err != nil {
		t.controller.moves.cleanup.Add(1)
		log.Warnf("slot move %s: local recovery copy retained", m.ID)
	}
	return nil
}
