package topom

import (
	"cmp"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/utils/redis"
)

type serverLogQuery struct {
	kind, command, order, role, node string
	group, limit                     int
	minimum, since                   int64
}

func parseServerLogs(v url.Values) (serverLogQuery, error) {
	q := serverLogQuery{kind: v.Get("kind"), order: v.Get("order"), role: v.Get("role"), command: strings.ToUpper(v.Get("command")), node: v.Get("node"), limit: 50}
	if q.kind == "" {
		q.kind = "slow"
	}
	if !slices.Contains([]string{"slow", "large-request", "large-reply"}, q.kind) ||
		!slices.Contains([]string{"", "time", "value"}, q.order) || !slices.Contains([]string{"", "primary", "replica"}, q.role) ||
		len(q.command) > 64 || len(q.node) > 256 {
		return q, fmt.Errorf("invalid log query")
	}
	for k, a := range v {
		if len(a) != 1 {
			return q, fmt.Errorf("duplicate log parameter")
		}
		switch k {
		case "kind", "command", "order", "role", "node", "forward":
			continue
		case "limit", "group", "minimum", "since":
			n, e := strconv.ParseInt(a[0], 10, 64)
			if e != nil || n < 0 {
				return q, fmt.Errorf("invalid log parameter")
			}
			switch k {
			case "limit":
				if n < 1 || n > 100 {
					return q, fmt.Errorf("expected 1 to 100 records")
				}
				q.limit = int(n)
			case "group":
				if n > models.MaxGroupId {
					return q, fmt.Errorf("invalid group")
				}
				q.group = int(n)
			case "minimum":
				q.minimum = n
			case "since":
				q.since = n
			}
		default:
			return q, fmt.Errorf("unknown log parameter")
		}
	}
	return q, nil
}

type ServerLogEntry struct {
	DiagnosticNode
	ID      string `json:"id"`
	At      int64  `json:"at"`
	Value   int64  `json:"value"`
	Command string `json:"command"`
	Argc    int    `json:"argc"`
}
type ServerLogNode struct {
	DiagnosticNode
	Status  string `json:"status"`
	Source  string `json:"source,omitempty"`
	Scanned int    `json:"scanned"`
	Invalid int    `json:"invalid"`
	Matched int    `json:"matched"`
}
type ServerLogs struct {
	Kind      string           `json:"kind"`
	At        int64            `json:"at"`
	Responded int              `json:"responded"`
	Matched   int              `json:"matched"`
	Nodes     []ServerLogNode  `json:"nodes"`
	Rows      []ServerLogEntry `json:"rows"`
}

func parseLogEntry(node DiagnosticNode, data any) (ServerLogEntry, bool) {
	fields, ok := data.([]any)
	if !ok || len(fields) < 4 {
		return ServerLogEntry{}, false
	}
	id, a := fields[0].(int64)
	at, b := fields[1].(int64)
	value, c := fields[2].(int64)
	args, d := fields[3].([]any)
	if !a || !b || !c || !d || id < 0 || at < 0 || at > 253402300799 || value < 0 || len(args) == 0 {
		return ServerLogEntry{}, false
	}
	name, ok := args[0].(string)
	if !ok {
		return ServerLogEntry{}, false
	}
	return ServerLogEntry{DiagnosticNode: node, ID: strconv.FormatInt(id, 10), At: at, Value: value, Command: proxy.DiagnosticCommand(name), Argc: len(args)}, true
}

// 不回传原始错误或日志参数。后端错误可能包含账号、命令参数和地址。
func diagnosticFailure(err error) string {
	msg := strings.ToUpper(err.Error())
	switch {
	case strings.Contains(msg, "NOPERM"), strings.Contains(msg, "NOAUTH"), strings.Contains(msg, "WRONGPASS"):
		return "denied"
	case strings.Contains(msg, "UNKNOWN COMMAND"), strings.Contains(msg, "UNKNOWN SUBCOMMAND"), strings.Contains(msg, "UNSUPPORTED"):
		return "unsupported"
	case strings.Contains(msg, "TIMEOUT"), strings.Contains(msg, "DEADLINE EXCEEDED"):
		return "timeout"
	default:
		return "unavailable"
	}
}

