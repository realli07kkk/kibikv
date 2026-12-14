package topom

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	rt "github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
	"github.com/realli07kkk/kibikv/pkg/utils/redis"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

func newEngineTestTopom(t *testing.T, addrs ...string) *Topom {
	t.Helper()
	cfg := NewDefaultConfig()
	cfg.AdminAddr = "127.0.0.1:0"
	cfg.ProductName = "engine_test"
	cfg.ProductAuth = ""
	s := openTopomWithConfig(t, cfg)
	t.Cleanup(func() { s.Close() })
	for i, addr := range addrs {
		contextCreateGroup(t, s, statsTestGroup(i+1, addr))
	}
	return s
}

func TestSlotInspectionValkey(t *testing.T) {
	bin := migrationServerBinary(t)
	a, b := startMigrationRedis(t, bin, "--codis-enabled", "yes"), startMigrationRedis(t, bin, "--codis-enabled", "yes")
	s := newEngineTestTopom(t, a.addr, b.addr)
	key := "row:{orders}"
	id := int(proxy.Hash([]byte(key)) % MaxSlotNum)
	contextUpdateSlotMapping(t, s, &models.SlotMapping{Id: id, GroupId: 2})
	if err := a.c.Select(1); err != nil {
		t.Fatal(err)
	}
	a.do("SET", key, "sensitive")
	a.do("SET", "unassigned", "skip")
	api := newApiClient(s)
	path := api.encodeURL("/api/topom/slots/inspect/%s", api.xauth)
	for _, q := range []string{`{}`, `{"db":-1}`, `{"db":0,"group":99}`, `{"db":0,"check_index":true}`, `{"db":0,"addr":"not-managed"}`, `{"db":0,"after":1}`} {
		if rpc.ApiPutJson(path, json.RawMessage(q), nil) == nil {
			t.Fatal(q)
		}
	}
	if rpc.ApiPutJson(api.encodeURL("/api/topom/slots/inspect/bad"), map[string]int{"db": 0}, nil) == nil {
		t.Fatal("xauth")
	}
	var v slotInspection
	if e := rpc.ApiPutJson(path, map[string]int{"db": 0}, &v); e != nil || v.Incomplete || len(v.Nodes) != 2 || v.Nodes[0].Keys != 0 {
		t.Fatal(v, e)
	}
	v = slotInspection{}
	if e := rpc.ApiPutJson(path, json.RawMessage(`{"db":1,"group":1,"check_index":true}`), &v); e != nil || len(v.Nodes) != 1 {
		t.Fatal(v, e)
	}
	n := v.Nodes[0]
	if !v.Incomplete || n.Status != "ok" || n.Index != "ok" || n.AsyncStatus != "idle" || n.Misplaced != 1 || n.Skipped != 1 || len(n.Rows) != 1 || n.Rows[0] != (slotDifference{id, 2, 1}) {
		t.Fatalf("%+v", v)
	}
	if data, _ := json.Marshal(v); strings.Contains(string(data), key) || strings.Contains(string(data), "sensitive") {
		t.Fatal("泄露键值")
	}
	check := func(when time.Time, want bool) {
		r, err := s.healthReport(when)
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range r.Findings {
			if x.Code == "misplaced_keys" {
				if !want {
					t.Fatal(x)
				}
				return
			}
		}
		if want {
			t.Fatal("健康诊断缺少错分片记录")
		}
	}
	check(time.Now(), true)
	if e := rpc.ApiPutJson(path, map[string]int{"db": 0}, nil); e != nil {
		t.Fatal(e)
	}
	check(time.Now(), true)
	check(time.Now().Add(6*time.Minute), false)
	migrating := &models.SlotMapping{Id: id, GroupId: 2}
	migrating.Action.State = models.ActionMigrating
	migrating.Action.TargetId = 1
	contextUpdateSlotMapping(t, s, migrating)
	check(time.Now(), false)
	v = slotInspection{}
	if e := rpc.ApiPutJson(path, map[string]int{"db": 1}, &v); e != nil || v.Nodes[0].Skipped != 2 || v.Nodes[0].Misplaced != 0 {
		t.Fatal(v, e)
	}
}

