package proxy

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
)

func routingServer(t *testing.T, name string) *redistest.Server {
	return redistest.NewServer(t, func(args []string) *redistest.Resp {
		switch strings.ToUpper(args[0]) {
		case "MGET":
			items := make([]*redistest.Resp, len(args)-1)
			for i := range items {
				items[i] = redistest.Bulk(name)
			}
			return redistest.Array(items...)
		case "SET", "GET", "EVAL_RO", "EVAL", "EVALSHA_RO":
			return redistest.Bulk(name)
		}
		return redistest.OK()
	})
}
func TestReadRoutingEngines(t *testing.T) {
	for _, reactor := range []bool{false, true} {
		for _, raw := range []bool{false, true} {
			t.Run(fmt.Sprintf("reactor=%v/raw=%v", reactor, raw), func(t *testing.T) {
				primary, local, remote := routingServer(t, "primary"), routingServer(t, "local"), routingServer(t, "remote")
				d, addr := policyTestRouter(t, reactor, raw, primary.Addr())
				d.config.ProxyMultiKeyAggregate = true
				key := "{x}1"
				spec := &models.Slot{BackendAddrGroupId: 2, BackendAddr: primary.Addr(), ReplicaGroups: [][]string{{primary.Addr(), remote.Addr()}, {local.Addr()}}}
				fillStreamSlot(t, d, key, spec)
				for _, server := range []*redistest.Server{local, remote, primary} {
					waitBackendConn(t, d, server.Addr(), true)
				}
				s := &Proxy{model: &models.Proxy{StartTime: "start"}, router: d}
				base := time.Now().UnixMilli() - 1000
				publish := func(rev int64, fields string) ReplicaSamples {
					p := models.Policy{Kind: ReadRoutingPolicy, Revision: rev, Rules: json.RawMessage(`[{"id":"reads","mode":"enforce","max_lag_bytes":128,` + fields + `}]`)}
					if err := d.applyPolicy("proxy", p); err != nil {
						t.Fatal(err)
					}
					now := base + rev*100
					samples := ReplicaSamples{Start: "start", At: now, PolicyVersion: PolicyVersion{Revision: rev, Digest: p.Digest()}}
					for i, sv := range []*redistest.Server{remote, local} {
						samples.Nodes = append(samples.Nodes, ReplicaSample{Address: sv.Addr(), State: "ready", Identity: "id", Primary: primary.Addr(), Local: i == 1, Group: 2, Sampled: now, Until: now + 10000, Lag: 64})
					}
					return samples
				}
				w := dialReactorTest(t, addr)
				want := func(result string, args ...string) {
					t.Helper()
					w.send(args...)
					if got := w.replyValue(); got != result {
						t.Fatalf("%s: got %q want %s", args[0], got, result)
					}
				}
				samples := publish(1, `"route":"local_dc_first","read_only_lua":true`)
				want("primary", "GET", key)
				if err := s.applyReplicaSamples(samples); err != nil {
					t.Fatal(err)
				}
				if err := s.applyReplicaSamples(samples); err == nil {
					t.Fatal("out of order")
				}
				want("local", "GET", key)
				want("local", "EVAL_RO", "return 1", "1", key)
				want("primary", "EVAL", "return 1", "1", key)
				want("primary", "SET", key, "v")
				w.send("MGET", key, "{x}2")
				if v := w.reply(); len(v.Array) != 2 || string(v.Array[1].Value) != "local" {
					t.Fatal(v)
				}
				stats := d.policyStatus(ReadRoutingPolicy).Counters[0]
				if stats.Matched != 4 || stats.Reads.Local != 3 || stats.Reads.Fallback != 1 || stats.Reads.Replica != 3 {
					t.Fatal(stats, stats.Reads)
				}
				samples = publish(2, `"route":"prefer_replica","primary_after_write_ms":60000`)
				samples.Nodes[0].Lag = 129
				if err := s.applyReplicaSamples(samples); err != nil {
					t.Fatal(err)
				}
				want("local", "GET", key)
				want("primary", "SET", key, "v")
				want("primary", "GET", key)
				samples = publish(3, `"route":"replica_only"`)
				w.send("GET", key)
				if got := w.replyValue(); !strings.Contains(got, "no eligible replica") {
					t.Fatal(got)
				}
				samples.Nodes[0].State = "sync"
				samples.Nodes[1].State = "identity"
				if err := s.applyReplicaSamples(samples); err != nil {
					t.Fatal(err)
				}
				w.send("GET", key)
				if got := w.replyValue(); !strings.Contains(got, "no eligible replica") {
					t.Fatal(got)
				}
				samples = publish(4, `"route":"weighted","primary_weight":1,"replica_weight":1`)
				if err := s.applyReplicaSamples(samples); err != nil {
					t.Fatal(err)
				}
				for step := 1; step <= 4; step++ {
					for _, v := range d.replicaView() {
						if v.Weight != step*25 {
							t.Fatal("recovery", step, v)
						}
					}
					if step < 4 {
						samples.At++
						for i := range samples.Nodes {
							samples.Nodes[i].Sampled++
						}
						if err := s.applyReplicaSamples(samples); err != nil {
							t.Fatal(err)
						}
					}
				}
				n := 0
				for range 10 {
					w.send("GET", key)
					if w.replyValue() == "primary" {
						n++
					}
				}
				if n != 5 {
					t.Fatal(n)
				}
				fillStreamSlot(t, d, key, spec)
				want("primary", "GET", key)
				if d.replicaView()[0].State != "topology" {
					t.Fatal("old topology")
				}
				samples = publish(5, `"route":"primary_only"`)
				want("primary", "GET", key)
				samples.Start = "wrong"
				if s.applyReplicaSamples(samples) == nil {
					t.Fatal("wrong process")
				}
			})
		}
	}
}

