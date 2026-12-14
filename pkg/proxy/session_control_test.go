package proxy

import (
	"testing"
	"time"
)

func TestExtendedClientCommands(t *testing.T) {
	cfg := newProxyConfig()
	cfg.ProxyAddr = "127.0.0.1:0"
	cfg.ClientExtensionsEnabled = true
	cfg.ClientKillEnabled = true
	s, addr := openStartedProxy(t, cfg)
	defer s.Close()
	testClientControl(t, addr)
}

func TestReactorExtendedClientCommands(t *testing.T) {
	server := newReactorGateServer(t)
	router := newReactorTestRouter(t, server.Addr(), func(c *Config) {
		c.ClientExtensionsEnabled = true
		c.ClientKillEnabled = true
	})
	_, addr := startReactorEngine(t, router, reactorOptions{})
	testClientControl(t, addr)
}

func testClientControl(t *testing.T, addr string) {
	a, b := dialProxy(t, addr), dialProxy(t, addr)
	defer a.Close()
	defer b.Close()
	call := func(args ...string) string {
		r := proxyCall(t, a, append([]string{"CLIENT"}, args...)...)
		if r.IsError() {
			t.Fatal(string(r.Value))
		}
		return string(r.Value)
	}
	if r := proxyCall(t, a, "CLIENT", "GETNAME"); !r.IsBulkBytes() || r.Value != nil {
		t.Fatal(r)
	}
	id := call("ID")
	if call("SETNAME", "job.1") != "OK" || call("GETNAME") != "job.1" || call("SETINFO", "LIB-NAME", "my-lib") != "OK" || call("SETINFO", "LIB-VER", "1.0") != "OK" {
		t.Fatal("metadata")
	}
	row := parseClientList([]byte(call("INFO")))[0]
	if row["id"] != id || row["name"] != "job.1" || row["lib-name"] != "my-lib" || row["lib-ver"] != "1.0" {
		t.Fatal(row)
	}
	if !proxyCall(t, a, "CLIENT", "SETNAME", "bad\nname").IsError() || call("GETNAME") != "job.1" {
		t.Fatal("unsafe name")
	}
	if call("SETNAME", "") != "OK" || proxyCall(t, a, "CLIENT", "GETNAME").Value != nil {
		t.Fatal("reset")
	}
	other := string(proxyCall(t, b, "CLIENT", "ID").Value)
	if !proxyCall(t, a, "CLIENT", "KILL", "TYPE", "normal").IsError() {
		t.Fatal("batch kill default must be off")
	}
	if call("KILL", "ID", id) != "0" || call("KILL", "ID", other) != "1" || call("KILL", "ID", other) != "0" {
		t.Fatal("bad count")
	}
	b.Sock.SetReadDeadline(time.Now().Add(time.Second))
	if _, e := b.Sock.Read(make([]byte, 1)); e == nil {
		t.Fatal("client still open")
	} else if timeout, ok := e.(interface{ Timeout() bool }); ok && timeout.Timeout() {
		t.Fatal(e)
	}
}

func TestClientKillIndependentSwitch(t *testing.T) {
	cfg := newProxyConfig()
	cfg.ClientExtensionsEnabled = true
	s, addr := openStartedProxy(t, cfg)
	defer s.Close()
	c := dialProxy(t, addr)
	defer c.Close()
	if !proxyCall(t, c, "CLIENT", "KILL", "ID", "1").IsError() {
		t.Fatal("unexpected permission")
	}
}
