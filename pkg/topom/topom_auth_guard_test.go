package topom

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

func TestAuthGuardAdminAPI(t *testing.T) {
	s := openTopom(t)
	defer s.Close()
	setup := func(c *proxy.Config) {
		c.SessionAuth = "guard-test"
		c.SessionAuthBruteforceEnabled = true
		c.SessionAuthBruteforceMaxFailures = 2
		c.SessionAuthBruteforceLockDuration.Set(time.Minute)
	}
	p, a := openConfiguredProxy(t, func(c *proxy.Config) { setup(c); c.SessionAuthBruteforceAdmin = true })
	defer a.Shutdown()
	other, b := openConfiguredProxy(t, setup)
	defer b.Shutdown()
	contextCreateProxy(t, s, p)
	contextCreateProxy(t, s, other)
	if e := a.Start(); e != nil {
		t.Fatal(e)
	}
	if e := b.Start(); e != nil {
		t.Fatal(e)
	}
	auth := func(addr string) func(string) string {
		c, err := net.DialTimeout("tcp", addr, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		c.SetDeadline(time.Now().Add(6 * time.Second))
		rd := bufio.NewReader(c)
		return func(pass string) string {
			if _, e := fmt.Fprintf(c, "*2\r\n$4\r\nAUTH\r\n$%d\r\n%s\r\n", len(pass), pass); e != nil {
				t.Fatal(e)
			}
			x, err := rd.ReadString('\n')
			if err != nil {
				t.Fatal(err)
			}
			return x
		}
	}
	first, second := auth(p.ProxyAddr), auth(other.ProxyAddr)
	for _, f := range []func(string) string{first, second} {
		f("test-invalid")
		f("test-invalid")
		if !strings.Contains(f("guard-test"), "too many") {
			t.Fatal("expected locked")
		}
	}
	cli := newApiClient(s)
	path := cli.encodeURL("/api/topom/auth-guard/%s", cli.xauth)
	var rows []AuthGuardNode
	if rpc.ApiGetJson(cli.encodeURL("/api/topom/auth-guard/bad"), &rows) == nil {
		t.Fatal("auth")
	}
	if e := rpc.ApiGetJson(path+"?ip=127.0.0.1", &rows); e != nil || len(rows) != 2 {
		t.Fatal(e, rows)
	}
	var x proxy.AuthUnlock
	for _, v := range rows {
		if v.Token == p.Token {
			if !v.Managed || v.Status != "ready" || len(v.Rows) != 1 {
				t.Fatal(v)
			}
			x = proxy.AuthUnlock{IP: v.Rows[0].IP, Token: v.Token, Boot: v.Boot, LockID: v.Rows[0].LockID, Confirm: true}
		} else if v.Status != "summary" || len(v.Rows) > 0 || v.LockedIPs != 1 {
			t.Fatal(v)
		}
	}
	raw, _ := json.Marshal(rows)
	if strings.Contains(string(raw), "guard-test") || strings.Contains(string(raw), "test-invalid") {
		t.Fatal("credential leak")
	}
	for i := range 4 {
		bad := x
		switch i {
		case 0:
			bad.Confirm = false
		case 1:
			bad.Token = other.Token
		case 2:
			bad.Boot = "restart"
		case 3:
			bad.IP = "*"
		}
		if rpc.ApiPutJson(path, bad, nil) == nil {
			t.Fatal("bad target accepted", bad)
		}
	}
	if err := rpc.ApiPutJson(path, x, nil); err != nil {
		t.Fatal(err)
	}
	if rpc.ApiPutJson(path, x, nil) == nil {
		t.Fatal("stale unlock repeated")
	}
	if first("guard-test") != "+OK\r\n" || !strings.Contains(second("guard-test"), "too many") {
		t.Fatal("unlock isolation")
	}
	b.Shutdown()
	rows = nil
	if e := rpc.ApiGetJson(path, &rows); e != nil || len(rows) != 2 {
		t.Fatal(rows, e)
	}
	for _, v := range rows {
		if v.Token == other.Token && v.Status != "unavailable" || v.Token == p.Token && (v.LockedIPs != 0 || v.ManualUnlocks != 1) {
			t.Fatal(v)
		}
	}
}
