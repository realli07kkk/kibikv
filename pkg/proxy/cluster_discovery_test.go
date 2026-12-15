package proxy

import (
	"fmt"
	"net"
	"strconv"
	"strings"
	"testing"

	"github.com/realli07kkk/kibikv/pkg/internal/testslots"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
)

func TestClusterDiscoveryLogicalSlots(t *testing.T) {
	for _, v := range testslots.Vectors(t) {
		if got := logicalKeySlot(v.Key); got != v.Logical || Hash(v.Key) != v.Hash {
			t.Fatalf("logical/physical slot contract changed %q", v.Key)
		}
	}
	for k, want := range map[string]int64{"": 0, "foo": 12182, "123456789": 12739, "{}": 15257, "foo{}bar{abc}": 12623, "\x00\xff": 7920, "x{\x00\xff}a": 7920, "{abc": 444, "{": 4092, "😄": 2827, "{foo}bar": 12182} {
		if got := logicalKeySlot([]byte(k)); got != want {
			t.Errorf("%q got %d want %d", k, got, want)
		}
	}
	if MaxSlotNum != 1024 || Hash([]byte("a{}b")) != 0 {
		t.Fatal("internal slot contract changed")
	}
	for _, addr := range []string{"a:0", "noport", ":19000", "node:99999", "a@1:2", "a\r\nb:3", "host foo:1234"} {
		if _, _, ok := discoveryAddress(addr); ok {
			t.Fatal(addr)
		}
	}
}

func TestClusterDiscoverySnapshot(t *testing.T) {
	c := newProxyConfig()
	c.ClusterDiscoveryEnabled = true
	if c.Validate() == nil {
		t.Fatal("discovery without NODES")
	}
	c.ClusterNodesCompat = ClusterNodesCompatAll
	c.EtcdRegisterOnline = true
	self := &models.Proxy{Token: "self", ProxyAddr: "[::1]:13000"}
	l := newFakeOnlineLister(models.OnlineRecord{Token: "n1", Addr: "node-a:13001"}, models.OnlineRecord{Token: "n2", Addr: "127.0.0.2:13000"}, models.OnlineRecord{Token: "bad", Addr: "a\r\nb:1"})
	p := newClusterNodesProvider(c, self, l)
	defer p.Close()
	if e := p.refresh(); e != nil {
		t.Fatal(e)
	}
	read := func(cmd string) *redis.Resp {
		r := &Request{OpStr: "CLUSTER", Multi: queryArgs("CLUSTER", cmd)}
		if e := p.handleRequestCluster(r); e != nil {
			t.Fatal(e)
		}
		return r.Resp
	}
	slots := read("slots")
	shards := read("sHaRdS")
	info := read("INFO")
	if len(slots.Array) != 3 || len(shards.Array) != 3 || !strings.Contains(string(info.Value), "cluster_known_nodes:3\r\n") {
		t.Fatal(slots, shards, info)
	}
	if slots != read("SLOTS") || shards != read("SHARDS") || l.callCount() != 1 {
		t.Fatal("per request rebuild")
	}
	nodes := p.snapshot()
	assertClusterSlotCoverage(t, nodes)
	for i, n := range nodes {
		s := slots.Array[i].Array
		if len(s) != 3 || string(s[0].Value) != strconv.Itoa(n.SlotStart) || string(s[1].Value) != strconv.Itoa(n.SlotEnd) {
			t.Fatal(i, s)
		}
		ep := s[2].Array
		if len(ep) != 3 || net.JoinHostPort(string(ep[0].Value), string(ep[1].Value)) != n.Addr || string(ep[2].Value) != n.ID {
			t.Fatal(i, ep)
		}
		a := shards.Array[i].Array
		if len(a) != 4 || string(a[0].Value) != "slots" || string(a[2].Value) != "nodes" || len(a[3].Array) != 1 || a[1].Array[0] != s[0] || a[1].Array[1] != s[1] || string(a[3].Array[0].Array[1].Value) != n.ID {
			t.Fatal(i, a)
		}
	}
	l.setListError(fmt.Errorf("disconnected"))
	if p.refresh() == nil || slots != read("slots") {
		t.Fatal("lost snapshot")
	}
	l.setListError(nil)
	l.setRecords()
	if e := p.refresh(); e != nil || len(read("slots").Array) != 1 || len(slots.Array) != 3 {
		t.Fatal(e)
	}
}