func (s *Topom) readServerLogs(q serverLogQuery, node DiagnosticNode, budget time.Duration) (*ServerLogNode, []ServerLogEntry) {
	n := &ServerLogNode{DiagnosticNode: node, Status: "unavailable"}
	c, e := redis.NewClientWithAuthIdentity(node.Address, s.config.BackendAuthIdentity(), max(time.Millisecond, budget/5))
	if e != nil {
		n.Status = diagnosticFailure(e)
		return n, nil
	}
	defer c.Close()
	var data any
	// Valkey 的 slow 两个接口读同一个环，仅在旧命令不存在时重试另一个名称。
	if q.kind == "slow" {
		n.Source = "SLOWLOG"
		data, e = c.Do("SLOWLOG", "GET", q.limit)
	}
	if q.kind != "slow" || e != nil && redis.IsRedisCommandError(e) && diagnosticFailure(e) == "unsupported" {
		n.Source = "COMMANDLOG"
		data, e = c.Do("COMMANDLOG", "GET", q.limit, q.kind)
	}
	if e != nil {
		n.Status = diagnosticFailure(e)
		return n, nil
	}
	raw, ok := data.([]any)
	if !ok || len(raw) > q.limit {
		n.Status = "malformed"
		return n, nil
	}
	n.Status = "ok"
	n.Scanned = len(raw)
	var rows []ServerLogEntry
	for _, entry := range raw {
		v, ok := parseLogEntry(node, entry)
		if !ok {
			n.Invalid++
			continue
		}
		if v.Value < q.minimum || v.At < q.since || q.command != "" && v.Command != q.command {
			continue
		}
		rows = append(rows, v)
	}
	n.Matched = len(rows)
	if n.Scanned == 0 {
		n.Status = "empty"
	} else if n.Invalid > 0 {
		n.Status = "malformed"
	}
	return n, rows
}

func (s *Topom) serverLogs(q serverLogQuery) (*ServerLogs, error) {
	if !s.serverLogMu.TryLock() {
		return nil, fmt.Errorf("another log query is running")
	}
	defer s.serverLogMu.Unlock()
	snap, e := s.readTopoSnapshot()
	if e != nil {
		return nil, e
	}
	nodes := diagnosticNodes(snap)
	for addr, n := range nodes {
		if q.group != 0 && n.Group != q.group || q.role != "" && n.Role != q.role || q.node != "" && addr != q.node {
			delete(nodes, addr)
		}
	}
	if len(nodes) == 0 && q.node != "" {
		return nil, fmt.Errorf("unknown or filtered node")
	}
	view := &ServerLogs{Kind: q.kind, At: time.Now().Unix(), Rows: []ServerLogEntry{}, Nodes: []ServerLogNode{}}
	var mu sync.Mutex
	targets := slices.Sorted(maps.Keys(nodes))
	states := collectDiagnostic(targets, func(addr string, budget time.Duration) *ServerLogNode {
		n, rows := s.readServerLogs(q, nodes[addr], budget)
		if len(rows) > 0 {
			mu.Lock()
			view.Rows = append(view.Rows, rows...)
			slices.SortFunc(view.Rows, func(a, b ServerLogEntry) int {
				if q.order == "value" && a.Value != b.Value {
					return cmp.Compare(b.Value, a.Value)
				}
				if a.At != b.At {
					return cmp.Compare(b.At, a.At)
				}
				if a.Address != b.Address {
					return cmp.Compare(a.Address, b.Address)
				}
				if len(a.ID) != len(b.ID) {
					return cmp.Compare(len(b.ID), len(a.ID))
				}
				return cmp.Compare(b.ID, a.ID)
			})
			view.Rows = view.Rows[:min(len(view.Rows), q.limit)]
			mu.Unlock()
		}
		return n
	})
	for _, t := range targets {
		v := states[t]
		if v == nil {
			v = &ServerLogNode{DiagnosticNode: nodes[t], Status: "timeout"}
		}
		if v.Status == "ok" || v.Status == "empty" {
			view.Responded++
		}
		view.Matched += v.Matched
		view.Nodes = append(view.Nodes, *v)
	}
	return view, nil
}

func (s *apiServer) ServerLogs(w http.ResponseWriter, r *http.Request) {
	if e := s.verifyXAuth(r); e != nil {
		s.writeError(w, e)
		return
	}
	q, e := parseServerLogs(r.URL.Query())
	if e != nil {
		s.writeError(w, e)
		return
	}
	v, e := s.topom.serverLogs(q)
	if e != nil {
		s.writeError(w, e)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	s.writeJSON(w, v)
}
