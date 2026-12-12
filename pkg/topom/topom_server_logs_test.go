package topom

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/realli07kkk/kibikv/pkg/models"
	rt "github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

func logTestRow(id, at, n, op string) *rt.Resp {
	return rt.Array(rt.Int(id), rt.Int(at), rt.Int(n), rt.Array(rt.Bulk(op), rt.Bulk("secret-key"), rt.Bulk("secret-value")),
		rt.Bulk("192.0.2.88:1234"), rt.Bulk("secret-service"))
}

func TestServerLogsAPI(t *testing.T) {
	s := openTopom(t)
	defer s.Close()
	a := rt.NewServer(t, func(args []string) *rt.Resp {
		switch strings.ToUpper(args[0]) {
		case "SLOWLOG":
			return rt.Array(logTestRow("45", "20", "100", "get"), logTestRow("44", "19", "900", "secret-operation"))
		case "COMMANDLOG":
			return rt.Array(logTestRow("1", "20", "1048576", "MGET"))
		}
		return nil
	})
	b := rt.NewServer(t, func(args []string) *rt.Resp {
		switch strings.ToUpper(args[0]) {
		case "SLOWLOG":
			return rt.Error("ERR unknown command 'SLOWLOG'")
		case "COMMANDLOG":
			if args[3] == "slow" {
				return rt.Array(logTestRow("999", "21", "500", "SET"))
			}
			return rt.Array([]*rt.Resp{}...)
		}
		return nil
	})
	denied := rt.NewServer(t, func(args []string) *rt.Resp {
		if args[0] == "SLOWLOG" || args[0] == "COMMANDLOG" {
			return rt.Error("NOPERM secret-denied")
		}
		return nil
	})
	contextCreateGroup(t, s, &models.Group{Id: 2, Servers: []*models.GroupServer{{Addr: a.Addr()}, {Addr: b.Addr()}}})
	contextCreateGroup(t, s, &models.Group{Id: 3, Servers: []*models.GroupServer{{Addr: denied.Addr()}}})
	api := newApiClient(s)
	path := api.encodeURL("/api/topom/diagnostics/server-logs/%s", api.xauth)
	get := func(q string) ServerLogs {
		t.Helper()
		var v ServerLogs
		if err := rpc.ApiGetJson(path+q, &v); err != nil {
			t.Fatal(err)
		}
		data, _ := json.Marshal(v)
		if strings.Contains(string(data), "secret") || strings.Contains(string(data), "192.0.2.88") {
			t.Fatal("leaked log arguments")
		}
		return v
	}
	for _, q := range []string{"?limit=-1", "?limit=200", "?limit=1&limit=2", "?node=bad", "?kind=RESET", "?foo=1"} {
		if rpc.ApiGetJson(path+q, new(ServerLogs)) == nil {
			t.Fatal(q)
		}
	}
	if rpc.ApiGetJson(api.encodeURL("/api/topom/diagnostics/server-logs/bad"), new(ServerLogs)) == nil {
		t.Fatal("xauth")
	}
	v := get("?limit=2&forward=test")
	if v.Responded != 2 || v.Matched != 3 || len(v.Nodes) != 3 || len(v.Rows) != 2 || v.Rows[0].Command != "SET" || v.Rows[1].ID != "45" ||
		v.Rows[1].Command != "GET" || v.Rows[0].Group != 2 || v.Rows[0].Role != "replica" {
		t.Fatalf("%+v", v)
	}
	for _, x := range v.Nodes {
		if x.Group == 3 && x.Status != "denied" || x.Address == b.Addr() && x.Source != "COMMANDLOG" {
			t.Fatal(x)
		}
	}
	v = get("?group=2&minimum=300&order=value")
	if len(v.Rows) != 2 || v.Rows[0].Command != "(unknown)" || v.Rows[0].Value != 900 {
		t.Fatal(v)
	}
	v = get("?command=get&since=20&role=primary")
	if len(v.Rows) != 1 || len(v.Nodes) != 2 || v.Rows[0].Argc != 3 {
		t.Fatal(v)
	}
	if denied.CountCommand("COMMANDLOG") != 0 || a.CountCommand("COMMANDLOG") != 0 {
		t.Fatal("duplicate or unauthorized fallback")
	}
	v = get("?kind=large-reply&group=2")
	if v.Responded != 2 || len(v.Rows) != 1 || v.Rows[0].Value != 1048576 || v.Rows[0].Command != "MGET" {
		t.Fatal(v)
	}
	for _, srv := range []*rt.Server{a, b, denied} {
		for _, args := range srv.Commands() {
			switch strings.ToUpper(args[0]) {
			case "PING", "HELLO", "AUTH":
				continue
			case "SLOWLOG", "COMMANDLOG":
				if args[1] == "GET" && (args[2] == "2" || args[2] == "50") {
					continue
				}
			}
			t.Fatal("unexpected probe", args[0])
		}
	}
}

func TestServerLogsMalformed(t *testing.T) {
	for _, data := range []any{nil, []any{}, []any{int64(1), int64(1), int64(-1), []any{"SET"}}, []any{int64(1), int64(1), int64(4), []any{nil}}} {
		if _, ok := parseLogEntry(DiagnosticNode{}, data); ok {
			t.Fatal(data)
		}
	}
}
