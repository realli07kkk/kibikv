package models

import (
	"fmt"
	"slices"
	"strings"
)

// ManagedFeature 仅描述本版本能够表达的静态意图。实际许可取决于每次操作的参与者和选主版本。
type ManagedFeature struct {
	Name          string           `json:"name"`
	Scope         string           `json:"scope"`
	Stage         string           `json:"stage"`
	Since         string           `json:"since"`
	Default       string           `json:"default"`
	Lease         int              `json:"lease_protocol"`
	Participant   int              `json:"participant_protocol,omitempty"`
	Requires      []string         `json:"requires,omitempty"`
	Modes         []string         `json:"deploy_modes,omitempty"`
	Reject        string           `json:"reject"`
	Rollback      string           `json:"rollback"`
	Durations     []DurationRule   `json:"durations,omitempty"`
	LeaseDefaults map[string]int64 `json:"lease_defaults,omitempty"`
}

const PlacementProtocol = 2

func slotMoveModes() []string { return []string{FailoverOff, FailoverObserve} }

// ManagedFeatures 每次返回独立副本。静态清单不含集群、地址、路径或凭据。
func ManagedFeatures() []ManagedFeature {
	return []ManagedFeature{
		{Name: "online_slot_moves", Scope: "cluster", Stage: "experimental", Since: "17b5fc14", Default: "false", Lease: LeaseProtocol, Participant: SlotMoveProtocol, Requires: []string{"metadata_writes"}, Modes: slotMoveModes(), Reject: "slot_move_preflight", Rollback: "slot_receipts"},
		{Name: "rebalance_masters", Scope: "node", Stage: "experimental", Since: "f296fbe8", Default: "false", Lease: LeaseProtocol, Participant: PlacementProtocol, Requires: []string{"candidate_protocol"}, Reject: "candidate_unavailable", Rollback: "placement_reservation"},
		{Name: "shared_tasks", Scope: "cluster", Stage: "experimental", Since: "acaa027e", Default: "false", Lease: LeaseProtocol, Requires: []string{"tasks_enabled"}, Reject: "task_conflict", Rollback: "task_ledger"},
		{Name: "failover_mode", Scope: "cluster", Stage: "experimental", Since: "93af0fad", Default: FailoverOff, Lease: LeaseProtocol, Requires: []string{ExternalFence}, Modes: slotMoveModes(), Reject: "failover_preflight", Rollback: "fence_proof", Durations: failoverDurations(), LeaseDefaults: LeaseDefaults()},
	}
}

// ValidateManagedFeatures 在开发和导出时检查登记错误，不允许借更新生成物提升阶段。
func ValidateManagedFeatures(rules []ManagedFeature) error {
	known := map[string]bool{"metadata_writes": true, "tasks_enabled": true, "candidate_protocol": true, ExternalFence: true}
	byName := map[string]ManagedFeature{}
	for _, r := range rules {
		if r.Name == "" || byName[r.Name].Name != "" || known[r.Name] {
			return fmt.Errorf("duplicate capability %s", r.Name)
		}
		if r.Stage != "experimental" || r.Since == "" || r.Lease != LeaseProtocol || r.Reject == "" || r.Rollback == "" {
			return fmt.Errorf("unreviewed capability %s at %s", r.Name, r.Since)
		}
		byName[r.Name] = r
	}
	visited := map[string]bool{}
	var visit func([]string, string) error
	visit = func(path []string, name string) error {
		if visited[name] || known[name] {
			return nil
		}
		if _, ok := byName[name]; !ok || slices.Contains(path, name) {
			return fmt.Errorf("invalid capability chain %s", strings.Join(append(path, name), " -> "))
		}
		for _, dep := range byName[name].Requires {
			if err := visit(append(path, name), dep); err != nil {
				return err
			}
		}
		visited[name] = true
		return nil
	}
	for _, r := range rules {
		if err := visit(nil, r.Name); err != nil {
			return err
		}
	}
	// 改前可读范围必须经独立决策显式调整。
	for _, name := range []string{"online_slot_moves", "rebalance_masters", "shared_tasks", "failover_mode"} {
		want := "false"
		if name == "failover_mode" {
			want = FailoverOff
		}
		if byName[name].Default != want {
			return fmt.Errorf("removed capability or default drift %s (0f363650)", name)
		}
	}
	return nil
}

// ValidateFeatureIntent 保留原控制计划的字段和零值，不从版本推断外部隔离许可。
func ValidateFeatureIntent(online, writes, shared bool, channel string, failover FailoverPolicy) error {
	if online && (!writes || !slices.Contains(slotMoveModes(), failover.EffectiveMode())) {
		return fmt.Errorf("online_slot_moves requires metadata_writes with failover off or observe")
	}
	if channel != "" && !shared {
		return fmt.Errorf("task_channel requires shared_tasks")
	}
	return nil
}
