package proxy

import (
	"bufio"
	"crypto/rand"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
)

func TestRolloutDrainPreservesSessions(t *testing.T) {
	cfg := newProxyConfig()
	cfg.ProxyAddr = "127.0.0.1:0"
	cfg.ProxyRolloutEnabled = true
	p, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if e := p.Start(); e != nil {
		t.Fatal(e)
	}
	c := NewApiClient(p.model.AdminAddr)
	if _, e := c.Rollout(nil); e == nil {
		t.Fatal("unauthenticated")
	}
	c.SetXAuth(cfg.ProductName, cfg.ProductAuth, p.model.Token)
	connect := func() net.Conn {
		n, e := net.DialTimeout("tcp", p.model.ProxyAddr, 2*time.Second)
		if e != nil {
			t.Fatal(e)
		}
		n.SetDeadline(time.Now().Add(5 * time.Second))
		t.Cleanup(func() { n.Close() })
		return n
	}
	selectDB := func(n net.Conn, want string) {
		t.Helper()
		fmt.Fprint(n, "*2\r\n$6\r\nSELECT\r\n$1\r\n0\r\n")
		got, e := bufio.NewReader(n).ReadString('\n')
		if got != want+"\r\n" || e != nil {
			t.Fatal(got, e)
		}
	}
	old := connect()
	selectDB(old, "+OK")
	v, err := c.Rollout(nil)
	if err != nil || !v.Ready || len(v.Artifact) != 64 || v.Clients != 1 || v.Boot == "" || v.Draining {
		t.Fatal(v, err)
	}
	d := &Drain{Lease: rand.Text(), Boot: v.Boot}
	if _, e := c.Rollout(&Drain{Boot: "old", Lease: d.Lease}); e == nil {
		t.Fatal("wrong boot accepted")
	}
	v, err = c.Rollout(d)
	if err != nil || !v.Draining || v.Clients != 1 || v.Expires < time.Now().Unix()+175 {
		t.Fatal(v, err)
	}
	selectDB(old, "+OK")
	selectDB(connect(), "-ERR proxy draining")
	if _, e := c.Rollout(&Drain{Lease: rand.Text(), Boot: v.Boot, Release: true}); e == nil {
		t.Fatal("other owner")
	}
	if v, e := p.drain(nil, time.Now().Add(4*time.Minute)); e != nil || v.Draining {
		t.Fatal("expired lease", v, e)
	}
	d.Release = true
	if v, e := c.Rollout(d); e != nil || v.Draining {
		t.Fatal(v, e)
	}
	selectDB(connect(), "+OK")
}

func TestRolloutDisabledAndRouteProof(t *testing.T) {
	p, _ := openProxy(t)
	defer p.Close()
	if _, e := p.drain(&Drain{Lease: rand.Text(), Boot: p.router.sessions.boot}, time.Now()); e == nil {
		t.Fatal("enabled by default")
	}
	slots := make([]*models.Slot, MaxSlotNum)
	for i := range slots {
		slots[i] = &models.Slot{Id: i, BackendAddr: "b", BackendAddrGroupId: 1}
	}
	x := RouteDigest(slots, false)
	slots[0].DispatchEpoch = 3
	slots[0].DispatchSeq = 22
	if x == "" || RouteDigest(slots, false) != x {
		t.Fatal("watermark changed routes")
	}
	slots[0].ReplicaGroups = [][]string{{"replica"}}
	if RouteDigest(slots, true) != x || RouteDigest(slots, false) == x {
		t.Fatal("replica mismatch")
	}
	slots[0].Locked = true
	if RouteDigest(slots, false) != "" {
		t.Fatal("locked routes")
	}
}
