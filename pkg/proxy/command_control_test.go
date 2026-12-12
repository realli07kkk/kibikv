package proxy

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

func TestCommandControlMatchAndValidation(t *testing.T) {
	for _, v := range []string{
		`"commands":["SET","set"]`, `"commands":["AUTH"]`, `"commands":["QUIT"]`, `"commands":["FLUSHALL"]`,
		`"commands":["MYSTERY"]`, `"commands":["CLIENT|invalid"]`, `"commands":["SET|SECRET"]`, `"commands":["@unknown"],"match":{"key":"x"}`,
		`"commands":["GET"],"match":{"command":"SET"}`, `"commands":[]`,
	} {
		if _, e := compileCommandPolicy([]byte(`[{"id":"a","mode":"enforce","action":"deny",` + v + "}]")); e == nil {
			t.Fatal(v)
		}
	}
	if _, e := compileCommandPolicy([]byte(`[{"id":"a","mode":"enforce","action":"allow","commands":["MSET"],"match":{"key":"a"}}]`)); e == nil {
		t.Fatal("partial allow on multi-key")
	}
	p, err := compileCommandPolicy([]byte(`[
 {"id":"exception","mode":"enforce","action":"allow","priority":10,"commands":["DEL"],"match":{"user":"admin","source":"192.0.2.0/24","db":0},"expires_at":80},
 {"id":"prevent","mode":"enforce","action":"deny","commands":["DEL","mset","@script"],"match":{"key_type":"prefix","key":"private:"}},
 {"id":"other","mode":"enforce","action":"deny","commands":["@unknown","CLIENT|KILL"]},
 {"id":"observe","mode":"observe","action":"deny","commands":["@write"]}
 ]`))
	if err != nil {
		t.Fatal(err)
	}
	allow := func(user string, now int64, args ...string) bool {
		r := &Request{Multi: redisMultiBulk(args...), ACLIdentity: &SessionACLIdentity{Username: user}}
		r.OpStr, r.OpFlag, _ = getOpInfo(r.Multi)
		return p.allow(&requestFacts{ip: netip.MustParseAddr("192.0.2.10"), r: r}, now)
	}
	if !allow("admin", 60, "DEL", "private:k") || allow("admin", 80, "DEL", "private:k") || allow("reader", 60, "DEL", "other", "private:k") ||
		allow("user", 0, "EVAL", "return 1", "1", "private:a") || !allow("user", 0, "EVAL", "private:body", "0") ||
		!allow("user", 0, "MSET", "a", "private:value") || allow("user", 0, "MSET", "a", "v", "private:b", "u") ||
		allow("admin", 20, "CUSTOM", "a") || !allow("admin", 20, "CLIENT", "INFO") || allow("admin", 20, "CLIENT", "kILL", "ID", "9") {
		t.Fatal(p.counters())
	}
	if x := p.counters(); x[0].Matched != 1 || x[1].Rejected != 4 || x[2].Rejected != 2 || x[3].WouldReject != 8 {
		t.Fatal(x)
	}
}
func TestCommandControlEngines(t *testing.T) {
	for _, reactor := range []bool{false, true} {
		for _, raw := range []bool{false, true} {
			t.Run(fmt.Sprintf("reactor=%t/raw=%t", reactor, raw), func(t *testing.T) {
				be := newReactorGateServer(t)
				be.set(func(a []string) *redis.Resp {
					if a[0] == "GET" {
						return redis.NewBulkBytes([]byte(a[1]))
					}
					return RespOK
				}, nil)
				d, addr := policyTestRouter(t, reactor, raw, be.Addr())
				p := models.Policy{Kind: CommandControlPolicy, Revision: 1, Rules: json.RawMessage(`[
 {"id":"protect","mode":"enforce","action":"deny","commands":["GET","SET","MSET","CLIENT|LIST","UNLINK"],"targets":["one"]},
 {"id":"probe","mode":"observe","action":"deny","match":{"command":"get"}}
 ]`)}
				if err := d.applyPolicy("one", p); err != nil {
					t.Fatal(err)
				}
				if err := d.qpsLimiter.SetLimit(1, 100, time.Now()); err != nil {
					t.Fatal(err)
				}
				if err := d.configureTrace(tracePolicy(RequestMatch{Command: "GET"}), time.Now()); err != nil {
					t.Fatal(err)
				}
				a := dialReactorTest(t, addr)
				a.send("GET", "private")
				a.send("SET", "private", "value")
				a.send("MSET", "one", "v1", "two", "v2")
				a.send("CLIENT", "list")
				a.send("SELECT", "0")
				for i, want := range []string{commandDenied, commandDenied, commandDenied, commandDenied, "OK"} {
					if got := a.replyValue(); got != want {
						t.Fatal(i, got)
					}
				}
				for _, args := range be.commands() {
					if args[0] == "SET" || args[0] == "MSET" || args[0] == "GET" {
						t.Fatal("sent denied command", args)
					}
				}
				if got := d.qpsLimiter.Stats(); got.Accepted != 1 {
					t.Fatal(got)
				}
				if got := d.policyStatus(p.Kind); got.Counters[0].Rejected != 4 || got.Counters[1].WouldReject != 1 {
					t.Fatal(got)
				}
				end := time.Now().Add(time.Second)
				for d.traceSnapshot(time.Now()).Accepted == 0 && time.Now().Before(end) {
					time.Sleep(time.Millisecond)
				}
				if v := d.traceSnapshot(time.Now()); len(v.Records) != 1 || v.Records[0].ErrorCode != "COMMAND_DENIED" {
					t.Fatal(v)
				}
				if e := d.applyPolicy("one", models.Policy{Kind: p.Kind, Revision: 2, Rules: json.RawMessage("[]")}); e != nil {
					t.Fatal(e)
				}
				a.send("GET", "ok")
				if got := a.replyValue(); got != "ok" {
					t.Fatal(got)
				}
			})
		}
	}
}
func TestCommandControlAuthOrder(t *testing.T) {
	cfg := newProxyConfig()
	cfg.SessionAuth = "secret"
	s, addr := openStartedProxy(t, cfg)
	defer s.Close()
	if err := s.router.applyPolicy("one", models.Policy{Kind: CommandControlPolicy, Revision: 1, Rules: json.RawMessage(`[{"id":"block","mode":"enforce","action":"deny","commands":["@all"]}]`)}); err != nil {
		t.Fatal(err)
	}
	c := dialReactorTest(t, addr)
	c.send("GET", "key")
	c.send("AUTH", "secret")
	c.send("GET", "key")
	for _, want := range []string{"NOAUTH Authentication required", "OK", commandDenied} {
		if got := c.replyValue(); got != want {
			t.Fatal(got, want)
		}
	}
}
