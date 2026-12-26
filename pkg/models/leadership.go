package models

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"
)

const (
	LeaseProtocol = 1
	Recovering    = "recovering"
	RecoveryOnly  = "recovery_only"
	Degraded      = "degraded"
	Ready         = "ready"
)

// ControlPlan 只包含可公开的集群策略。指纹由集群密钥对安装清单和关键配置计算。
type ControlPlan struct {
	OnlineSlotMoves bool           `json:"online_slot_moves,omitempty"`
	Work            WorkPolicy     `json:"work,omitzero"`
	Failover        FailoverPolicy `json:"failover,omitzero"`
	ClusterIdentity
	Protocol       int               `json:"protocol"`
	EtcdID         uint64            `json:"etcd_id,string"`
	Nodes          map[string]string `json:"nodes"`
	Fingerprint    string            `json:"fingerprint"`
	MetadataWrites bool              `json:"metadata_writes"`
	TTL            int64             `json:"lease_ttl_seconds"`
	Deadline       int64             `json:"renew_deadline_seconds"`
	Retry          int64             `json:"retry_period_seconds"`
	DrainTimeout   int64             `json:"drain_timeout_seconds"`
	DrainID        string            `json:"drain_id,omitempty"`
}

// 仅记录调度上限和能力。凭据、路径及投递目标不进入协调器。
type WorkPolicy struct {
	Enabled       bool  `json:"enabled"`
	Parallel      int   `json:"parallel"`
	Archive       bool  `json:"archive,omitempty"`
	Interval      int64 `json:"backup_interval_seconds,omitempty"`
	Notifications bool  `json:"notifications,omitempty"`
}

// LeaseDefaults 只在装配部署清单时使用。持久化的计划必须带有效的时间值。
func LeaseDefaults() map[string]int64 {
	return map[string]int64{"lease_ttl_seconds": 15, "renew_deadline_seconds": 10, "retry_period_seconds": 2, "drain_timeout_seconds": 10}
}

func (p ControlPlan) ValidateLeaseTimings() error {
	if p.Retry < 1 || p.TTL < 5 || p.TTL > 300 || p.Deadline >= p.TTL || p.Retry > p.Deadline/3 || p.DrainTimeout < 1 || p.DrainTimeout > 300 {
		return fmt.Errorf("invalid lease timings")
	}
	return nil
}

func (p ControlPlan) ValidatePlan() error {
	if err := ValidateFeatureIntent(p.OnlineSlotMoves, p.MetadataWrites, p.Work.Enabled, "", p.Failover); err != nil {
		return err
	}
	w := p.Work
	if w != (WorkPolicy{}) && (!w.Enabled || w.Parallel < 1 || w.Parallel > 8 || w.Interval != 0 && (!w.Archive || w.Interval < 300 || w.Interval > 30*86400)) {
		return fmt.Errorf("invalid shared task policy")
	}
	timing, err := p.Failover.Timings()
	if err != nil {
		return err
	}
	if p.Failover.EffectiveMode() == FailoverAuto && (timing.Drain >= p.Limit() || timing.Probe >= p.Limit()) {
		return fmt.Errorf("failover timeouts must fit the renewal deadline")
	}
	if p.Validate() != nil || p.Protocol != LeaseProtocol || p.EtcdID == 0 || p.Fingerprint == "" || len(p.Nodes) < 2 || len(p.Nodes) > 32 {
		return fmt.Errorf("invalid control plan")
	}
	if err := p.ValidateLeaseTimings(); err != nil {
		return err
	}
	seen := map[string]bool{}
	for name, addr := range p.Nodes {
		host, port, err := net.SplitHostPort(addr)
		n, e := strconv.ParseUint(port, 10, 16)
		if ValidateProduct(name) != nil || err != nil || e != nil || n == 0 || host == "" || seen[addr] || strings.ContainsAny(addr, "#@/? \\") {
			return fmt.Errorf("invalid core node %q", name)
		}
		seen[addr] = true
	}
	return nil
}

func (p ControlPlan) Interval() time.Duration { return time.Duration(p.Retry) * time.Second }
func (p ControlPlan) Limit() time.Duration    { return time.Duration(p.Deadline) * time.Second }

type Leadership struct {
	Protocol     int    `json:"protocol"`
	NodeID       string `json:"node_id"`
	BootID       string `json:"boot_id"`
	Phase        string `json:"phase"`
	EtcdID       uint64 `json:"etcd_id,string"`
	PlanRevision int64  `json:"plan_revision"`
}

// Epoch 和 Lease 只能从协调器实际的键元数据取得。
type Term struct {
	ClusterIdentity
	Leadership
	Owner string `json:"owner_id"`
	Epoch int64  `json:"epoch"`
	Lease int64  `json:"lease_id"`
	Mod   int64  `json:"mod_revision"`
}

func (t Term) SameOwner(o Term) bool {
	return t.ClusterIdentity == o.ClusterIdentity && t.EtcdID == o.EtcdID && t.Protocol == o.Protocol && t.PlanRevision == o.PlanRevision && t.NodeID == o.NodeID && t.BootID == o.BootID && t.Owner == o.Owner && t.Lease == o.Lease && t.Epoch == o.Epoch && t.Epoch > 0
}

type TermReader interface {
	CheckTerm(context.Context, Term) error
}

type OperationReceipt struct {
	Object string `json:"object,omitempty"`
	ID     string `json:"id"`
	ClusterIdentity
	Actor    string `json:"actor"`
	Role     string `json:"role"`
	Action   string `json:"action"`
	Digest   string `json:"digest"`
	Epoch    int64  `json:"epoch"`
	Revision int64  `json:"revision"`
	State    string `json:"state"`
}

type Admission struct {
	Term      Term   `json:"term"`
	Token     string `json:"token"`
	StartTime string `json:"start_time"`
}
