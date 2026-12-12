package proxy

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
)

func TestDedicatedDefaults(t *testing.T) {
	c := newProxyConfig()
	c.DedicatedMaxConnections, c.DedicatedMaxPerUser, c.DedicatedMaxPerNode, c.DedicatedIdleTimeout = 0, 0, 0, 0
	if e := c.Validate(); e != nil || c.DedicatedMaxConnections != 256 || c.DedicatedMaxPerNode != 128 || c.DedicatedMaxPerUser != 64 || c.DedicatedIdleTimeout.Duration() != 2*time.Minute {
		t.Fatal(e)
	}
	for _, f := range []func(*Config){
		func(c *Config) { c.DedicatedMaxConnections = -1 }, func(c *Config) { c.DedicatedMaxPerNode = 1 << 16 }, func(c *Config) { c.DedicatedMaxPerUser = 0 }, func(c *Config) { c.DedicatedIdleTimeout.Set(0) },
	} {
		bad := newProxyConfig()
		f(bad)
		if bad.Validate() == nil {
			t.Fatal("invalid quota accepted")
		}
	}
}

func TestDedicatedQuotas(t *testing.T) {
	c := newProxyConfig()
	c.DedicatedMaxConnections, c.DedicatedMaxPerUser, c.DedicatedMaxPerNode = 2, 1, 1
	c.CodisACLEnabled = true
	d := NewRouter(c)
	defer d.Close()
	if e := d.SetACL(aclTestACL(1, true, "app_ro", "secret")); e != nil {
		t.Fatal(e)
	}
	reserve := func(user, address string, ok bool) *dedicatedConn {
		t.Helper()
		u := aclTestIdentity(1)
		u.Username = user
		l, e := d.reserveDedicated(&Request{SessionID: 2, ACLIdentity: u}, address, 3, d.topoVersion.Load(), "test")
		if ok != (e == nil) || !ok && !strings.HasPrefix(string(e.Value), "BUSY") {
			t.Fatal(user, address, e)
		}
		return l
	}
	a := reserve("a", "node1", true)
	reserve("a", "node2", false)
	reserve("b", "node1", false)
	b := reserve("b", "node2", true)
	reserve("c", "node3", false)
	a.close()
	a.close()
	c3 := reserve("c", "node3", true)
	snap := d.dedicated.snapshot(c, []SessionRow{{ID: 2}}, time.Now())
	if snap.Active != 2 || snap.Rejected != 3 || len(snap.Rows) != 2 || snap.Rows[0].State != "connecting" {
		t.Fatal(snap)
	}
	if got := d.dedicated.snapshot(c, nil, time.Now()); got.Active != 2 || got.Matched != 0 {
		t.Fatal(got)
	}
	c3.close()
	b.close()
	if len(d.dedicated.users)+len(d.dedicated.nodes)+len(d.dedicated.entries) != 0 || d.dedicated.active.Load() != 0 {
		t.Fatal("quota leak")
	}
}

