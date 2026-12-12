package topom

import (
	"bufio"
	"net"
	"testing"
	"time"

	"github.com/CodisLabs/codis/pkg/proxy"
	"github.com/CodisLabs/codis/pkg/utils/rpc"
)

func sessionSocket(t *testing.T, address string) net.Conn {
	t.Helper()
	c, err := net.DialTimeout("tcp", address, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	c.SetDeadline(time.Now().Add(3 * time.Second))
	if _, e := c.Write([]byte("*2\r\n$6\r\nSELECT\r\n$1\r\n3\r\n")); e != nil {
		t.Fatal(e)
	}
	if line, e := bufio.NewReader(c).ReadString('\n'); e != nil || line != "+OK\r\n" {
		t.Fatal(e, line)
	}
	return c
}
func TestSessionInventory(t *testing.T) {
	s := openTopom(t)
	defer s.Close()
	a, c := openProxy(t)
	defer c.Shutdown()
	b, d := openProxy(t)
	defer d.Shutdown()
	contextCreateProxy(t, s, a)
	contextCreateProxy(t, s, b)
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	if err := d.Start(); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		sessionSocket(t, a.ProxyAddr)
	}
	sessionSocket(t, b.ProxyAddr)
	api := newApiClient(s)
	path := api.encodeURL("/api/topom/diagnostics/sessions/%s", api.xauth)
	var result []ProxySessions
	for _, q := range []string{"?ip=nope", "?size=10000", "?target=other", "?db=-1", "?page=0"} {
		if rpc.ApiGetJson(path+q, &result) == nil {
			t.Fatal("invalid query", q)
		}
	}
	if err := rpc.ApiGetJson(path+"?ip=127.0.0.1&db=3&command=select&size=1&group=db&sort=bytes", &result); err != nil {
		t.Fatal(err)
	}
	if len(result) != 2 || result[0].Boot == "" || result[0].Boot == result[1].Boot {
		t.Fatal(result)
	}
	for _, p := range result {
		count := 1
		if p.Token == a.Token {
			count = 3
		}
		if p.Status != "ready" || p.Matched != count || p.Total != count || len(p.Rows) != 1 || p.Rows[0].User != "default" || p.Rows[0].Requests != 1 || p.Groups[0].Label != "3" || p.Groups[0].Count != count || p.Groups[0].Input != int64(count*23) || p.Rows[0].Output != 5 || p.Rows[0].Input != 23 {
			t.Fatalf("invalid page %+v", p.SessionPage)
		}
	}
	if err := rpc.ApiGetJson(path+"?target="+b.Token+"&size=1&page=2", &result); err != nil || len(result) != 1 || len(result[0].Rows) != 0 || result[0].Total != 1 {
		t.Fatal(err, result)
	}
	if rpc.ApiGetJson(api.encodeURL("/api/topom/diagnostics/sessions/bad"), &result) == nil {
		t.Fatal("unauthenticated inspection")
	}
}

func TestDisconnectSessions(t *testing.T) {
	s := openTopom(t)
	defer s.Close()
	p, c := openConfiguredProxy(t, func(config *proxy.Config) { config.SessionAdminKillEnabled = true })
	defer c.Shutdown()
	contextCreateProxy(t, s, p)
	if e := c.Start(); e != nil {
		t.Fatal(e)
	}
	conn := sessionSocket(t, p.ProxyAddr)
	q, _ := proxy.ParseSessionQuery(nil)
	view, e := c.Sessions(q)
	if e != nil || len(view.Rows) != 1 || !view.CanClose {
		t.Fatal(e, view)
	}
	x := view.Rows[0]
	target := proxy.SessionTarget{Boot: view.Boot, Token: p.Token, ID: x.ID, DB: x.DB, Address: x.Address, User: x.User}
	api := newApiClient(s)
	path := api.encodeURL("/api/topom/diagnostics/sessions/close/%s", api.xauth)
	req := proxy.SessionDisconnect{Targets: []proxy.SessionTarget{target}}
	var result []proxy.DisconnectStatus
	if rpc.ApiPutJson(path, req, &result) == nil {
		t.Fatal("must confirm")
	}
	req.Confirm = true
	for _, field := range []string{"boot", "db", "user", "address", "correct", "again"} {
		a := target
		want := "stale"
		switch field {
		case "boot":
			a.Boot = "other"
		case "db":
			a.DB++
		case "user":
			a.User = "someone"
		case "address":
			a.Address = "other"
		case "correct":
			want = "requested"
		}
		req.Targets[0] = a
		if e := rpc.ApiPutJson(path, req, &result); e != nil || len(result) != 1 || result[0].Status != want {
			t.Fatal(field, e, result)
		}
	}
	if _, e := conn.Read(make([]byte, 1)); e == nil || isTimeoutSession(e) {
		t.Fatal("target socket still alive", e)
	}
}
func isTimeoutSession(e error) bool { n, ok := e.(net.Error); return ok && n.Timeout() }
