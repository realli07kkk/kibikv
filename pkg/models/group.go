// Copyright 2016 CodisLabs. All Rights Reserved.
// Licensed under the MIT (MIT-LICENSE.txt) license.

package models

const MaxGroupId = 9999

type Group struct {
	Failover *Failover `json:"managed_failover,omitempty"`
	// 迁移批次排空前保留已核对的候选。主库提交和全体入口确认间的窗口单独记录。
	Election      *MasterCandidate `json:"pending_election,omitempty"`
	MasterPending bool             `json:"master_sync_pending,omitempty"`
	Master        MasterEvidence   `json:"master_evidence,omitzero"`
	Id            int              `json:"id"`
	Servers       []*GroupServer   `json:"servers"`

	Promoting struct {
		Planned *PlannedFailover `json:"planned,omitempty"`
		RunID   string           `json:"candidate_run_id,omitempty"`
		MaxDown int              `json:"max_down,omitempty"`
		ReplID  string           `json:"repl_id,omitempty"`
		// 只在自动提升已锁定 slot、尚未尝试改变角色时为真。旧记录和结果未知时均不得回退。
		HAUnsubmitted bool `json:"ha_unsubmitted,omitempty"`

		Index int    `json:"index,omitempty"`
		State string `json:"state,omitempty"`
	} `json:"promoting"`

	PitrJobID string `json:"pitr_job_id,omitempty"`
	OutOfSync bool   `json:"out_of_sync"`
}

// 计划切换的证据与路由锁一起持久化。Submitted 表示命令可能已送达，不能自动重发。
type PlannedFailover struct {
	ID        string            `json:"id"`
	Source    string            `json:"source"`
	Target    string            `json:"target,omitempty"`
	RunIDs    map[string]string `json:"run_ids"`
	ReplID    string            `json:"repl_id"`
	Offset    int64             `json:"offset"`
	Sentinels []string          `json:"sentinels,omitempty"`
	Epoch     int64             `json:"epoch,omitempty"`
	Started   int64             `json:"started"`
	HoldUntil int64             `json:"hold_until,omitempty"`
	Submitted bool              `json:"submitted,omitempty"`
	Resolved  string            `json:"resolved,omitempty"`
}

type GroupServer struct {
	Addr       string `json:"server"`
	DataCenter string `json:"datacenter"`

	Action struct {
		PreviousMaster string `json:"previous_master,omitempty"`
		ReplID         string `json:"repl_id,omitempty"`
		MasterRunID    string `json:"master_run_id,omitempty"`
		Index          int    `json:"index,omitempty"`
		State          string `json:"state,omitempty"`
	} `json:"action"`

	ReplicaGroup bool `json:"replica_group"`
}

func (g *Group) Encode() []byte {
	return jsonEncode(g)
}
