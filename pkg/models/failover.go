package models

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"
)

const (
	FailoverOff                = "off"
	FailoverObserve            = "observe"
	FailoverAuto               = "auto"
	ExternalFence              = "external_fence"
	Preparing                  = "Preparing"
	EntryFrozen                = "EntryFrozen"
	OldPrimaryFenced           = "OldPrimaryFenced"
	PromotionPermitted         = "PromotionPermitted"
	PromotionPossiblySubmitted = "PromotionPossiblySubmitted"
	RoleConfirmed              = "RoleConfirmed"
	RouteConfirmed             = "RouteConfirmed"
	Completed                  = "Completed"
)

// 使用可比较的配置参与身份校验。空配置保持第二阶段的协议与行为。
type FailoverPolicy struct {
	Mode     string `json:"failover_mode,omitempty"`
	Fence    string `json:"failover_fence_mode,omitempty"`
	Interval string `json:"failover_interval,omitempty"`
	MaxDown  string `json:"failover_max_replica_down,omitempty"`
	Probe    string `json:"failover_probe_timeout,omitempty"`
	Drain    string `json:"proxy_drain_timeout,omitempty"`
}
type FailoverTimings struct {
	Interval, Probe, Drain time.Duration
	DownSeconds            int
}

func (p FailoverPolicy) EffectiveMode() string {
	if p.Mode == "" {
		return FailoverOff
	}
	return p.Mode
}

// DurationRule 与部署渲染共享时间默认值和边界，数值单位为纳秒。
type DurationRule struct {
	Name    string        `json:"name"`
	Default string        `json:"default"`
	Min     time.Duration `json:"min_ns"`
	Max     time.Duration `json:"max_ns"`
}

func failoverDurations() []DurationRule {
	return []DurationRule{
		{"failover_interval", "5s", 10 * time.Millisecond, time.Hour},
		{"failover_probe_timeout", "200ms", 10 * time.Millisecond, 5 * time.Second},
		{"failover_max_replica_down", "50s", time.Second, 24 * time.Hour},
		{"proxy_drain_timeout", "1s", 10 * time.Millisecond, 30 * time.Second},
	}
}

func (p FailoverPolicy) Timings() (FailoverTimings, error) {
	var t FailoverTimings
	mode := p.EffectiveMode()
	if mode != FailoverOff && mode != FailoverObserve && mode != FailoverAuto {
		return t, fmt.Errorf("invalid failover_mode")
	}
	if p.Fence != "" && p.Fence != "none" && p.Fence != ExternalFence {
		return t, fmt.Errorf("unsupported failover_fence_mode")
	}
	if mode == FailoverAuto && (p.Fence != ExternalFence || p.Drain == "" || p.MaxDown == "") {
		return t, fmt.Errorf("auto requires external_fence, explicit failover_max_replica_down and proxy_drain_timeout")
	}
	var down time.Duration
	for _, rule := range failoverDurations() {
		var raw string
		var dst *time.Duration
		switch rule.Name {
		case "failover_interval":
			raw, dst = p.Interval, &t.Interval
		case "failover_probe_timeout":
			raw, dst = p.Probe, &t.Probe
		case "failover_max_replica_down":
			raw, dst = p.MaxDown, &down
		case "proxy_drain_timeout":
			raw, dst = p.Drain, &t.Drain
		default:
			return t, fmt.Errorf("unknown duration field %s", rule.Name)
		}
		if raw == "" {
			raw = rule.Default
		}
		d, err := time.ParseDuration(raw)
		if err != nil || d < rule.Min || d > rule.Max {
			return t, fmt.Errorf("invalid failover duration %q", raw)
		}
		*dst = d
	}
	if down%time.Second != 0 || t.Probe > t.Interval {
		return t, fmt.Errorf("expected whole-second replica limit and probe within interval")
	}
	t.DownSeconds = int(down / time.Second)
	return t, nil
}

