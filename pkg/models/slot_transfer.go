package models

import "context"

// 受管迁移一次只修改一个 slot。每个入口的分组副本顺序和准入摘要都可能不同。
const (
	SlotMoveProtocol = 1
	MoveCopy         = "copying"
	MoveFreeze       = "freezing"
	MoveRestore      = "restoring"
	MoveStage        = "staging"
	MoveClean        = "cleaning"
	MovePublish      = "publishing"
	MoveDone         = "committed"
	MoveAbort        = "aborted"
	MoveReview       = "review"
)

type SlotMoveEntry struct {
	Token   string `json:"token"`
	Boot    string `json:"boot"`
	Address string `json:"address"`
	Before  string `json:"before"`
	After   string `json:"after"`
	Route   Slot   `json:"route"`
}

type SlotMove struct {
	Term           Term            `json:"term"`
	ID             string          `json:"id"`
	Phase          string          `json:"phase"`
	Slot           int             `json:"slot"`
	Databases      int             `json:"databases"`
	Method         int             `json:"method"`
	From           int             `json:"from"`
	To             int             `json:"to"`
	Source         Resource        `json:"source"`
	Target         Resource        `json:"target"`
	SourceMaster   MasterEvidence  `json:"source_master"`
	TargetMaster   MasterEvidence  `json:"target_master"`
	Entries        []SlotMoveEntry `json:"entries"`
	Digest         string          `json:"digest,omitempty"`
	Keys           int             `json:"keys"`
	ConfirmedPhase string          `json:"confirmed_phase,omitempty"`
	Confirmed      []string        `json:"confirmed,omitempty"`
}

// 管理请求中只携带索引。入口从协调器读取实际参与者与路由，不能接受发起人自报的地址。
type SlotMovePermit struct {
	ID       string `json:"id"`
	Phase    string `json:"phase"`
	Revision int64  `json:"revision"`
}

type SlotMoveReader interface {
	ReadSlotMove(context.Context, Term, SlotMovePermit) (*SlotMove, error)
}