func TestClusterDiscoverySession(t *testing.T) {
	cfg := newProxyConfig()
	cfg.ProxyAddr = "127.0.0.1:0"
	cfg.SessionAuth = "secret"
	cfg.ProxyRawPassthrough = true
	cfg.ClusterNodesCompat = ClusterNodesCompatSelf
	cfg.ClusterDiscoveryEnabled = true
	cfg.SentinelDiscoveryEnabled = true
	p, addr := openStartedProxy(t, cfg)
	defer p.Close()
	c := dialProxy(t, addr)
	defer c.Close()
	call := func(a ...string) *redis.Resp { return proxyCall(t, c, a...) }
	for _, a := range [][]string{{"SENTINEL", "get-master-addr-by-name", cfg.ProductName}, {"CLUSTER", "SLOTS"}, {"READONLY"}} {
		streamRespErrorContains(t, call(a...), "NOAUTH")
	}
	if !call("AUTH", "secret").IsString() {
		t.Fatal("auth")
	}
	for _, a := range [][]string{{"SENTINEL", "masters"}, {"CLUSTER", "FAILOVER"}, {"CLUSTER", "slots", "x"}, {"CLUSTER", "keyslot"}, {"CLUSTER", "nodes\r\n+OK"}, {"READONLY", "y"}} {
		r := call(a...)
		if !r.IsError() || strings.ContainsAny(string(r.Value), "\n\r") {
			t.Fatal(r)
		}
	}
	for _, cmd := range []string{"readOnly", "readWrite"} {
		if v := call(cmd); !v.IsString() || string(v.Value) != "OK" {
			t.Fatal(v)
		}
	}
	e := call("Sentinel", "get-master-addr-by-name", cfg.ProductName)
	if !e.IsArray() || len(e.Array) != 2 || net.JoinHostPort(string(e.Array[0].Value), string(e.Array[1].Value)) != addr {
		t.Fatal(e)
	}
	if p := call("Sentinel", "get-primary-addr-by-name", cfg.ProductName); !p.IsArray() || len(p.Array) != 2 || net.JoinHostPort(string(p.Array[0].Value), string(p.Array[1].Value)) != addr {
		t.Fatal(p)
	}
	if v := call("Sentinel", "get-master-addr-by-name", "unknown"); !v.IsArray() || v.Array != nil {
		t.Fatal(v)
	}
	if v := call("CLUSTER", "keyslot", "foo"); !v.IsInt() || string(v.Value) != "12182" {
		t.Fatal(v)
	}
}

func TestClusterDiscoveryACL(t *testing.T) {
	be := redistest.NewServer(t, func(a []string) *redis.Resp {
		if a[0] == "ACL" && len(a) >= 5 && a[3] == "CLUSTER" && a[4] == "SLOTS" {
			return redistest.Bulk("access denied")
		}
		return redistest.OK()
	})
	d := newTestRouterWith(t, be.Addr(), func(c *Config) {
		c.CodisACLEnabled = true
		c.ClusterNodesCompat = ClusterNodesCompatSelf
		c.ClusterDiscoveryEnabled = true
		c.SentinelDiscoveryEnabled = true
	})
	if e := d.SetACL(aclTestACL(1, true, "app_ro", "secret")); e != nil {
		t.Fatal(e)
	}
	s := &Session{config: d.config}
	s.setACLIdentity(aclTestIdentity(1))
	streamRespErrorContains(t, streamCall(t, s, d, "CLUSTER", "SLOTS"), "NOPERM")
	streamRespErrorContains(t, streamCall(t, s, d, "SENTINEL", "get-master-addr-by-name", d.config.ProductName), "NOPERM")
	if !streamCall(t, s, d, "READONLY").IsString() || be.CountCommand("ACL") != 3 || be.CountCommand("READONLY") != 0 {
		t.Fatal(be.Commands())
	}
}

func TestClusterDiscoveryReactor(t *testing.T) {
	be := redistest.NewServer(t, nil)
	d := newReactorTestRouter(t, be.Addr(), func(c *Config) {
		c.ProxyRawPassthrough = true
		c.ClusterNodesCompat = ClusterNodesCompatSelf
		c.ClusterDiscoveryEnabled = true
		c.SentinelDiscoveryEnabled = true
	})
	d.clusterNodes = newClusterNodesProvider(d.config, &models.Proxy{Token: "t", ProxyAddr: "127.0.0.1:9000"}, nil)
	_, addr := startReactorEngine(t, d, reactorOptions{})
	c := dialReactorTest(t, addr)
	c.send("CLUSTER", "shards")
	c.send("READWRITE")
	c.send("SENTINEL", "get-master-addr-by-name", d.config.ProductName)
	if len(c.reply().Array) != 1 || c.replyValue() != "OK" || len(c.reply().Array) != 2 || be.CountCommand("SENTINEL") != 0 {
		t.Fatal(be.Commands())
	}
}
