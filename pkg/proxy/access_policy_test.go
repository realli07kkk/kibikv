package proxy

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"testing"

	"github.com/realli07kkk/kibikv/pkg/models"
)

func TestAccessPolicyDecisions(t *testing.T) {
	rules := []byte(`[
 {"id":"staff","mode":"enforce","action":"whitelist","groups":["office"],"targets":["a"]},
 {"id":"other","mode":"enforce","action":"whitelist","sources":["2001:db8::/32"],"targets":["a"]},
 {"id":"deny","mode":"enforce","action":"deny","sources":["192.0.2.1"],"priority":3,"starts_at":20,"expires_at":40},
 {"id":"test","mode":"observe","action":"deny","sources":["2001:db8::1","192.0.2.1"]},
 {"id":"office","action":"group","sources":["192.0.2.0/24","127.0.0.1"]}
 ]`)
	for _, tt := range []struct {
		ip                         string
		at                         int64
		rule                       string
		allowed, observe, fallback bool
	}{
		{"::ffff:192.0.2.1", 20, "deny", false, true, false},
		{"192.0.2.1", 19, "staff", true, true, false},
		{"192.0.2.1", 40, "staff", true, true, false},
		{"2001:db8::1", 30, "other", true, true, false},
		{"203.0.113.22", 30, "staff", false, false, true},
		{"127.0.0.1", 35, "staff", true, false, false},
	} {
		m, e := PreviewAccess(rules, tt.ip, []string{"a", "b"}, tt.at)
		d := m["a"]
		if e != nil || d.Allowed != tt.allowed || d.Rule != tt.rule || d.Fallback != tt.fallback || d.WouldDeny != tt.observe || (!m["b"].Allowed) != (tt.rule == "deny") {
			t.Fatal(tt, m, e)
		}
	}
	p, e := compileAccessPolicy(rules)
	if e != nil {
		t.Fatal(e)
	}
	d := new(Router)
	p.install(d, "a")
	ip := netip.MustParseAddr("192.0.2.1")
	if p.decide(ip, 30, "", true).Allowed || p.counters()[0].Rejected != 1 {
		t.Fatal("priority")
	}
	if p.decide(netip.MustParseAddr("2001:db8::1"), 31, "", true).WouldDeny == false || p.counters()[3].WouldReject != 2 {
		t.Fatal(p.counters())
	}
}
func TestAccessPolicyValidation(t *testing.T) {
	for _, bad := range []string{
		`[{"id":"a","mode":"observe","action":"allow"}]`,
		`[{"id":"a","mode":"enforce","action":"whitelist","groups":["wrong"]}]`,
		`[{"id":"a","mode":"enforce","action":"deny","sources":["192.0.2.1/24"]}]`,
		`[{"id":"a","mode":"enforce","action":"whitelist","sources":["1.1.1.1","1.1.1.1/32"]}]`,
		`[{"id":"a","action":"group","sources":["127.0.0.1"],"groups":["a"]}]`,
		`[{"id":"a","mode":"observe","action":"group","sources":["::1"],"disabled":true}]`,
		`[{"id":"a","mode":"observe","action":"block","sources":["*"]}]`,
	} {
		if e := ValidatePolicy(AccessPolicy, json.RawMessage(bad)); e == nil {
			t.Fatal(bad)
		}
	}
	if _, e := PreviewAccess([]byte("[]"), "10.0.0.0/8", nil, 123); e == nil {
		t.Fatal("preview network")
	}
}
func TestAccessPolicyEngines(t *testing.T) {
	for _, reactor := range []bool{false, true} {
		t.Run(fmt.Sprint(reactor), func(t *testing.T) {
			be := newReactorGateServer(t)
			d, addr := policyTestRouter(t, reactor, true, be.Addr())
			apply := func(kind string, rev int64, rules string) {
				t.Helper()
				if e := d.applyPolicy("p", models.Policy{Kind: kind, Revision: rev, Rules: json.RawMessage(rules)}); e != nil {
					t.Fatal(e)
				}
			}
			connect := func() {
				t.Helper()
				c := dialReactorTest(t, addr)
				c.send("SELECT", "0")
				if got := c.replyValue(); got != "OK" {
					t.Fatal(got)
				}
			}
			active := dialReactorTest(t, addr)
			active.send("SELECT", "0")
			if got := active.replyValue(); got != "OK" {
				t.Fatal(got)
			}
			apply(AccessPolicy, 1, `[{"id":"a","mode":"observe","action":"whitelist","sources":["192.0.2.0/24"]}]`)
			connect()
			if d.policyStatus(AccessPolicy).Counters[0].WouldReject != 1 {
				t.Fatal("observe")
			}
			apply(ConnectionPolicy, 1, `[{"id":"connections","mode":"enforce","new_per_second":1}]`)
			apply(AccessPolicy, 2, `[{"id":"a","mode":"enforce","action":"whitelist","sources":["192.0.2.0/24"]}]`)
			if got := dialReactorTest(t, addr).replyValue(); got != "ERR proxy access denied" {
				t.Fatal(got)
			}
			active.send("SELECT", "0")
			if got := active.replyValue(); got != "OK" {
				t.Fatal("existing client evicted", got)
			}
			if d.policyStatus(ConnectionPolicy).Counters[0].Matched != 0 || d.policyStatus(AccessPolicy).Counters[0].Rejected != 1 {
				t.Fatal("connection budget consumed")
			}
			apply(AccessPolicy, 3, `[]`)
			connect()
		})
	}
}
