package topom

import (
	"encoding/json"
	"maps"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
)

func replicaFixture(a, b string, now time.Time) (*models.Group, *statsSnapshot) {
	g := &models.Group{Id: 1, Servers: []*models.GroupServer{{Addr: a}, {Addr: b, DataCenter: "local", ReplicaGroup: true}}}
	servers := map[string]*RedisStats{a: {sampled: now, Stats: map[string]string{"run_id": "master-process", "role": "master", "master_replid": "history", "master_repl_offset": "100", "loading": "0"}},
		b: {sampled: now, Stats: map[string]string{"run_id": "replica-process", "role": "slave", "master_addr": a, "master_replid": "history", "slave_repl_offset": "95", "loading": "0", "master_link_status": "up", "master_sync_in_progress": "0"}}}
	return g, &statsSnapshot{servers: servers}
}
func TestReplicaSampleGuards(t *testing.T) {
	now := time.Now()
	g, st := replicaFixture("a", "b", now)
	build := func() proxy.ReplicaSample { return replicaSample(g, g.Servers[1], st, now, time.Second*10) }
	if v := build(); v.Lag != 5 || v.State != "ready" || v.Identity == "" {
		t.Fatal(v)
	}
	for k, v := range map[string]string{"run_id": "", "role": "master", "master_replid": "different", "master_addr": "x", "slave_repl_offset": "102", "loading": "1", "master_link_status": "down", "master_sync_in_progress": "1"} {
		m := st.servers["b"].Stats
		orig := m[k]
		m[k] = v
		if build().State == "ready" {
			t.Fatal(k)
		}
		m[k] = orig
	}
	st.servers["b"].sampled = now.Add(-time.Minute)
	if build().State != "stale" {
		t.Fatal("accepted stale")
	}
	g.PitrJobID = "pitr"
	if build().State != "topology" {
		t.Fatal("PITR")
	}
}

func TestReplicaSamplesDelivery(t *testing.T) {
	s := openTopom(t)
	defer s.Close()
	back := func(name string) string {
		return redistest.NewServer(t, func(args []string) *redistest.Resp {
			if strings.ToUpper(args[0]) == "GET" {
				return redistest.Bulk(name)
			}
			return redistest.OK()
		}).Addr()
	}
	a, b := back("primary"), back("replica")
	g, st := replicaFixture(a, b, time.Now())
	p, c := openConfiguredProxy(t, func(cfg *proxy.Config) { cfg.ProxyDataCenter = "local" })
	defer c.Shutdown()
	contextCreateProxy(t, s, p)
	contextCreateGroup(t, s, g)
	key := "one"
	if e := c.FillSlots(&models.Slot{Id: int(proxy.Hash([]byte(key)) % models.MaxSlotNum), BackendAddrGroupId: 1, BackendAddr: a, ReplicaGroups: [][]string{{b}}, ForwardMethod: models.ForwardSync}); e != nil {
		t.Fatal(e)
	}
	if e := c.Start(); e != nil {
		t.Fatal(e)
	}
	rev := int64(0)
	if v, e := s.policyView(proxy.ReadRoutingPolicy, &PolicyUpdate{Expected: &rev, Rules: json.RawMessage(`[{"id":"read","mode":"enforce","route":"prefer_replica","max_lag_bytes":5}]`)}); e != nil || v.Proxies[0].Status != "ready" {
		t.Fatal(v, e)
	}
	s.statsView.Store(st)
	s.sendReplicaSamples()
	if v, e := c.Policy(proxy.ReadRoutingPolicy, nil); e != nil || len(v.Replicas) != 1 || !v.Replicas[0].Local || v.Replicas[0].State != "ready" {
		t.Fatal(v, e)
	}
	n, e := net.DialTimeout("tcp", p.ProxyAddr, time.Second)
	if e != nil {
		t.Fatal(e)
	}
	conn := redis.NewConn(n, 4096, 4096)
	defer conn.Close()
	conn.ReaderTimeout = time.Second
	conn.WriterTimeout = time.Second
	get := func() string {
		if e := conn.EncodeMultiBulk([]*redis.Resp{redis.NewBulkBytes([]byte("GET")), redis.NewBulkBytes([]byte(key))}, true); e != nil {
			t.Fatal(e)
		}
		v, e := conn.Decode()
		if e != nil {
			t.Fatal(e)
		}
		return string(v.Value)
	}
	for until := time.Now().Add(2 * time.Second); get() != "replica"; {
		if time.Now().After(until) {
			t.Fatal("replica not used")
		}
		time.Sleep(5 * time.Millisecond)
	}
	next := &statsSnapshot{servers: maps.Clone(st.servers)}
	next.servers[b] = &RedisStats{Timeout: true}
	s.statsView.Store(next)
	time.Sleep(2 * time.Millisecond)
	s.sendReplicaSamples()
	if got := get(); got != "primary" {
		t.Fatalf("lost replica, got %s", got)
	}
}
