package proxy

import (
	"cmp"
	"slices"
)

// 整条命令按请求、回复分别保留 Top N。多键请求的总大小不能归给其中任意一个键。
type LargeCommand struct {
	TrafficOwner
	Proxy  string `json:"proxy,omitempty"`
	AtMS   int64  `json:"at_ms"`
	Keys   int    `json:"keys"`
	Slot   int    `json:"slot"`
	Input  uint64 `json:"input"`
	Output uint64 `json:"output"`
}

type LargeCommands struct {
	Requests []LargeCommand `json:"large_requests,omitempty"`
	Replies  []LargeCommand `json:"large_replies,omitempty"`
}

func rankCommand(rows []LargeCommand, x LargeCommand, input bool, limit int) []LargeCommand {
	compare := func(a, b LargeCommand) int {
		if input {
			return cmp.Compare(b.Input, a.Input)
		}
		return cmp.Compare(b.Output, a.Output)
	}
	if len(rows) == limit && compare(x, rows[len(rows)-1]) >= 0 {
		return rows
	}
	i, _ := slices.BinarySearchFunc(rows, x, compare)
	if len(rows) < limit {
		rows = append(rows, LargeCommand{})
	}
	copy(rows[i+1:], rows[i:])
	rows[i] = x
	return rows
}

func (t *LargeCommands) observe(x LargeCommand) {
	t.Requests = rankCommand(t.Requests, x, true, 16)
	t.Replies = rankCommand(t.Replies, x, false, 16)
}

func (t *LargeCommands) MergeLarge(x LargeCommands, addr string) {
	for _, r := range x.Requests {
		r.Proxy = addr
		t.Requests = rankCommand(t.Requests, r, true, 32)
	}
	for _, r := range x.Replies {
		r.Proxy = addr
		t.Replies = rankCommand(t.Replies, r, false, 32)
	}
}
