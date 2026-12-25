package ops

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/google/uuid"
	"github.com/realli07kkk/kibikv/pkg/models"
)

type Ticket struct {
	Run
	Spec     Spec
	Delivery bool
}

func (d *Definition) Digest() string {
	data, _ := json.Marshal([]any{d.ID, d.Revision, d.Spec, d.Interval, d.Missed, d.Until, d.Notify, d.User})
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func (s *Shared) ActiveArchive() bool {
	for _, r := range s.Runs {
		if r.Kind == Archive && (r.State == Submitted || r.State == Review) {
			return true
		}
	}
	return false
}
func (s *Shared) conflict(d *Definition) bool {
	for _, r := range s.Runs {
		if !r.Active() || r.ID == d.ID {
			continue
		}
		o := s.Definitions[r.ID]
		if o.Kind == d.Kind && d.Kind != Probe {
			return true
		}
		for _, token := range d.Targets {
			if slices.Contains(o.Targets, token) {
				return true
			}
		}
	}
	return false
}
func (s *Shared) Recover(t models.Term, now int64) bool {
	changed := false
	for _, k := range slices.Sorted(maps.Keys(s.Runs)) {
		r := s.Runs[k]
		switch {
		case r.State == Submitted && r.Epoch < t.Epoch:
			r.State = Review
			d := s.Definitions[r.ID]
			d.State = Review
			d.note(now, "执行结果未知，保留原任务与目标互斥")
		case r.Notification != nil && r.Notification.State == Submitted && r.Notification.Epoch < t.Epoch:
			r.Notification.State = Unknown
		default:
			continue
		}
		r.Version++
		r.Updated = now
		s.Record(t, now, "core", "review", k, "")
		changed = true
	}
	return changed
}
func (s *Shared) CanTake(now int64, t models.Term) bool {
	for _, r := range s.Runs {
		if r.State == Claimed && r.Origin != Owner(t) || r.State == Submitted && r.Origin != Owner(t) {
			return true
		}
		if n := r.Notification; n != nil && (n.State == Queued || n.State == Submitted && n.Origin != Owner(t)) {
			return true
		}
	}
	for _, d := range s.Definitions {
		if d.State == Queued && d.Due <= now {
			return true
		}
	}
	return false
}

// 一个窗口的键与定义版本和选主版本无关。已越过提交边界的旧动作只转人工核对。
func (s *Shared) Claim(t models.Term, now int64) (*Ticket, error) {
	if t.Phase != models.Ready || t.ClusterIdentity != s.ClusterIdentity {
		return nil, ErrWorkConflict
	}
	var uncertain int
	for _, k := range slices.Sorted(maps.Keys(s.Runs)) {
		r := s.Runs[k]
		if r.Unresolved() {
			uncertain++
		}
		if r.State == Claimed && r.Origin != Owner(t) {
			d := s.Definitions[r.ID]
			if r.Outcome != NotSent || r.Epoch >= t.Epoch || d.Digest() != r.Digest {
				return nil, ErrWorkConflict
			}
			r.Origin = Owner(t)
			r.Updated = now
			r.Version++
			s.Record(t, now, "core", "reclaim", k, "")
			return &Ticket{Run: *r, Spec: d.Spec}, nil
		}
		if n := r.Notification; n != nil && n.State == Queued {
			// 通知独立于任务，领取即记可能已发送，重新选主后不盲目重发。
			n.State, n.Outcome = Submitted, Unknown
			n.Origin = Owner(t)
			r.Version++
			r.Updated = now
			s.Record(t, now, "core", "notify/submit", k, "")
			return &Ticket{Run: *r, Delivery: true}, nil
		}
	}
	var d *Definition
	for _, item := range s.Definitions {
		if item.State != Queued || item.Due > now || s.conflict(item) {
			continue
		}
		if d == nil || item.Due < d.Due || item.Due == d.Due && item.ID < d.ID {
			d = item
		}
	}
	if d == nil {
		return nil, nil
	}
	s.prune(now)
	if uncertain >= maxUnresolved || len(s.Runs) >= maxWindows {
		return nil, ErrWorkFull
	}
	at := d.Due
	skip := false
	if d.Interval > 0 {
		// 只处理最近一个窗口。skip 错过整个周期时不补发，下一轮仍沿用原计划时间。
		upper := now
		if d.Until != 0 && upper > d.Until {
			upper = d.Until
			skip = true
		}
		if upper >= at+d.Interval {
			at += (upper - at) / d.Interval * d.Interval
			skip = skip || d.Missed == Skip
		}
	}
	r := &Run{Origin: Owner(t), ID: d.ID, Kind: d.Kind, Targets: slices.Clone(d.Targets), At: at, Definition: d.Revision, Version: 1, State: Claimed, Outcome: NotSent, Updated: now, Digest: d.Digest()}
	if r.Kind == Archive {
		id, err := uuid.NewV7()
		if err != nil {
			return nil, err
		}
		r.ArchiveID = id.String()
	}
	if s.Runs[r.Key()] != nil || at <= d.Last {
		return nil, ErrWorkConflict
	}
	s.Runs[r.Key()] = r
	d.Last, d.Due, d.State, d.Progress = at, 0, Running, 0
	if d.Interval > 0 && (d.Until == 0 || at+d.Interval <= d.Until) {
		d.Due = at + d.Interval
	}
	if skip {
		r.State = Skipped
		d.State = Skipped
		if d.Due != 0 {
			d.State = Queued
		}
		d.note(now, "错过计划窗口，未执行")
		s.Record(t, now, "core", Skipped, r.Key(), "")
		return nil, nil
	}
	d.Attempt++
	d.note(now, "已领取，尚未提交")
	s.Record(t, now, "core", Claimed, r.Key(), "")
	return &Ticket{Run: *r, Spec: d.Spec}, nil
}

func (s *Shared) match(t models.Term, x Ticket) (*Definition, *Run, error) {
	r := s.Runs[x.Key()]
	if r == nil || r.Version != x.Version || r.Digest != x.Digest || r.Definition != x.Definition || r.Kind != x.Kind || r.ArchiveID != x.ArchiveID || r.State != x.State || s.ClusterIdentity != t.ClusterIdentity || t.Phase != models.Ready {
		return nil, nil, ErrWorkConflict
	}
	d := s.Definitions[x.ID]
	if x.Delivery {
		if r.Notification == nil || r.Notification.State != Submitted || r.Notification.Origin != Owner(t) {
			return nil, nil, ErrWorkConflict
		}
	} else if r.Origin != Owner(t) || r.Definition != d.Revision || r.Digest != d.Digest() || r.At != d.Last || d.State != Running {
		return nil, nil, ErrWorkConflict
	}
	return d, r, nil
}

// 提交前落盘 unknown。仅当事务的成功回执明确返回时，调用者才能把动作交给执行器。
func (s *Shared) Submit(t models.Term, x Ticket, now int64) (*Ticket, error) {
	d, r, err := s.match(t, x)
	if err != nil || x.Delivery || r.State != Claimed || r.Outcome != NotSent {
		return nil, ErrWorkConflict
	}
	r.State = Submitted
	r.Outcome = Unknown
	r.Version++
	r.Updated = now
	s.Record(t, now, "core", Submitted, r.Key(), "")
	return &Ticket{Run: *r, Spec: d.Spec}, nil
}
func (s *Shared) Permit(t models.Term, x Ticket) bool {
	_, r, err := s.match(t, x)
	return err == nil && (x.Delivery || r.State == Submitted && r.Outcome == Unknown)
}

// Result 只有固定枚举和计数，禁止把 RPC 错误、日志和本地路径带入协调器。
type Completion struct {
	ConfirmedTargets int
	State            string
	Detail           string
	Artifact         *Artifact
}

func (s *Shared) Finish(t models.Term, x Ticket, result Completion, now int64) error {
	d, r, err := s.match(t, x)
	if err != nil {
		return err
	}
	action := result.State
	if x.Delivery {
		if result.State == Succeeded {
			r.Notification.State, r.Notification.Outcome = Confirmed, Confirmed
		} else {
			r.Notification.State = Unknown
		}
		action = "notify/" + r.Notification.State
	} else {
		if r.State != Submitted || !slices.Contains([]string{Succeeded, Failed, Review}, result.State) {
			return ErrWorkConflict
		}
		r.State = result.State
		r.Artifact = result.Artifact
		r.Result = result.Detail
		r.ConfirmedTargets = result.ConfirmedTargets
		d.State = result.State
		if result.State != Review {
			r.Outcome = Confirmed
			if d.Notify {
				r.Notification = &Delivery{State: Queued, Outcome: NotSent}
			}
			if d.Due != 0 {
				d.State = Queued
			}
		}
		if result.State == Succeeded {
			d.Progress = 100
		}
		d.note(now, "执行结果 "+r.State)
		if len(d.Log) > 6 {
			d.Log = d.Log[len(d.Log)-6:]
		}
	}
	r.Version++
	r.Updated = now
	s.Record(t, now, "core", action, r.Key(), "")
	return nil
}
