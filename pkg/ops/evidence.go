package ops

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
)

var (
	ErrIntentMismatch = errors.New("operation already exists or no longer matches the queued intent")
	ErrTargetBusy     = errors.New("target has an unresolved operation")
)

// Operation 是接管时使用的必要记录，不包含任务正文、用户输入的日志、文件路径或凭据。
// Targets 按执行顺序排列。Confirmed 只涵盖明确收到最终确认的前缀，未确认的外部动作不得自动重放。
type Operation struct {
	OriginNode    string   `json:"origin_node,omitempty"`
	OriginBoot    string   `json:"origin_boot,omitempty"`
	ReviewedEpoch int64    `json:"reviewed_epoch,omitempty"`
	ID            string   `json:"id"`
	Kind          string   `json:"kind"`
	Epoch         int64    `json:"epoch"`
	Version       int64    `json:"version"`
	Attempt       int      `json:"attempt,omitempty"`
	State         string   `json:"state"`
	Stage         string   `json:"stage,omitempty"`
	Outcome       string   `json:"outcome"`
	Updated       int64    `json:"updated_unix"`
	Created       int64    `json:"created_unix"`
	Targets       []string `json:"targets,omitempty"`
	Target        string   `json:"current_target,omitempty"`
	Confirmed     int      `json:"confirmed,omitempty"`
	Policy        string   `json:"policy,omitempty"`
	Revision      int64    `json:"policy_revision,omitempty"`
	Digest        string   `json:"digest,omitempty"`
	Plan          string   `json:"plan_digest,omitempty"`
	StepDigest    string   `json:"step_digest,omitempty"`
	Group         int      `json:"group,omitempty"`
	WorkerPID     int      `json:"worker_pid,omitempty"`
	Reads         uint64   `json:"reads,omitempty"`
	Writes        uint64   `json:"writes,omitempty"`
	StopReason    string   `json:"stop_reason,omitempty"`
}

const (
	Migration = "data-migration"
	PITR      = "pitr"
	NotSent   = "not_sent"
	Unknown   = "unknown"
	Confirmed = "confirmed"
)

type Ledger struct {
	Revision int64                `json:"revision"`
	Entries  map[string]Operation `json:"entries"`
}

func (r Operation) NeedsReview(epoch int64) bool {
	if r.State == Closed {
		return false
	}
	return r.State == Review || r.Outcome == Unknown || r.Epoch != epoch && active(r.State)
}

// Conflicts 保持原队列的目标互斥规则，覆盖换机后本地没有原任务定义的窗口。
// 仅登记但从未开始的项目不占执行名额。归档原结果可以仍是 unknown。
func (l *Ledger) Conflicts(t Task) bool {
	for id, r := range l.Entries {
		if id == t.ID || r.State == Closed || (r.Kind != Publish && r.Kind != Rollout) {
			continue
		}
		if r.State != Running && r.State != Canceling && r.State != Review && r.Outcome != Unknown {
			continue
		}
		if conflictTargets(r.Kind, r.Targets, t) {
			return true
		}
	}
	return false
}

func (l *Ledger) Validate() error {
	if l == nil || l.Revision < 1 || len(l.Entries) == 0 || len(l.Entries) > maxJobs {
		return fmt.Errorf("invalid operation ledger")
	}
	for k, r := range l.Entries {
		if k != r.ID || !idRE.MatchString(k) || r.Epoch <= 0 || r.Version < 1 || r.Updated <= 0 || r.Created <= 0 ||
			!slices.Contains([]string{Publish, Rollout, Migration, PITR}, r.Kind) ||
			!slices.Contains([]string{Queued, Running, Canceling, Review, Failed, Succeeded, Canceled, Closed}, r.State) ||
			!slices.Contains([]string{NotSent, Unknown, Confirmed}, r.Outcome) ||
			r.Confirmed < 0 || r.Confirmed > len(r.Targets) || len(r.Targets) > 128 || r.WorkerPID < 0 ||
			r.Target != "" && !slices.Contains(r.Targets, r.Target) {
			return fmt.Errorf("invalid operation record")
		}
		if r.Kind == Publish || r.Kind == Rollout {
			if !(Spec{Kind: r.Kind, Targets: r.Targets, Policy: r.Policy, Revision: r.Revision, Digest: r.Digest, Plan: r.Plan}).valid() {
				return fmt.Errorf("invalid task evidence")
			}
		}
	}
	return nil
}

// 尚未结束和结果不明的条目禁止自动逐出。只有完成或已人工核对的历史才参与淘汰。
func (l *Ledger) With(next Operation) (*Ledger, error) {
	x := &Ledger{Revision: l.Revision + 1, Entries: maps.Clone(l.Entries)}
	if _, ok := x.Entries[next.ID]; !ok && len(x.Entries) >= maxJobs {
		var oldest Operation
		for _, r := range x.Entries {
			if !active(r.State) && (r.Outcome != Unknown || r.State == Closed) && (oldest.ID == "" || r.Updated < oldest.Updated || r.Updated == oldest.Updated && r.ID < oldest.ID) {
				oldest = r
			}
		}
		if oldest.ID == "" {
			return nil, fmt.Errorf("operation ledger full, reconcile outstanding jobs")
		}
		delete(x.Entries, oldest.ID)
	}
	x.Entries[next.ID] = next
	return x, x.Validate()
}

// 只给任务执行器传递队列内已验证的 ID。外部提交的 Spec 不增加内部字段。
type executionKey struct{}

func ExecutionID(ctx context.Context) string {
	id, _ := ctx.Value(executionKey{}).(string)
	return id
}

// SetRecorder 必须在首次调度前设置。任务进入运行态前先写协调器，写入失败不能启动有副作用的任务。
func (q *Queue) SetRecorder(fn func(Task) error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.record = fn
}
