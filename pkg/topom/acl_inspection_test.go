package topom

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

func TestACLManagedInspectionAndRepair(t *testing.T) {
	bin := migrationServerBinary(t)
	a, b := startMigrationRedis(t, bin), startMigrationRedis(t, bin)
	s := newEngineTestTopom(t, a.addr, b.addr)
	roles := []*models.ACLRole{{Name: "reader", Rules: []string{"+get", "~order:*"}}}
	user := aclTestUpdate("app")
	user.Rules = []string{"role=reader", "+ping"}
	rev := int64(0)
	if _, e := s.UpdateACL(&ACLUpdateRequest{ExpectedRevision: &rev, Roles: &roles, Enabled: true, Users: []*ACLUserUpdate{user}}); e != nil {
		t.Fatal(e)
	}
	api := newApiClient(s)
	inspect := func() *aclInspection {
		t.Helper()
		var v aclInspection
		if e := rpc.ApiGetJson(api.encodeURL("/api/topom/acl/inspect/%s", api.xauth), &v); e != nil || len(v.Nodes) != 2 || !v.Baseline {
			t.Fatal(e, v)
		}
		return &v
	}
	request := func(v *aclInspection) aclRepair {
		n := v.Nodes[1]
		return aclRepair{n.Group, &n.Index, n.RunID, n.Digest, v.Topology, v.Revision, "REPAIR"}
	}
	repair := func(q aclRepair) error {
		return rpc.ApiPutJson(api.encodeURL("/api/topom/acl/repair/%s", api.xauth), q, nil)
	}
	v := inspect()
	if v.Distinct != 1 || v.Nodes[1].Drift || len(v.Nodes[1].Roles) != 1 || v.Nodes[1].Roles[0].Members != 1 {
		t.Fatal(v)
	}
	b.do("ACL", "SETUSER", "outside", "on", "nopass", "+ping")
	v = inspect()
	if v.Distinct != 2 || v.Nodes[1].Drift || repair(request(v)) == nil {
		t.Fatal("unmanaged accounts should not trigger repair", v)
	}
	b.do("ACL", "SETROLE", "reader", "+set")
	s.refreshACLInspection()
	v = s.aclInspection.Load()
	if v == nil || !v.Nodes[1].Drift || v.Nodes[0].Drift {
		t.Fatal(v)
	}
	report, e := s.healthReport(time.Now())
	data, _ := json.Marshal(report)
	if e != nil || !strings.Contains(string(data), "acl_drift") {
		t.Fatal("no alert", e)
	}
	q := request(v)
	b.do("ACL", "DELUSER", "app")
	b.do("ACL", "DELROLE", "reader")
	if repair(q) == nil {
		t.Fatal("stale repair")
	}
	v = inspect()
	if !v.Nodes[1].Drift || v.Nodes[1].Missing != 2 {
		t.Fatal(v)
	}
	q = request(v)
	q.RunID = "wrong"
	if repair(q) == nil {
		t.Fatal("wrong generation")
	}
	if e := repair(request(v)); e != nil {
		t.Fatal(e)
	}
	v = inspect()
	if v.Nodes[1].Drift || v.Distinct != 2 || b.do("ACL", "GETUSER", "outside") == nil || a.do("ACL", "GETUSER", "outside") != nil {
		t.Fatal("bad scope", v)
	}
	if _, e := b.c.Do("AUTH", "sensitive-attempt", "not-a-password"); e == nil {
		t.Fatal("expected failure")
	}
	var logs []aclDenial
	if e := rpc.ApiGetJson(api.encodeURL("/api/topom/acl/log/%s", api.xauth)+"?group=2&index=0", &logs); e != nil || len(logs) == 0 || logs[0].Reason != "auth" {
		t.Fatal(logs, e)
	}
	if s.currentACLInspection(v.Topology, v.Revision, v.At+151) != nil {
		t.Fatal("expired")
	}
	if strings.Contains(fmt.Sprint(logs), "sensitive") {
		t.Fatal("not redacted")
	}
}

func TestACLLogSanitization(t *testing.T) {
	raw := []any{[]any{"object", "secret-key", "username", "secret-user", "client-info", "secret-addr", "count", int64(1), "timestamp-last-updated", int64(123), "reason", "secret-object", "context", "secret-input"}}
	logs, ok := parseACLDenials(raw)
	b, _ := json.Marshal(logs)
	if !ok || strings.Contains(string(b), "secret") || logs[0].Reason != "unknown" {
		t.Fatal(logs)
	}
	if _, ok := parseACLDenials([]any{[]any{"reason", "command"}}); ok {
		t.Fatal("malformed")
	}
}
