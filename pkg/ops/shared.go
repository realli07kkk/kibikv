package ops

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
)

const (
	Archive   = "backup-collect"
	Claimed   = "claimed"
	Submitted = "submitted"
	Skipped   = "skipped"
	Skip      = "skip"
	CatchUp   = "once"

	maxWindows     = 512
	maxUnresolved  = 32
	maxEvents      = 256
	SharedBytes    = 768 << 10
	AdmissionBytes = SharedBytes - (128 << 10)
	keepSeconds    = int64(time.Hour / time.Second)
)

var (
	ErrWorkFull     = errors.New("shared work capacity exhausted")
	ErrWorkConflict = errors.New("stale or conflicting task")
	ErrInvalidWork  = errors.New("invalid shared task or record")
)

// 一个集群一个有限状态快照。只在调用方读到的私有副本上转移，提交必须比较选主版本和原记录版本。
type Shared struct {
	models.ClusterIdentity
	Definitions map[string]*Definition `json:"definitions"`
	Runs        map[string]*Run        `json:"runs"`
	LastOwner   Origin                 `json:"last_owner"`
	Sequence    int64                  `json:"sequence"`
	Audit       []Event                `json:"audit,omitempty"`
	Imported    *ImportRecord          `json:"imported,omitempty"`
}
type ImportRecord struct {
	Source string `json:"source_node"`
	Digest string `json:"digest"`
	Count  int    `json:"count"`
}
type Event struct {
	Seq     int64  `json:"seq"`
	At      int64  `json:"at"`
	Node    string `json:"node"`
	Epoch   int64  `json:"epoch"`
	Actor   string `json:"actor"`
	Action  string `json:"action"`
	Object  string `json:"object,omitempty"`
	Request string `json:"request_id,omitempty"`
}

type SharedChange struct {
	Change
	Interval int64  `json:"interval_seconds,omitempty"`
	Missed   string `json:"missed,omitempty"`
	Until    int64  `json:"until,omitempty"`
	Notify   bool   `json:"notify,omitempty"`
	Window   int64  `json:"scheduled_at,omitempty"`
	Confirm  bool   `json:"isolation_confirmed,omitempty"`
}

type Definition struct {
	Task
	Revision int    `json:"definition_version"`
	Interval int64  `json:"interval_seconds,omitempty"`
	Missed   string `json:"missed,omitempty"`
	Until    int64  `json:"until,omitempty"`
	Notify   bool   `json:"notify,omitempty"`
	Last     int64  `json:"last_window,omitempty"`
}
type Origin struct {
	Node  string `json:"node"`
	Boot  string `json:"boot"`
	Epoch int64  `json:"epoch"`
}

func Owner(t models.Term) Origin { return Origin{Node: t.NodeID, Boot: t.BootID, Epoch: t.Epoch} }

type Artifact struct {
	ID     string `json:"archive_id"`
	Digest string `json:"manifest_digest"`
	Bytes  int64  `json:"bytes"`
	Groups int    `json:"groups"`
}
type Delivery struct {
	Origin
	Outcome string `json:"outcome"`
	State   string `json:"state"`
}
type Run struct {
	Origin
	ID               string    `json:"id"`
	At               int64     `json:"scheduled_at"`
	Kind             string    `json:"kind"`
	Definition       int       `json:"definition_version"`
	Version          int       `json:"version"`
	State            string    `json:"state"`
	Outcome          string    `json:"outcome"`
	Updated          int64     `json:"updated"`
	Digest           string    `json:"definition_digest"`
	Result           string    `json:"result,omitempty"`
	Targets          []string  `json:"targets,omitempty"`
	ConfirmedTargets int       `json:"confirmed_targets,omitempty"`
	ArchiveID        string    `json:"archive_id,omitempty"`
	Artifact         *Artifact `json:"artifact,omitempty"`
	Notification     *Delivery `json:"notification,omitempty"`
}

func (r Run) Key() string  { return r.ID + "/" + strconv.FormatInt(r.At, 10) }
func (r Run) Active() bool { return r.State == Claimed || r.State == Submitted || r.State == Review }
func (r Run) Pending() bool {
	return r.Active() || r.Notification != nil && (r.Notification.State == Queued || r.Notification.State == Submitted || r.Notification.State == Unknown)
}
func (r Run) Unresolved() bool {
	return r.State == Review || r.Notification != nil && r.Notification.State == Unknown
}

