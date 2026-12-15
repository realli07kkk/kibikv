package cluster

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/realli07kkk/kibikv/tools/kibikv-bench/internal/keyspace"
)

func testSpec() *Spec {
	return &Spec{Status: "ready", Product: "bench", Groups: []GroupSpec{
		{GID: 7, Servers: []ServerSpec{{Addr: "node2:6379", Role: "master"}, {Addr: "node3:6380", Role: "replica"}}},
		{GID: 11, Servers: []ServerSpec{{Addr: "node3:6379", Role: "master"}}},
		{GID: 32, Servers: []ServerSpec{{Addr: "empty:6379", Role: "master"}}},
	}}
}

func testDashboardStats() map[string]any {
	slots := make([]map[string]any, keyspace.MaxSlotNum)
	for i := range slots {
		gid := 7
		if i%4 == 1 {
			gid = 11
		}
		slots[i] = map[string]any{"id": i, "group_id": gid, "action": map[string]any{}}
	}
	return map[string]any{
		"slots": slots,
		"group": map[string]any{"models": []map[string]any{
			{"id": 7, "servers": []map[string]any{{"server": "node3:6380"}, {"server": "node2:6379", "replica_group": true}}},
			{"id": 11, "servers": []map[string]any{{"server": "node3:6379"}}},
			{"id": 32, "servers": []map[string]any{{"server": "empty:6379"}}},
		}},
	}
}

func TestDashboardPromotionAndStandby(t *testing.T) {
	s := testSpec()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/api/topom/stats/test-token" {
			t.Errorf("unexpected request %v", r.URL.Path)
		}
		json.NewEncoder(w).Encode(testDashboardStats())
	}))
	defer server.Close()
	s.Dashboard = &DashboardSpec{Addr: strings.TrimPrefix(server.URL, "http://")}
	s.XAuth = "test-token"
	ctrl := NewControl(s, "", "")
	top, err := ctrl.FetchTopology()
	sm, live := top.Map, err == nil && top.Source == "dashboard"
	if !live || len(sm.Shards) != 2 || sm.Shards[0].Target != "node3:6380" || sm.SlotsPer[0] != 768 || sm.SlotToShard[1] != 1 {
		t.Fatalf("active shards=%v slots=%v live=%v", sm.Shards, sm.SlotsPer, live)
	}
}

func TestDashboardRejectsUnsafeMap(t *testing.T) {
	for _, tc := range []string{"missing", "duplicate", "invalid", "foreign-owner", "migrating", "pending", "promoting", "pitr", "unlisted-master", "stale", "locked", "sentinel", "unavailable"} {
		t.Run(tc, func(t *testing.T) {
			data := testDashboardStats()
			slots := data["slots"].([]map[string]any)
			group := data["group"].(map[string]any)["models"].([]map[string]any)[0]
			switch tc {
			case "missing":
				delete(slots[0], "id")
			case "duplicate":
				slots[1]["id"] = 0
			case "invalid":
				slots[2]["id"] = 1.2
			case "foreign-owner":
				slots[2]["group_id"] = 99
			case "migrating":
				slots[3]["action"] = map[string]any{"state": "pending", "target_id": 11}
			case "pending":
				data["coordinator"] = map[string]any{"pending_slots": 1}
			case "promoting":
				group["promoting"] = map[string]string{"state": "preparing"}
			case "pitr":
				group["pitr_job_id"] = "job"
			case "unlisted-master":
				group["servers"] = []map[string]any{{"server": "other:6379"}}
			case "stale":
				group["out_of_sync"] = true
			case "locked":
				slots[0]["locked"] = true
			case "sentinel":
				data["sentinels"] = map[string]any{"masters": map[string]string{"7": "node2:6379"}}
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc == "unavailable" {
					http.Error(w, "broken", 503)
					return
				}
				json.NewEncoder(w).Encode(data)
			}))
			defer server.Close()
			s := testSpec()
			s.Dashboard = &DashboardSpec{Addr: strings.TrimPrefix(server.URL, "http://")}
			ctrl := NewControl(s, "", "")
			top, err := ctrl.FetchTopology()
			if err == nil {
				t.Fatalf("%s should not produce usable routes: %v", tc, top.Map.Shards)
			}
		})
	}
}

func TestStaticThreeGroupsMatchSetupCluster(t *testing.T) {
	s := testSpec()
	top, err := NewControl(s, "", "").FetchTopology()
	if err != nil {
		t.Fatal(err)
	}
	sm, live := top.Map, top.Source == "dashboard"
	if live || fmt.Sprint(sm.SlotsPer) != "[341 341 342]" {
		t.Fatalf("slots=%v live=%v", sm.SlotsPer, live)
	}
}