func TestAsyncControlValkey(t *testing.T) {
	bin := migrationServerBinary(t)
	a, b := startMigrationRedis(t, bin, "--codis-enabled", "yes"), startMigrationRedis(t, bin, "--codis-enabled", "yes")
	s := newEngineTestTopom(t, a.addr, b.addr)
	key := "{async}key"
	sid := int(proxy.Hash([]byte(key)) % MaxSlotNum)
	a.do("SET", key, "val")
	if _, e := a.c.MigrateSlotAsync(sid, b.addr, &redis.MigrateSlotAsyncOption{Timeout: 5 * time.Second, MaxBulks: 10, MaxBytes: 65536, NumKeys: 1}); e != nil {
		t.Fatal(e)
	}
	db := 0
	v, e := s.inspectSlots(t.Context(), slotInspectRequest{DB: &db, Group: 1})
	if e != nil || len(v.Nodes) != 1 || v.Nodes[0].Async == nil {
		t.Fatal(v, e)
	}
	n := v.Nodes[0]
	if n.Async.Target != b.addr || n.AsyncStatus != "cached" {
		t.Fatal(n)
	}
	api := newApiClient(s)
	path := api.encodeURL("/api/topom/slots/async/%s", api.xauth)
	q := asyncControl{DB: &db, Group: 1, Topology: v.Topology, Action: "fence", RunID: n.RunID, Target: n.Async.Target, LastUse: n.Async.LastUse, Confirm: true}
	var r map[string]string
	if e = rpc.ApiPutJson(path, q, &r); e != nil || r["result"] != "fenced" {
		t.Fatal(r, e)
	}
	q.Action = "cancel"
	if rpc.ApiPutJson(path, q, nil) == nil {
		t.Fatal("未暂停")
	}
	s.SetSlotActionDisabled(true)
	for _, bad := range []func(*asyncControl){
		func(x *asyncControl) { x.Confirm = false }, func(x *asyncControl) { x.Group = 3 }, func(x *asyncControl) { x.LastUse++ }, func(x *asyncControl) { x.Target = "unknown" }, func(x *asyncControl) { x.RunID = "old" }, func(x *asyncControl) { x.DB = nil }, func(x *asyncControl) { x.Action = "delete" },
	} {
		copy := q
		bad(&copy)
		if rpc.ApiPutJson(path, copy, nil) == nil {
			t.Fatal("无效操作", copy)
		}
	}
	if e = rpc.ApiPutJson(path, q, &r); e != nil || r["result"] != "cancelled" {
		t.Fatal(r, e)
	}
	if rpc.ApiPutJson(path, q, nil) == nil {
		t.Fatal("重复取消")
	}
	if b.get(key) != "val" {
		t.Fatal("取消不应回滚已完成批次")
	}
}

func TestSlotInspectionFailureIsolation(t *testing.T) {
	bad := rt.NewServer(t, func(a []string) *rt.Resp {
		if a[0] == "INFO" {
			return rt.Bulk("server_name:valkey\r\nrun_id:r\r\nrole:master\r\nloading:0\r\n")
		}
		if a[0] == "SLOTSINFO" {
			return rt.Error("NOPERM internal-secret")
		}
		return nil
	})
	replica := rt.NewServer(t, nil)
	s := openTopom(t)
	defer s.Close()
	contextCreateGroup(t, s, statsTestGroup(1, bad.Addr(), replica.Addr()))
	db := 0
	v, e := s.inspectSlots(t.Context(), slotInspectRequest{DB: &db})
	if e != nil || !v.Incomplete || v.Nodes[0].Status != "denied" || len(replica.Commands()) != 0 {
		t.Fatal(v, e)
	}
	if data, _ := json.Marshal(v); strings.Contains(string(data), "secret") {
		t.Fatal("泄露节点错误")
	}
}
