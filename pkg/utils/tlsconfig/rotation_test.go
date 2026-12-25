package tlsconfig

import (
	"bufio"
	"crypto/tls"
	"io"
	"net"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/internal/testtls"
)

func TestRotatePeerTLS(t *testing.T) {
	old, next := testtls.New(t), testtls.New(t)
	expired := testtls.WithExpiry(t, time.Now().Add(-time.Minute))
	read := func(path string) []byte {
		b, e := os.ReadFile(path)
		if e != nil {
			t.Fatal(e)
		}
		return b
	}
	write := func(path string, b []byte) {
		if e := os.WriteFile(path, b, 0600); e != nil {
			t.Fatal(e)
		}
	}
	dir := t.TempDir()
	trusted, cert, key := dir+"/ca", dir+"/client", dir+"/key"
	write(trusted, append(read(old.CA), read(next.CA)...))
	replace := func(p testtls.Pair) { write(cert, read(p.Cert)); write(key, read(p.Key)) }
	replace(old)
	peer, e := NewPeer(trusted, cert, key).Ready()
	if e != nil {
		t.Fatal(e)
	}
	copy := peer
	cfg, _, e := (Files{CertFile: old.Cert, KeyFile: old.Key, ClientCAFile: trusted}).Server()
	if e != nil {
		t.Fatal(e)
	}
	// 让同一个监听地址切换服务端证书，分别验证双信任窗口和最终移除旧根。
	var server atomic.Pointer[tls.Config]
	server.Store(cfg)
	ln, e := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{MinVersion: tls.VersionTLS12, GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) { return server.Load(), nil }})
	if e != nil {
		t.Fatal(e)
	}
	done := make(chan struct{})
	t.Cleanup(func() { ln.Close(); <-done })
	go func() {
		defer close(done)
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				c.SetDeadline(time.Now().Add(5 * time.Second))
				buf := make([]byte, 14)
				for {
					if _, e := io.ReadFull(c, buf); e != nil || string(buf) != "*1\r\n$4\r\nPING\r\n" {
						return
					}
					if _, e := io.WriteString(c, "-NOAUTH Authentication required.\r\n"); e != nil {
						return
					}
				}
			}(c)
		}
	}()
	addr := ln.Addr().String()
	active, err := peer.Dial(t.Context(), &net.Dialer{Timeout: time.Second}, "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer active.Close()
	targets := func(scope string) []string { return []string{"", addr, addr} }
	ps := Peers{"backend": peer}
	view, _ := ps.Rotate(t.Context(), nil, targets)
	q := Rotation{Action: "probe", Scope: "backend", Before: view.Profiles[0].Generation}
	previous := peer.ClientStatus().Fingerprint
	replace(expired)
	if _, e := ps.Rotate(t.Context(), &q, targets); e == nil {
		t.Fatal("expired leaf")
	}
	replace(next)
	checked, e := ps.Rotate(t.Context(), &q, targets)
	if e != nil || !checked.Ready || len(checked.Probes) != 1 || checked.Probes[0].Status != "ok" || checked.Candidate.Client.Fingerprint == previous {
		t.Fatal(e, checked)
	}
	q.Action, q.Proof, q.Checked, q.Confirm = "reload", checked.Proof, checked.Checked, "RELOAD"
	replace(old)
	if _, e := ps.Rotate(t.Context(), &q, targets); e == nil {
		t.Fatal("changed candidate accepted")
	}
	replace(next)
	bad := q
	bad.Checked -= 301
	if _, e := ps.Rotate(t.Context(), &bad, targets); e == nil || peer.ClientStatus().Fingerprint != previous {
		t.Fatal("stale proof")
	}
	result, e := ps.Rotate(t.Context(), &q, targets)
	if e != nil || !result.Applied || copy.ClientStatus().Fingerprint != checked.Candidate.Client.Fingerprint {
		t.Fatal(e, result)
	}
	if _, e := ps.Rotate(t.Context(), &q, targets); e == nil {
		t.Fatal("stale generation")
	}
	if _, e = io.WriteString(active, "*1\r\n$4\r\nPING\r\n"); e != nil {
		t.Fatal(e)
	}
	line, err := bufio.NewReader(active).ReadString('\n')
	if err != nil || line != "-NOAUTH Authentication required.\r\n" {
		t.Fatal("existing connection", err)
	}
	write(trusted, read(next.CA))
	q = Rotation{Action: "probe", Scope: "backend", Before: result.Profiles[0].Generation}
	failed, err := ps.Rotate(t.Context(), &q, targets)
	if err != nil || failed.Ready || failed.Probes[0].Status != "untrusted" || peer.ClientStatus().Fingerprint != checked.Candidate.Client.Fingerprint {
		t.Fatal(err, failed)
	}

	rotated, _, e := (Files{CertFile: next.Cert, KeyFile: next.Key, ClientCAFile: trusted}).Server()
	if e != nil {
		t.Fatal(e)
	}
	server.Store(rotated)
	checked, e = ps.Rotate(t.Context(), &q, targets)
	if e != nil || !checked.Ready {
		t.Fatal("new trust root did not validate", e, checked)
	}
	q.Action, q.Proof, q.Checked, q.Confirm = "reload", checked.Proof, checked.Checked, "RELOAD"
	result, e = ps.Rotate(t.Context(), &q, targets)
	if e != nil || !result.Applied || result.Profiles[0].Generation == q.Before {
		t.Fatal("trust generation unchanged", e, result)
	}
	server.Store(cfg)
	if conn, err := peer.Dial(t.Context(), &net.Dialer{Timeout: time.Second}, "tcp", addr); err == nil {
		conn.Close()
		t.Fatal("retired trust root still accepted")
	}
	server.Store(rotated)
	conn, err := peer.Dial(t.Context(), &net.Dialer{Timeout: time.Second}, "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
}
