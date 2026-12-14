package tlsconfig

import (
	"context"
	"crypto/tls"
	"net"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/internal/testtls"
)

func TestOutboundTLS(t *testing.T) {
	pair, other := testtls.New(t), testtls.New(t)
	for _, p := range []Peer{NewPeer("", pair.Cert, pair.Key), NewPeer(pair.CA, "", pair.Key), NewPeer(pair.CA, pair.Cert, ""), NewPeer(pair.CA, pair.Cert, other.Key), NewPeer(pair.Key, "", "")} {
		if _, e := p.Ready(); e == nil {
			t.Fatal("invalid TLS accepted")
		}
	}
	opts := Outbound{BackendTLSCAFile: pair.CA, BackendTLSCertFile: pair.Cert, BackendTLSKeyFile: pair.Key, SentinelTLSCAFile: "system"}
	if e := opts.Prepare(); e != nil {
		t.Fatal(e)
	}
	b, s := opts.BackendTLS(), opts.SentinelTLS()
	if b.ClientStatus() == nil || !b.ClientStatus().Mutual || len(b.ClientStatus().Fingerprint) != 64 || s.ClientStatus().Mutual {
		t.Fatal("identity scope")
	}
	if _, e := b.TLSConfig(":6379"); e == nil {
		t.Fatal("empty host")
	}
	c1, e := b.TLSConfig("127.0.0.1:6379")
	c2, _ := b.TLSConfig("localhost:6379")
	c3, _ := s.TLSConfig("localhost:26379")
	if e != nil || c1 == c2 || c2.ServerName != "localhost" || c1.ServerName != "127.0.0.1" || c1.InsecureSkipVerify || c1.MinVersion < tls.VersionTLS12 ||
		len(c3.Certificates) > 0 || c3.RootCAs != nil || c3.InsecureSkipVerify {
		t.Fatal("unverified or shared client configuration")
	}
	cfg, _, e := (Files{CertFile: pair.Cert, KeyFile: pair.Key, ClientCAFile: pair.CA}).Server()
	if e != nil {
		t.Fatal(e)
	}
	for _, name := range []string{"localhost:6379", "wrong.example:6379"} {
		raw, srv := net.Pipe()
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		done := make(chan error, 1)
		go func() { defer srv.Close(); done <- tls.Server(srv, cfg).HandshakeContext(ctx) }()
		_, e := b.Handshake(ctx, raw, name, time.Second)
		raw.Close()
		se := <-done
		cancel()
		if name == "localhost:6379" && (e != nil || se != nil) || name != "localhost:6379" && e == nil {
			t.Fatal(name, e, se)
		}
	}
}
