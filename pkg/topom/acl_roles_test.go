package topom

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

func TestACLRoleMembershipValkey(t *testing.T) {
	bin := migrationServerBinary(t)
	a := startMigrationRedis(t, bin)
	b := startMigrationRedis(t, bin)
	s := newEngineTestTopom(t, a.addr, b.addr)
	api := newApiClient(s)
	path := api.encodeURL("/api/topom/acl/%s", api.xauth)
	rev := int64(0)
	roles := []*models.ACLRole{{Name: "events", Rules: []string{"+publish", "&events:*"}}, {Name: "reader", Rules: []string{"+get", "~demo:*"}}}
	input := aclTestUpdate("demo")
	input.Rules = []string{"role=reader,events", "+ping"}
	q := &ACLUpdateRequest{ExpectedRevision: &rev, Enabled: true, Users: []*ACLUserUpdate{input}, Roles: &roles}
	var v ACLView
	if e := rpc.ApiPutJson(path, q, &v); e != nil || v.Revision != 1 || len(v.Roles) != 2 {
		t.Fatal(e, v)
	}
	if data, _ := json.Marshal(v); strings.Contains(string(data), "secret") || strings.Contains(string(data), "password_hashes") {
		t.Fatal("returned credentials")
	}
	check := func(n *migrationRedis, cmd, key string, allowed bool) {
		t.Helper()
		args := []any{"DRYRUN", "demo", cmd, key}
		if cmd == "PUBLISH" {
			args = append(args, "value")
		}
		result, e := n.c.Do("ACL", args...)
		if (e == nil && result == "OK") != allowed {
			t.Fatal(cmd, key, allowed, result, e)
		}
	}
	for _, n := range []*migrationRedis{a, b} {
		check(n, "GET", "demo:1", true)
		check(n, "GET", "other", false)
		check(n, "PUBLISH", "events:1", true)
		check(n, "PUBLISH", "alerts:1", false)
		if !strings.Contains(fmt.Sprint(n.do("ACL", "GETROLE", "events")), "demo") {
			t.Fatal("missing member")
		}
	}
	input.NewPassword = ""
	rev = v.Revision
	roles[0].Rules = []string{"+publish", "&alerts:*"}
	roles[1].Rules = []string{"+get", "~only:*"}
	if e := rpc.ApiPutJson(path, q, &v); e != nil || v.Revision != 2 {
		t.Fatal(v, e)
	}
	check(a, "GET", "demo:1", false)
	check(a, "GET", "only:1", true)
	check(b, "PUBLISH", "events:1", false)
	check(b, "PUBLISH", "alerts:1", true)
	q.Roles = nil
	rev = v.Revision
	if e := rpc.ApiPutJson(path, q, &v); e != nil || v.Revision != 3 || len(v.Roles) != 2 {
		t.Fatal(e, v)
	}
	roles = []*models.ACLRole{}
	q.Roles = &roles
	rev = v.Revision
	if e := rpc.ApiPutJson(path, q, nil); e == nil {
		t.Fatal("cannot remove assigned role")
	}
	input.Rules = []string{"+ping"}
	if e := rpc.ApiPutJson(path, q, nil); e != nil {
		t.Fatal(e)
	}
	if a.do("ACL", "GETROLE", "events") != nil || b.do("ACL", "GETROLE", "reader") != nil {
		t.Fatal("not removed")
	}
	check(a, "GET", "only:1", false)
}

func TestACLRoleConflictAndRecovery(t *testing.T) {
	a := startMigrationRedis(t, migrationServerBinary(t))
	s := newEngineTestTopom(t, a.addr)
	a.do("ACL", "SETROLE", "outside", "+ping")
	rev := int64(0)
	roles := []*models.ACLRole{{Name: "outside", Rules: []string{"+get", "~*"}}}
	user := aclTestUpdate("managed")
	q := &ACLUpdateRequest{ExpectedRevision: &rev, Enabled: true, Roles: &roles, Users: []*ACLUserUpdate{user}}
	if _, e := s.UpdateACL(q); e == nil || a.do("ACL", "GETUSER", "managed") != nil {
		t.Fatal(e)
	}
	roles[0].Name = "owned"
	user.Rules = []string{"role=owned", "+bad_command"}
	if _, e := s.UpdateACL(q); e == nil || a.do("ACL", "GETROLE", "owned") == nil {
		t.Fatal(e)
	}
	if e := s.loadPendingACL(); e != nil {
		t.Fatal(e)
	}
	if _, e := s.SyncACL(); e != nil {
		t.Fatal(e)
	}
	if a.do("ACL", "GETROLE", "owned") != nil || a.do("ACL", "GETROLE", "outside") == nil {
		t.Fatal("incorrect role recovery")
	}
	api := newApiClient(s)
	path := api.encodeURL("/api/topom/acl/%s", api.xauth)
	for _, payload := range []string{`null`, `[null]`, `[{"name":"r","name":"b","rules":["+get"]}]`, `[{"name":"r","rules":["role=a"]}]`, `[{"name":"r","rules":["on"]}]`, `[{"name":"r","rules":[">secret"]}]`, `[{"name":"r","rules":["+ping"]},{"name":"r","rules":["+get"]}]`} {
		if e := rpc.ApiPutJson(path, json.RawMessage(`{"expected_revision":0,"users":[],"enabled":true,"roles":`+payload+"}"), nil); e == nil {
			t.Fatal(payload)
		}
	}
}
