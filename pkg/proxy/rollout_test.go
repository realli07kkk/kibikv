package proxy

import (
	"bufio"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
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
func TestProxyTokenCompatibility(t *testing.T) {
	c := newProxyConfig()
	c.ProxyAddr = "127.0.0.1:0"
	p, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	m := p.Model()
	if m.TokenPinned || m.Token != rpc.NewToken(c.ProductName, m.ProxyAddr, m.AdminAddr) {
		t.Fatal("默认 token 算法发生变化")
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	c.ProxyToken = "0123456789abcdef0123456789abcdef"
	q, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()
	if !q.Model().TokenPinned || q.Model().Token != c.ProxyToken {
		t.Fatal("未固定入口身份")
	}
	for _, v := range []string{"bad", "0123456789abcdef0123456789abcdeF", "0123456789abcdef0123456789abcde/"} {
		c.ProxyToken = v
		if c.Validate() == nil {
			t.Error("接受了无效入口标识")
		}
	}
}

func TestObserveRoutesLegacyRestart(t *testing.T) {
	for _, change := range []string{"stable", "restart", "drift", "upgrade"} {
		t.Run(change, func(t *testing.T) {
			var read atomic.Bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				status := RolloutStatus{Token: "same", Boot: "first", Start: "time", Ready: true}
				if strings.Contains(r.URL.Path, "/slots/") {
					read.Store(true)
					json.NewEncoder(w).Encode([]*models.Slot{{Id: 3}})
					return
				}
				if read.Load() {
					switch change {
					case "restart":
						status.Boot = "another"
					case "drift":
						status.Routes = "changed"
					case "upgrade":
						status.Slots = []*models.Slot{{Id: 7}}
					}
				}
				json.NewEncoder(w).Encode(status)
			}))
			defer srv.Close()
			c := NewApiClient(strings.TrimPrefix(srv.URL, "http://"))
			c.SetXAuth("a", "b", "c")
			v, old, e := c.ObserveRoutes(t.Context())
			if change == "stable" {
				if e != nil || !old || len(v.Slots) != 1 || v.Slots[0].Id != 3 {
					t.Fatal(v, old, e)
				}
			} else if e == nil {
				t.Fatal("旧版两次采样跨越换代或路由变更，仍被接受", change)
			}
		})
	}
}
