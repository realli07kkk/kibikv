package proxy

import (
	"bufio"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/internal/testtls"
	"github.com/realli07kkk/kibikv/pkg/utils/tlsconfig"
)

const tlsCommands = "*2\r\n$4\r\nAUTH\r\n$6\r\nsecret\r\n*2\r\n$6\r\nSELECT\r\n$1\r\n0\r\n*1\r\n$4\r\nQUIT\r\n"

func tlsProxy(t testing.TB, raw, mutual bool) (string, *tls.Config) {
	t.Helper()
	pair := testtls.New(t)
	pair.Configure(t, mutual)
	cfg := newProxyConfig()
	cfg.SessionAuth = "secret"
	cfg.ProxyAddr = "127.0.0.1:0"
	cfg.ProxyRawPassthrough = raw
	cfg.ProxyEngine = EngineReactor
	cfg.ProxyEngineExperimental = true
	cfg.CertFile = pair.Cert
	cfg.KeyFile = pair.Key
	if mutual {
		cfg.ClientCAFile = pair.CA
	}
	p, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	if e := p.Start(); e != nil {
		t.Fatal(e)
	}
	if p.Model().TLS == nil || p.Model().TLS.Mutual != mutual || p.reactor != nil {
		t.Fatal("TLS engine", p.Model())
	}
	client, err := tlsconfig.DashboardClient()
	if err != nil {
		t.Fatal(err)
	}
	return p.Model().ProxyAddr, client
}

func TestProxyTLS(t *testing.T) {
	for _, raw := range []bool{false, true} {
		t.Run(fmt.Sprint("raw-", raw), func(t *testing.T) {
			addr, cfg := tlsProxy(t, raw, raw)
			dial := &net.Dialer{Timeout: 2 * time.Second}
			// 一个握手未完成的 TCP 连接不能堵住监听器。
			idle, err := dial.Dial("tcp", addr)
			if err != nil {
				t.Fatal(err)
			}
			defer idle.Close()
			check := func(c net.Conn, want bool) {
				t.Helper()
				defer c.Close()
				c.SetDeadline(time.Now().Add(2 * time.Second))
				if _, e := io.WriteString(c, tlsCommands); e != nil && want {
					t.Fatal(e)
				}
				b, e := io.ReadAll(c)
				if want && (e != nil || string(b) != "+OK\r\n+OK\r\n+OK\r\n") {
					t.Fatalf("pipeline %q %v", b, e)
				}
				if !want && (strings.Contains(string(b), "+OK") || strings.Contains(string(b), "-ERR")) {
					t.Fatal("unexpected RESP before TLS auth")
				}
			}
			good, err := tls.DialWithDialer(dial, "tcp", addr, cfg)
			if err != nil {
				t.Fatal(err)
			}
			check(good, true)
			check(idle, false)
			bad := cfg.Clone()
			bad.ServerName = "wrong.invalid"
			if c, e := tls.DialWithDialer(dial, "tcp", addr, bad); e == nil {
				c.Close()
				t.Fatal("bad hostname accepted")
			}
			if raw {
				none := cfg.Clone()
				none.Certificates = nil
				if c, e := tls.DialWithDialer(dial, "tcp", addr, none); e == nil {
					check(c, false)
				}
			}
		})
	}
}
func TestProxyTLSGate(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	g := &handshakeGate{ctx: context.Background(), pending: make(chan struct{}, 1)}
	if e := g.handshake(a); e == nil {
		t.Fatal("non TLS")
	}
	g.pending <- struct{}{}
	if e := g.handshake(tls.Server(a, &tls.Config{})); e == nil {
		t.Fatal("capacity")
	}
	<-g.pending
	ctx, cancel := context.WithCancel(g.ctx)
	cancel()
	g.ctx = ctx
	if e := g.handshake(tls.Server(a, &tls.Config{})); e == nil || len(g.pending) != 0 {
		t.Fatal("cancellation")
	}
}

func BenchmarkProxyTLSSelect(b *testing.B) {
	addr, cfg := tlsProxy(b, true, false)
	c, e := tls.Dial("tcp", addr, cfg)
	if e != nil {
		b.Fatal(e)
	}
	defer c.Close()
	r := bufio.NewReader(c)
	round := func(cmd string) {
		if _, e := io.WriteString(c, cmd); e != nil {
			b.Fatal(e)
		}
		if out, e := r.ReadString('\n'); e != nil || out != "+OK\r\n" {
			b.Fatal(out, e)
		}
	}
	round("*2\r\n$4\r\nAUTH\r\n$6\r\nsecret\r\n")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		round("*2\r\n$6\r\nSELECT\r\n$1\r\n0\r\n")
	}
}