func BenchmarkReadRoutingMatch(b *testing.B) {
	p, err := compileReadPolicy([]byte(`[{"id":"x","mode":"enforce","route":"primary_only","match":{"command":"GET","user":"default"}}]`))
	if err != nil {
		b.Fatal(err)
	}
	r := &Request{OpStr: "GET", rawRequest: true, RawKey: []byte("a")}
	b.ReportAllocs()
	for b.Loop() {
		r.readRule = nil
		f := requestFacts{r: r}
		p.selectRule(&f)
	}
}
func TestReadRoutingValidation(t *testing.T) {
	for _, bad := range []string{`"route":"invalid"`, `"route":"weighted","primary_weight":1`, `"route":"replica_only","primary_after_write_ms":1`, `"route":"prefer_replica","match":{"command":"SET"}`, `"route":"prefer_replica","match":{"command":"EVAL_RO"}`, `"route":"prefer_replica","max_lag_bytes":-1`} {
		if e := ValidatePolicy(ReadRoutingPolicy, json.RawMessage(`[{"id":"x","mode":"enforce",`+bad+`}]`)); e == nil {
			t.Fatal(bad)
		}
	}
	p, e := compileReadPolicy([]byte(`[{"id":"O","mode":"observe","route":"replica_only"},{"id":"rep","mode":"enforce","route":"replica_only","match":{"user":"reader"}},{"id":"primary","mode":"enforce","priority":2,"route":"primary_only","match":{"command":"GET","user":"reader"}}]`))
	if e != nil {
		t.Fatal(e)
	}
	for _, test := range []struct{ user, op, want string }{{"reader", "GET", "primary"}, {"reader", "HGET", "rep"}, {"other", "GET", ""}} {
		r := &Request{OpStr: test.op, ACLIdentity: &SessionACLIdentity{Username: test.user}, Multi: redisMultiBulk(test.op, "abc")}
		p.selectRule(&requestFacts{r: r})
		if r.readRule == nil && test.want != "" || r.readRule != nil && r.readRule.ID != test.want {
			t.Fatal(test)
		}
	}
	if p.rules[1].matched.Load() != 3 {
		t.Fatal("observe")
	}
}

