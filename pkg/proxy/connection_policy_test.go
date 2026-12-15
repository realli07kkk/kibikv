package proxy

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
)

func TestConnectionPolicyLimits(t *testing.T) {
	for _, rules := range []string{`[{"id":"a","mode":"observe"}]`, `[{"id":"a","mode":"enforce","burst":1,"max_online":9}]`,
		`[{"id":"a","mode":"observe","max_online":1,"source":"bad"}]`, `[{"id":"a","mode":"observe","new_per_second":-1}]`} {
		if e := ValidatePolicy(ConnectionPolicy, json.RawMessage(rules)); e == nil {
			t.Fatal(rules)
		}
	}
	p, e := compileConnectionPolicy([]byte(`[
        {"id":"s","mode":"observe","max_online":1},
        {"id":"c","mode":"enforce","source":"192.0.2.0/24","max_online":2,"new_per_second":2,"burst":1,"expires_at":3},
        {"id":"local","mode":"enforce","source":"192.0.2.9","priority":1,"max_online":5}
    ]`))
	if e != nil {
		t.Fatal(e)
	}
	a, b := netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("192.0.2.2")
	at := time.Unix(1, 0)
	if !p.allow(a, 1, at) || p.allow(a, 0, at) || !p.allow(b, 0, at) || p.allow(a, 0, at.Add(499*time.Millisecond)) ||
		!p.allow(a, 0, at.Add(500*time.Millisecond)) || p.allow(a, 2, at.Add(time.Second)) || !p.allow(a, 2, at.Add(2*time.Second)) ||
		!p.allow(netip.MustParseAddr("192.0.2.9"), 3, at) || !p.allow(netip.MustParseAddr("::1"), 7, at) {
		t.Fatal(p.counters())
	}
	v := p.counters()
	if v[0].Matched != 1 || v[1].WouldReject != 5 || v[2].Rejected != 3 {
		t.Fatal(v)
	}
}

func TestConnectionPolicyBoundedSources(t *testing.T) {
	p, e := compileConnectionPolicy([]byte(`[{"id":"r","mode":"enforce","new_per_second":1}]`))
	if e != nil {
		t.Fatal(e)
	}
	ip := netip.MustParseAddr("2001:db8::")
	at := time.Now()
	for range maxConnectionSources {
		if !p.allow(ip, 0, at) {
			t.Fatal(ip)
		}
		ip = ip.Next()
	}
	if p.allow(ip, 0, at) || p.counters()[0].Saturated != 1 || !p.allow(ip, 0, at.Add(time.Second)) || len(p.rules[0].sources) > maxConnectionSources {
		t.Fatal(p.counters())
	}
}

func TestConnectionPolicyEngines(t *testing.T) {
	for _, reactor := range []bool{false, true} {
		t.Run(fmt.Sprint(reactor), func(t *testing.T) {
			be := newReactorGateServer(t)
			d, addr := policyTestRouter(t, reactor, true, be.Addr())
			a := dialReactorTest(t, addr)
			a.send("SELECT", "0")
			if got := a.replyValue(); got != "OK" {
				t.Fatal(got)
			}
			apply := func(rev int64, s string) {
				t.Helper()
				if e := d.applyPolicy("p", models.Policy{Kind: ConnectionPolicy, Revision: rev, Rules: json.RawMessage(s)}); e != nil {
					t.Fatal(e)
				}
			}
			apply(1, `[{"id":"r","mode":"enforce","max_online":1}]`)
			const denied = "ERR proxy connection limit exceeded"
			if v := dialReactorTest(t, addr).replyValue(); v != denied {
				t.Fatal(v)
			}
			a.send("SELECT", "0")
			if got := a.replyValue(); got != "OK" {
				t.Fatal("existing connection evicted", got)
			}
			a.c.Close()
			ip := netip.MustParseAddr("127.0.0.1")
			for deadline := time.Now().Add(2 * time.Second); ; {
				d.sessions.registry.RLock()
				n := d.sessions.online[ip]
				d.sessions.registry.RUnlock()
				if n == 0 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("slot was not released")
				}
				time.Sleep(time.Millisecond)
			}
			b := dialReactorTest(t, addr)
			b.send("SELECT", "0")
			if got := b.replyValue(); got != "OK" {
				t.Fatal(got)
			}
			rule := `[{"id":"r","mode":"enforce","new_per_second":1}]`
			apply(2, rule)
			c := dialReactorTest(t, addr)
			c.send("SELECT", "0")
			if got := c.replyValue(); got != "OK" {
				t.Fatal(got)
			}
			c.c.Close()
			apply(2, rule)
			if v := dialReactorTest(t, addr).replyValue(); v != denied {
				t.Fatal(v)
			}
			apply(3, "[]")
			e := dialReactorTest(t, addr)
			e.send("SELECT", "0")
			if got := e.replyValue(); got != "OK" {
				t.Fatal(got)
			}
		})
	}
}