func NewShared(id models.ClusterIdentity) *Shared {
	return &Shared{ClusterIdentity: id, Definitions: map[string]*Definition{}, Runs: map[string]*Run{}}
}

func (s *Shared) Record(t models.Term, now int64, user, action, id, request string) {
	s.Sequence++
	s.Audit = append(s.Audit, Event{Seq: s.Sequence, At: now, Node: t.NodeID, Epoch: t.Epoch, Actor: user, Action: action, Object: id, Request: request})
	if len(s.Audit) > maxEvents {
		s.Audit = s.Audit[len(s.Audit)-maxEvents:]
	}
}

func validSharedSpec(x Spec) bool {
	if x.Retries != 0 {
		return false
	}
	if x.Kind == Archive {
		x.Kind = Health
	}
	return (x.Kind == Health || x.Kind == Balance || x.Kind == Probe) && x.valid()
}
func (s *Shared) Validate(id models.ClusterIdentity) error {
	if s == nil || s.ClusterIdentity != id || id.Validate() != nil || s.Definitions == nil || s.Runs == nil || len(s.Definitions) > maxJobs || len(s.Runs) > maxWindows || len(s.Audit) > maxEvents || s.Sequence < int64(len(s.Audit)) {
		return ErrInvalidWork
	}
	for i, e := range s.Audit {
		if e.Seq != s.Sequence-int64(len(s.Audit)-i-1) || e.At <= 0 || e.Actor == "" || e.Node == "" || e.Action == "" {
			return ErrInvalidWork
		}
	}
	if src := s.Imported; src != nil && (!digestRE.MatchString(src.Digest) || src.Source == "" || src.Count < 0 || src.Count > maxJobs) {
		return ErrInvalidWork
	}
	for k, d := range s.Definitions {
		if d == nil || k != d.ID || !idRE.MatchString(k) || !validSharedSpec(d.Spec) || d.Revision < 1 || d.Version < 1 || d.Created <= 0 || d.Updated <= 0 || d.Last < 0 || d.User == "" || !validPeriod(d.Interval, d.Missed) || d.Due < 0 || d.Due > 0 && d.Due <= d.Last {
			return ErrInvalidWork
		}
		if !slices.Contains([]string{Queued, Running, Review, Canceled, Succeeded, Failed, Closed, Skipped}, d.State) || d.State == Queued && d.Due == 0 {
			return ErrInvalidWork
		}
		if d.State == Running || d.State == Review {
			r := s.Runs[(Run{ID: k, At: d.Last}).Key()]
			if r == nil || !r.Active() || r.Definition != d.Revision || r.Kind != d.Kind {
				return ErrInvalidWork
			}
		}
	}
	for k, r := range s.Runs {
		if r == nil || k != r.Key() || r.At <= 0 || r.Version < 1 || r.Updated <= 0 || r.Epoch <= 0 || r.Node == "" || r.Boot == "" || !digestRE.MatchString(r.Digest) || r.Definition < 1 {
			return ErrInvalidWork
		}
		d := s.Definitions[r.ID]
		if d == nil || r.At > d.Last || r.Definition > d.Revision || r.Active() && (r.At != d.Last || d.Revision != r.Definition || r.Kind != d.Kind || r.Digest != d.Digest() || d.State != Running && d.State != Review || (d.State == Review) != (r.State == Review)) {
			return ErrInvalidWork
		}
		if (r.Kind == Archive) != (r.ArchiveID != "") || r.Kind == Archive && (!targetRE.MatchString(r.ArchiveID) || (r.State == Succeeded) != (r.Artifact != nil)) || len(r.Result) > 256 {
			return ErrInvalidWork
		}
		if r.Kind == Probe {
			if !(Spec{Kind: Probe, Targets: r.Targets}).valid() || r.ConfirmedTargets < 0 || r.ConfirmedTargets > len(r.Targets) || r.State == Succeeded && r.ConfirmedTargets != len(r.Targets) || r.Active() && !slices.Equal(r.Targets, d.Targets) {
				return ErrInvalidWork
			}
		} else if len(r.Targets) != 0 || r.ConfirmedTargets != 0 {
			return ErrInvalidWork
		}
		switch r.State {
		case Claimed, Skipped, Canceled:
			if r.Outcome != NotSent {
				return ErrInvalidWork
			}
		case Submitted, Review:
			if r.Outcome != Unknown {
				return ErrInvalidWork
			}
		case Succeeded, Failed:
			if r.Outcome != Confirmed {
				return ErrInvalidWork
			}
		case Closed:
			if r.Outcome != Unknown {
				return ErrInvalidWork
			}
		default:
			return ErrInvalidWork
		}
		if a := r.Artifact; a != nil && (r.Kind != Archive || r.State != Succeeded || a.ID != r.ArchiveID || !targetRE.MatchString(a.ID) || !digestRE.MatchString(a.Digest) || a.Groups < 1 || a.Bytes < 1) {
			return ErrInvalidWork
		}
		if n := r.Notification; n != nil {
			if r.State != Succeeded && r.State != Failed {
				return ErrInvalidWork
			}
			if n.State == Queued {
				if n.Outcome != NotSent || n.Origin != (Origin{}) {
					return ErrInvalidWork
				}
			} else if n.Node == "" || n.Boot == "" || n.Epoch <= 0 || !slices.Contains([]string{Submitted, Confirmed, Unknown, Closed}, n.State) || n.State == Confirmed && n.Outcome != Confirmed || n.State != Confirmed && n.Outcome != Unknown {
				return ErrInvalidWork
			}
		}
	}
	return nil
}
func validPeriod(n int64, missed string) bool {
	return n == 0 && missed == "" || n >= 60 && n <= 30*86400 && (missed == Skip || missed == CatchUp)
}
func (s *Shared) Encode(id models.ClusterIdentity) ([]byte, error) {
	if err := s.Validate(id); err != nil {
		return nil, err
	}
	b, err := json.Marshal(s)
	if len(b) > SharedBytes {
		return nil, ErrWorkFull
	}
	return b, err
}
func (s *Shared) Counts() (queued, running, review, delivery int) {
	for _, d := range s.Definitions {
		if d.State == Queued {
			queued++
		}
		if d.State == Running {
			running++
		}
	}
	for _, r := range s.Runs {
		if r.State == Review {
			review++
		}
		if n := r.Notification; n != nil && (n.State == Queued || n.State == Submitted || n.State == Unknown) {
			delivery++
		}
	}
	return
}
func (s *Shared) Pending(id string) bool {
	if d := s.Definitions[id]; d != nil && active(d.State) {
		return true
	}
	for _, r := range s.Runs {
		if r.ID == id && r.Pending() {
			return true
		}
	}
	return false
}