func TestReadRoutingStrictMigration(t *testing.T) {
	var calls atomic.Int32
	backend := redistest.NewServer(t, func(_ []string) *redistest.Resp { calls.Add(1); return redistest.OK() })
	d := NewRouter(newProxyConfig())
	defer d.Close()
	for _, method := range []int{models.ForwardSync, models.ForwardSemiAsync} {
		fillStreamSlot(t, d, "k", &models.Slot{BackendAddr: backend.Addr(), MigrateFrom: backend.Addr(), ForwardMethod: method})
		r := &Request{OpStr: "GET", Multi: redisMultiBulk("GET", "k"), readRule: &readRule{ReadRoute: ReadRoute{Route: "replica_only"}}}
		if err := d.dispatch(r); err != errNoReplica || calls.Load() != 0 {
			t.Fatal(err, calls.Load())
		}
	}
}

func TestReadRoutingPartialBatch(t *testing.T) {
	started := make(chan struct{}, 1)
	finish := make(chan struct{})
	primary := routingServer(t, "primary")
	replica := redistest.NewServer(t, func(args []string) *redistest.Resp {
		if strings.ToUpper(args[0]) == "MGET" {
			started <- struct{}{}
			<-finish
			return redistest.Array(redistest.Bulk("first"))
		}
		return redistest.OK()
	})
	d, addr := policyTestRouter(t, true, true, primary.Addr())
	fillStreamSlot(t, d, "a", &models.Slot{BackendAddr: primary.Addr(), BackendAddrGroupId: 1, ReplicaGroups: [][]string{{replica.Addr()}}})
	waitBackendConn(t, d, replica.Addr(), true)
	s := &Proxy{model: &models.Proxy{StartTime: "start"}, router: d}
	p := models.Policy{Kind: ReadRoutingPolicy, Revision: 1, Rules: json.RawMessage(`[{"id":"x","mode":"enforce","route":"replica_only"}]`)}
	if e := d.applyPolicy("test", p); e != nil {
		t.Fatal(e)
	}
	now := time.Now().UnixMilli()
	if e := s.applyReplicaSamples(ReplicaSamples{Start: "start", At: now, PolicyVersion: PolicyVersion{Revision: 1, Digest: p.Digest()}, Nodes: []ReplicaSample{{Address: replica.Addr(), State: "ready", Identity: "id", Primary: primary.Addr(), Group: 1, Sampled: now, Until: now + 10000}}}); e != nil {
		t.Fatal(e)
	}
	w := dialReactorTest(t, addr)
	defer func() {
		select {
		case <-finish:
		default:
			close(finish)
		}
	}()
	w.send("MGET", "a", "b")
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("no partial dispatch")
	}
	w.assertNothingReceived(10*time.Millisecond, "shared batch must drain")
	close(finish)
	if got := w.replyValue(); !strings.HasPrefix(got, "TRYAGAIN") {
		t.Fatal(got)
	}
	w.send("SET", "b", "new")
	if got := w.replyValue(); got != "primary" {
		t.Fatal(got)
	}
}

func TestReadLuaExcludesFunctions(t *testing.T) {
	p, err := compileReadPolicy([]byte("[{\"id\":\"r\",\"mode\":\"enforce\",\"route\":\"replica_only\",\"read_only_lua\":true}]"))
	if err != nil {
		t.Fatal(err)
	}
	r := &Request{Multi: redisMultiBulk("FCALL_RO", "f", "1", "k")}
	r.OpStr, r.OpFlag, _ = getOpInfo(r.Multi)
	p.selectRule(&requestFacts{r: r})
	if r.readRule != nil || p.rules[0].matched.Load() != 0 {
		t.Fatal("函数应固定访问主库")
	}
}
