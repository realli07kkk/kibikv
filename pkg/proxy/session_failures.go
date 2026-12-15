package proxy

import "sync/atomic"

// 只统计失败路径。WATCH 条件不满足、EXEC 子命令返回错误、WAIT 未达目标数
// 都有正常的协议结果，不应算成请求中断。
type sessionFailures struct {
	execPriorError, execInvalidated, execUnknown        atomic.Uint64
	waitPending, waitNoWrites, waitLost, waitReplyError atomic.Uint64
}

type SessionFailures struct {
	ExecPriorError  uint64 `json:"exec_prior_error"`
	ExecInvalidated uint64 `json:"exec_invalidated"`
	ExecUnknown     uint64 `json:"exec_unknown"`
	WaitPending     uint64 `json:"wait_pending"`
	WaitNoWrites    uint64 `json:"wait_no_writes"`
	WaitLost        uint64 `json:"wait_lost"`
	WaitReplyError  uint64 `json:"wait_reply_error"`
}

func (f *sessionFailures) snapshot() SessionFailures {
	return SessionFailures{
		ExecPriorError: f.execPriorError.Load(), ExecInvalidated: f.execInvalidated.Load(), ExecUnknown: f.execUnknown.Load(),
		WaitPending: f.waitPending.Load(), WaitNoWrites: f.waitNoWrites.Load(), WaitLost: f.waitLost.Load(), WaitReplyError: f.waitReplyError.Load(),
	}
}
