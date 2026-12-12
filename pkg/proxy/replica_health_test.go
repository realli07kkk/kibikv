package proxy

import (
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

func TestReplicaRecoveryAndLag(t *testing.T) {
	var set *replicaSet
	node := ReplicaSample{Group: 1, State: "ready", Address: "replica", Primary: "primary", Identity: "a"}
	rule := &readRule{ReadRoute: ReadRoute{MaxLag: 200, SoftLag: 100}}
	send := func(at int64, want int) *replicaCandidate {
		t.Helper()
		next := &replicaSet{at: at, until: at + 10000, nodes: map[string]*replicaCandidate{}}
		node.Sampled = at
		node.Until = at + 10000
		n := newReplicaCandidate(node, set, next)
		next.nodes[node.Address] = n
		set = next
		if got := n.weight(rule); got != want {
			t.Fatalf("at %d lag %d: weight %d want %d %#v", at, node.Lag, got, want, n.points)
		}
		return n
	}
	send(1, 100)
	node.Lag = 150
	n := send(2, 50)
	count := 0
	for i := range 65536 {
		if n.accepts(uint(i), 50) {
			count++
		}
	}
	if count != 32768 {
		t.Fatal(count)
	}
	node.Lag = 220
	send(3, 0)
	node.Lag = 90
	send(4, 25)
	send(4, 25)
	send(4, 25)
	send(5, 50)
	send(6, 75)
	n = send(7, 100)
	n.health.fail(8)
	if n.weight(rule) != 0 {
		t.Fatal("failure ignored")
	}
	send(999, 0)
	send(1010, 25)
	node.Identity = "b"
	other := send(1020, 0)
	if n.health == other.health {
		t.Fatal("new identity shared failures")
	}
	n.health.fail(5000)
	send(1030, 25)
	node.State = "sync"
	send(1040, 0)
	node.State = "ready"
	send(1050, 25)
	send(1060, 50)
	send(12000, 25)
	if e := ValidatePolicy(ReadRoutingPolicy, json.RawMessage(`[{"id":"rule","mode":"observe","route":"prefer_replica","max_lag_bytes":10,"soft_lag_bytes":10}]`)); e == nil {
		t.Fatal("invalid lag accepted")
	}
}

func TestReplicaFailureSignals(t *testing.T) {
	b := &BackendConn{}
	for _, test := range []struct {
		op, msg     string
		err         error
		acl, failed bool
	}{
		{"GET", "LOADING busy", nil, false, true}, {"GET", "MASTERDOWN disconnected", nil, true, true},
		{"GET", "NOPERM no", nil, true, false}, {"GET", "WRONGTYPE key", nil, false, false},
		{"EVAL_RO", "MASTERDOWN fake", nil, false, false}, {"GET", "", ErrBackendConnReset, false, true},
		{"GET", "", ErrRequestIsBroken, false, false}, {"GET", "", ErrBackendConnReset, true, false},
	} {
		for _, raw := range []bool{false, true} {
			h := new(replicaHealth)
			r := &Request{OpStr: test.op, readHealth: h}
			if test.acl {
				r.ACLIdentity = &SessionACLIdentity{Username: "a"}
			}
			if raw {
				rb := redis.NewRawBuffer([]byte("-" + test.msg + "\r\n"))
				rb.Type = redis.TypeError
				b.setRawResponse(r, rb, test.err)
				r.RawResp.Swap(nil).Release()
			} else {
				b.setResponse(r, redis.NewErrorf("%s", test.msg), test.err)
			}
			if (h.failures.Load() > 0) != test.failed {
				t.Fatal(test, raw)
			}
		}
	}
}

func TestReplicaHealthConcurrent(t *testing.T) {
	h := new(replicaHealth)
	var wg sync.WaitGroup
	n := replicaCandidate{ReplicaSample: ReplicaSample{State: "ready"}, health: h}
	for i := range 12 {
		wg.Go(func() {
			for j := range 1000 {
				h.fail(int64(i*1000 + j))
				_ = n.weight(nil)
			}
		})
	}
	wg.Wait()
	if h.failedAt.Load() != 11999 || h.failures.Load() != 12000 {
		t.Fatal("lost errors")
	}
}
func BenchmarkReplicaDecision(b *testing.B) {
	n := &replicaCandidate{ReplicaSample: ReplicaSample{State: "ready", Lag: 77}, health: new(replicaHealth)}
	for i := range n.points {
		n.points[i] = replicaPoint{time.Now().UnixMilli(), 77}
	}
	rule := &readRule{ReadRoute: ReadRoute{SoftLag: 50, MaxLag: 100}}
	b.ReportAllocs()
	for b.Loop() {
		_ = n.accepts(200, n.weight(rule))
	}
}
