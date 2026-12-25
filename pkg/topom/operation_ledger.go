package topom

import (
	stdcontext "context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/ops"
)

// 操作记录和路由下发各自串行。此锁下不进入 Topom.mu、队列锁、作业锁或拓扑写锁。
// 只保存经过筛选的最小意图和回执，原有 tasks.json、jobs.json、日志及备份仍按原约定管理。
func (s *Topom) loadOperations() error {
	data, err := s.store.Client().Read(models.OperationsPath(s.config.ProductName), false)
	if err != nil {
		return err
	}
	l := &ops.Ledger{Entries: map[string]ops.Operation{}}
	if data != nil {
		if err := json.Unmarshal(data, l); err != nil {
			return fmt.Errorf("invalid operation ledger: %w", err)
		}
		if err := l.Validate(); err != nil {
			return err
		}
	}
	s.operations.Store(l)
	s.operationsUncertain.Store(false)
	return nil
}

func (s *Topom) updateOperation(id, kind string, change func(*ops.Operation) error) error {
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	if s.operationsUncertain.Load() {
		if err := s.loadOperations(); err != nil {
			return err
		}
	}
	l := s.operations.Load()
	epoch := s.lockRevision.Load()
	if l == nil || epoch <= 0 {
		return ErrNotOnline
	}
	r, ok := l.Entries[id]
	now := time.Now().Unix()
	if !ok {
		r = ops.Operation{ID: id, Kind: kind, Created: now, Epoch: epoch, Outcome: ops.NotSent}
		if s.model != nil {
			r.OriginNode, r.OriginBoot = s.model.AdminAddr, s.model.OwnerID
		}
	} else if r.Kind != kind {
		return ops.ErrIntentMismatch
	}
	if err := change(&r); err != nil {
		return err
	}
	if r.State == ops.Closed {
		r.ReviewedEpoch = epoch
	} else {
		r.Epoch = epoch
	}
	r.Updated = now
	r.Version++
	next, err := l.With(r)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(next)
	if err != nil {
		return err
	}
	if err := s.store.Client().Update(models.OperationsPath(s.config.ProductName), raw); err != nil {
		s.operationsUncertain.Store(true)
		return fmt.Errorf("record operation %s: %w", id, err)
	}
	s.operations.Store(next)
	return nil
}

func (s *Topom) recordTask(t ops.Task) error {
	err := s.updateOperation(t.ID, t.Kind, func(r *ops.Operation) error {
		if t.Recorded && r.Version == 0 {
			return ops.ErrIntentMismatch
		}
		if r.Version != 0 && (r.Policy != t.Policy || r.Revision != t.Revision || r.Plan != t.Plan || r.Digest != t.Digest || !slices.Equal(r.Targets, t.Targets)) {
			return ops.ErrIntentMismatch
		}
		switch t.State {
		case ops.Queued:
			if r.Version > 0 && (t.Attempt == 0 || r.Attempt != t.Attempt || r.State != ops.Failed || r.Outcome == ops.Unknown) {
				return ops.ErrIntentMismatch
			}
			r.Outcome = ops.NotSent
		case ops.Running:
			// 接管后可以领取有本地完整定义的未执行任务，不能重放已在另一主机启动的动作。
			if r.Version > 0 && (r.State != ops.Queued || r.Outcome != ops.NotSent || t.Attempt != r.Attempt+1) {
				return ops.ErrIntentMismatch
			}
			if s.operations.Load().Conflicts(t) {
				return ops.ErrTargetBusy
			}
			r.Confirmed, r.Stage, r.Target, r.StepDigest = 0, "", "", ""
			r.Outcome = ops.NotSent
		case ops.Closed:
			// 本地核对不能重写已经归档、来自其他尝试或已确认结束的外部记录。
			if r.Version > 0 && (t.Attempt != r.Attempt || r.State != ops.Review && r.State != ops.Running && r.State != ops.Canceling) {
				return ops.ErrIntentMismatch
			}
			if r.Version == 0 {
				r.Outcome = ops.Unknown
			}
			r.StopReason = "operator_reviewed"
		default:
			// 只允许取消未启动的本地排队项，或结束本次持锁期间领取的同一次尝试。
			queuedCancel := t.State == ops.Canceled && r.State == ops.Queued && r.Outcome == ops.NotSent
			running := r.Epoch == s.lockRevision.Load() && (r.State == ops.Running || r.State == ops.Canceling)
			if r.Version > 0 && (r.Attempt != t.Attempt || !queuedCancel && !running) {
				return ops.ErrIntentMismatch
			}
			if t.State == ops.Succeeded {
				r.Outcome = ops.Confirmed
				r.Confirmed = len(t.Targets)
			}
		}
		r.Attempt, r.State = t.Attempt, t.State
		r.Policy, r.Revision, r.Digest, r.Plan = t.Policy, t.Revision, t.Digest, t.Plan
		r.Targets = slices.Clone(t.Targets)
		return nil
	})
	if err == ops.ErrIntentMismatch && t.State == ops.Closed {
		// 旧任务可从本机归档。对应的操作记录若不一致，须在“接管后待核对事项”中按原锁版本和记录版本单独核对。
		return nil
	}
	return err
}

// 前置记录使用 unknown，覆盖送达后进程退出的窗口。只有具体步骤返回确认才能推进进度。
func (s *Topom) recordTaskStep(ctx stdcontext.Context, kind, token, phase, proof string, complete bool) error {
	id := ops.ExecutionID(ctx)
	if id == "" {
		return nil
	} // 直接调用的旧内部接口没有队列任务。
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.updateOperation(id, kind, func(r *ops.Operation) error {
		if r.Epoch != s.lockRevision.Load() || r.State != ops.Running || r.Confirmed >= len(r.Targets) || r.Targets[r.Confirmed] != token {
			return fmt.Errorf("task changed or stopped")
		}
		r.Stage, r.Target, r.StepDigest = phase, token, proof
		r.Outcome = ops.Unknown
		if complete {
			r.Outcome = ops.Confirmed
			if phase == "published" || phase == "verified" {
				r.Confirmed++
			}
		}
		return nil
	})
}