type FailoverEntry struct {
	Stopped string `json:"stop_receipt,omitempty"`
	Token   string `json:"token"`
	Boot    string `json:"boot"`
	Epoch   int64  `json:"admission_epoch"`
	Digest  string `json:"admission_digest"`
}

// 与组状态同一事务持久化。Revision 仅从协调器键元数据读取。
type Failover struct {
	ClusterIdentity
	OperationID     string           `json:"operation_id"`
	Revision        int64            `json:"-"`
	Epoch           int64            `json:"epoch"`
	Phase           string           `json:"phase"`
	Group           int              `json:"group"`
	Source          Resource         `json:"source"`
	Candidate       Resource         `json:"candidate"`
	History         string           `json:"replication_id"`
	Offset          int64            `json:"offset"`
	MaxDown         int              `json:"max_down_seconds"`
	Master          MasterEvidence   `json:"prior_master"`
	Slots           []int            `json:"slots"`
	Entries         []FailoverEntry  `json:"entries"`
	FenceGeneration int64            `json:"fence_generation"`
	ProofRevision   int64            `json:"proof_revision"`
	Hold            string           `json:"hold,omitempty"`
	Times           map[string]int64 `json:"times_ms"`
}

func FailoverPath(name string) string { return ProductDir(name) + "/core-ha/failover" }

type RoutePermit struct {
	Operation string `json:"operation"`
	Revision  int64  `json:"revision"`
	Action    string `json:"action"`
}

const (
	RouteFreeze  = "freeze"
	RouteStage   = "stage"
	RouteRelease = "release"
)

type PermitReader interface {
	ReadFailover(context.Context, Term, RoutePermit) (*Failover, error)
}

func (f *Failover) Allows(action string) bool {
	if f.Hold != "" && action != RouteFreeze {
		return false
	}
	switch action {
	case RouteFreeze:
		switch f.Phase {
		case Preparing, EntryFrozen, OldPrimaryFenced, PromotionPermitted, PromotionPossiblySubmitted, RoleConfirmed, RouteConfirmed, Completed:
			return true
		}
		return false
	case RouteStage:
		return f.Phase == RoleConfirmed
	case RouteRelease:
		return f.Phase == RouteConfirmed
	}
	return false
}

// 首次提交新路由摘要必须匹配冻结时的旧摘要。选主版本不变时不能任意重复改写。
func (f *Failover) OriginalEntry(p *Proxy) bool {
	return slices.ContainsFunc(f.Entries, func(e FailoverEntry) bool {
		return e.Stopped == "" && p.Stopped == nil && e.Token == p.Token && e.Boot == p.StartTime && e.Epoch == p.AdmissionEpoch && e.Digest == p.AdmissionDigest
	})
}

// 完成后可能已经写入新的准入回执，紧急冻结仍须覆盖同一启动实例。
func (f *Failover) HasEntry(p *Proxy) bool {
	for _, e := range f.Entries {
		if e.Stopped != "" {
			if p.StoppedFor(f.ClusterIdentity) && e.Stopped == p.Stopped.Receipt && e.Token == p.Token && e.Boot == p.StartTime && e.Epoch == p.AdmissionEpoch && e.Digest == p.AdmissionDigest {
				return true
			}
			continue
		}
		if p.Stopped == nil && e.Token == p.Token && e.Boot == p.StartTime && (e.Epoch == p.AdmissionEpoch && e.Digest == p.AdmissionDigest || f.Phase == Completed && p.AdmissionEpoch >= e.Epoch && p.AdmissionDigest != "") {
			return true
		}
	}
	return false
}

func (f *Failover) Clone() *Failover {
	b := *f
	b.Slots = slices.Clone(f.Slots)
	b.Entries = slices.Clone(f.Entries)
	b.Source.Aliases = slices.Clone(f.Source.Aliases)
	b.Candidate.Aliases = slices.Clone(f.Candidate.Aliases)
	b.Times = maps.Clone(f.Times)
	return &b
}
func (f *Failover) Permit(action string) RoutePermit {
	return RoutePermit{Operation: f.OperationID, Revision: f.Revision, Action: action}
}