func TestDedicatedIdentityAndRevocation(t *testing.T) {
	srv := redistest.NewServer(t, nil)
	d := newTestRouterWith(t, srv.Addr(), func(c *Config) { c.CodisACLEnabled = true; c.BackendNumberDatabases = 4 })
	if e := d.SetACL(aclTestACL(1, true, "app_ro", "secret")); e != nil {
		t.Fatal(e)
	}
	r := &Request{SessionID: 99, Database: 2, ACLIdentity: aclTestIdentity(1)}
	open := func(slot int) *dedicatedConn {
		t.Helper()
		l, e := d.openDedicated(r, srv.Addr(), slot, d.topoVersion.Load(), "test", time.Now().Add(3*time.Second))
		if e != nil {
			t.Fatal(e)
		}
		return l
	}
	a, b, all := open(1), open(2), open(dedicatedAllSlots)
	if !commandExists(srv.Commands(), []string{"AUTH", "app_ro", "secret"}) || !commandExists(srv.Commands(), []string{"SELECT", "2"}) {
		t.Fatal("missing identity or DB binding")
	}
	a.setWaiting(true)
	snap := d.dedicated.snapshot(d.config, []SessionRow{{ID: 99}}, time.Now())
	data, _ := json.Marshal(snap)
	if snap.Active != 3 || snap.Created != 3 || snap.Rows[0].DB != 2 || snap.Rows[0].NodeCount != 3 || strings.Contains(string(data), "secret") || !strings.Contains(string(data), "waiting") {
		t.Fatal("invalid dedicated snapshot")
	}
	if e := d.FillSlot(&models.Slot{Id: 1, BackendAddr: srv.Addr(), Locked: true}); e != nil {
		t.Fatal(e)
	}
	if a.ctx.Err() == nil || b.ctx.Err() != nil || all.ctx.Err() == nil {
		t.Fatal("stale slot binding")
	}
	if e := d.SetACL(aclTestACL(2, true, "app_ro", "secret")); e != nil {
		t.Fatal(e)
	}
	if b.ctx.Err() == nil || d.dedicated.active.Load() != 0 {
		t.Fatal("stale ACL identity")
	}
	if _, e := d.openDedicated(r, srv.Addr(), 2, d.topoVersion.Load(), "test", time.Now().Add(time.Second)); e == nil {
		t.Fatal("stale revision dialed")
	}
	if d.dedicated.snapshot(d.config, nil, time.Now()).Invalidated != 3 {
		t.Fatal("invalid revoke counter")
	}
}

func TestDedicatedCancellationDuringAuth(t *testing.T) {
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	defer close(release)
	srv := redistest.NewServer(t, func(a []string) *redis.Resp {
		if a[0] == "AUTH" {
			entered <- struct{}{}
			select {
			case <-release:
			case <-time.After(5 * time.Second):
			}
		}
		return redistest.OK()
	})
	c := newProxyConfig()
	c.ProductAuth = "secret"
	d := NewRouter(c)
	defer d.Close()
	s := &Session{owner: d, Id: 42, config: c}
	out := make(chan *redis.Resp, 1)
	go func() {
		_, e := d.openDedicated(&Request{SessionID: s.Id}, srv.Addr(), 5, d.topoVersion.Load(), "test", time.Now().Add(10*time.Second))
		out <- e
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("no AUTH")
	}
	s.releaseDedicated()
	select {
	case e := <-out:
		if e == nil {
			t.Fatal("dial survived session close")
		}
	case <-time.After(time.Second):
		t.Fatal("AUTH did not unblock")
	}
	if d.dedicated.active.Load() != 0 {
		t.Fatal("capacity not returned")
	}
}

func TestDedicatedIdleFailureAndShutdown(t *testing.T) {
	srv := redistest.NewServer(t, func(a []string) *redis.Resp { return redistest.Bulk("response") })
	d := newTestRouterWith(t, srv.Addr(), func(c *Config) { c.DedicatedIdleTimeout.Set(time.Second) })
	open := func() *dedicatedConn {
		t.Helper()
		l, e := d.openDedicated(&Request{}, srv.Addr(), 4, d.topoVersion.Load(), "test", time.Now().Add(10*time.Second))
		if e != nil {
			t.Fatal(e)
		}
		return l
	}
	a, b := open(), open()
	b.setWaiting(true)
	select {
	case <-a.ctx.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("idle socket not released")
	}
	if b.ctx.Err() != nil {
		t.Fatal("waiting connection expired")
	}
	b.setWaiting(false)
	limit := 10
	if _, e := b.call(queryArgs("PING"), &limit); e == nil {
		t.Fatal("invalid reply budget")
	}
	if snapshot := d.dedicated.snapshot(d.config, nil, time.Now()); snapshot.Expired != 1 || snapshot.Failed != 1 || snapshot.Active != 0 {
		t.Fatal(snapshot)
	}
	l := open()
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() { l.close() })
		wg.Go(func() { d.dedicated.shutdown() })
	}
	wg.Wait()
	if l.ctx.Err() == nil || d.dedicated.active.Load() != 0 {
		t.Fatal("leaked connection")
	}
	if _, e := d.openDedicated(&Request{}, srv.Addr(), 4, d.topoVersion.Load(), "test", time.Now().Add(time.Second)); e == nil {
		t.Fatal("dial after shutdown")
	}
}