func (s *Shared) Busy() bool {
	for _, d := range s.Definitions {
		if d.State == Queued || d.State == Running || d.State == Review {
			return true
		}
	}
	for _, r := range s.Runs {
		if r.Pending() {
			return true
		}
	}
	return false
}

// 只清理超过保护期的已确认且已结束的记录。结果未知及人工归档记录保留原结果，不重置上次触发时间。
func (s *Shared) prune(now int64) {
	for k, r := range s.Runs {
		if !r.Pending() && r.Updated <= now-keepSeconds && r.Outcome != Unknown && (r.Notification == nil || r.Notification.State == Confirmed) {
			delete(s.Runs, k)
		}
	}
	if len(s.Definitions) < maxJobs {
		return
	}
	occupied := make(map[string]bool)
	for _, r := range s.Runs {
		occupied[r.ID] = true
	}
	for k, d := range s.Definitions {
		if d.State == Running || d.State == Review || d.State == Queued || d.Updated > now-keepSeconds {
			continue
		}
		if !occupied[k] {
			delete(s.Definitions, k)
		}
	}
}
func (s *Shared) Apply(t models.Term, user, request string, x SharedChange, now int64) error {
	if !idRE.MatchString(x.ID) || user == "" || len(user) > 128 || now <= 0 || s.ClusterIdentity != t.ClusterIdentity {
		return ErrInvalidWork
	}
	if (x.Action == "cancel" || x.Action == "ack") && (x.Interval != 0 || x.Missed != "" || x.Until != 0 || x.Notify || x.Action == "cancel" && (x.Confirm || x.Window != 0)) {
		return ErrInvalidWork
	}
	d := s.Definitions[x.ID]
	switch x.Action {
	case "create", "replace":
		if x.Spec == nil || !validSharedSpec(*x.Spec) || !validPeriod(x.Interval, x.Missed) || x.Window != 0 || x.Confirm || x.Spec.Kind == Archive && x.Interval != 0 && x.Interval < 300 {
			return ErrInvalidWork
		}
		at := x.Spec.At
		if at == 0 {
			at = now
		}
		if at < now || at > now+30*86400 || x.Until != 0 && (x.Interval == 0 || x.Until < at) {
			return ErrInvalidWork
		}
		if x.Action == "create" {
			if d != nil || x.Version != 0 {
				return ErrWorkConflict
			}
			s.prune(now)
			if len(s.Definitions) >= maxJobs {
				return ErrWorkFull
			}
			d = &Definition{Task: Task{ID: x.ID, Created: now}}
			s.Definitions[x.ID] = d
		} else if d == nil || d.Version != x.Version || d.State != Queued || at <= d.Last || at <= now || d.Due <= now {
			return ErrWorkConflict
		}
		d.Revision++
		d.Spec = *x.Spec
		d.Targets = slices.Clone(x.Spec.Targets)
		d.User, d.State, d.Due = user, Queued, at
		d.Interval, d.Until, d.Missed, d.Notify = x.Interval, x.Until, x.Missed, x.Notify
		d.note(now, "已登记共享任务")
	case "cancel":
		if x.Spec != nil || d == nil || d.Version != x.Version {
			return ErrWorkConflict
		}
		switch d.State {
		case Running:
			// 只能撤销原 Master 已领取但尚未发送的窗口。提交和取消比较同一个工作版本。
			r := s.Runs[(Run{ID: d.ID, At: d.Last}).Key()]
			if r == nil || r.State != Claimed || r.Outcome != NotSent || r.Epoch >= t.Epoch || r.Definition != d.Revision || r.Digest != d.Digest() {
				return ErrWorkConflict
			}
			r.State, r.Updated = Canceled, now
			r.Version++
			s.Record(t, now, user, "cancel/not_sent", r.Key(), request)
		case Queued:
		default:
			return ErrWorkConflict
		}
		d.Due, d.State = 0, Canceled
		d.note(now, "已停止后续调度")
	case "ack":
		if d == nil || x.Spec != nil || !x.Confirm || x.Window <= 0 {
			return ErrWorkConflict
		}
		r := s.Runs[(Run{ID: x.ID, At: x.Window}).Key()]
		if r == nil || !r.Unresolved() || r.Version != x.Version {
			return ErrWorkConflict
		}
		if r.State == Review {
			r.State = Closed
			d.Due, d.State = 0, Closed
			d.note(now, "已人工归档，未重发")
		}
		if r.Notification != nil && r.Notification.State == Unknown {
			r.Notification.State = Closed
		}
		r.Version++
		r.Updated = now
	default:
		return ErrInvalidWork
	}
	s.Record(t, now, user, "task/"+x.Action, x.ID, request)
	return nil
}

func (s *Shared) Snapshot(limit int) Snapshot {
	v := Snapshot{Status: "ready", Limit: limit, Tasks: []Task{}, Observed: []Observation{}}
	for _, id := range slices.Sorted(maps.Keys(s.Definitions)) {
		v.Tasks = append(v.Tasks, s.Definitions[id].Task)
	}
	for _, key := range slices.Sorted(maps.Keys(s.Runs)) {
		r := s.Runs[key]
		v.Observed = append(v.Observed, Observation{ID: key, Kind: r.Kind, State: r.State, Created: r.At, Updated: r.Updated, Detail: fmt.Sprintf("%s / %s", r.Node, r.Outcome), Terminal: !r.Pending()})
	}
	return v
}
