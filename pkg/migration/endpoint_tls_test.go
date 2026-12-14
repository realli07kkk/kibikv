package migration

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/internal/testtls"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
	"github.com/realli07kkk/kibikv/pkg/utils/tlsconfig"
)

func TestMigrationVerifiedTLS(t *testing.T) {
	p := testtls.New(t)
	trust, err := NewEndpointTLS(p.CA, p.Cert, p.Key)
	if err != nil {
		t.Fatal(err)
	}
	cfg, _, e := (tlsconfig.Files{CertFile: p.Cert, KeyFile: p.Key, ClientCAFile: p.CA}).Server()
	if e != nil {
		t.Fatal(e)
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	done := make(chan error, 1)
	serve := func(c net.Conn, expected ...string) error {
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(3 * time.Second))
		d := redis.NewDecoder(c)
		for _, cmd := range expected {
			args, e := d.DecodeMultiBulk()
			if e != nil || len(args) == 0 || !strings.EqualFold(string(args[0].Value), cmd) {
				return fmt.Errorf("expected %s: %v", cmd, e)
			}
			var data string
			switch cmd {
			case "ping":
				data = "+PONG\r\n"
			case "info":
				value := "run_id:test-machine\r\n"
				if strings.EqualFold(string(args[1].Value), "replication") {
					value = "role:master\r\n"
				}
				data = fmt.Sprintf("$%d\r\n%s\r\n", len(value), value)
			}
			if _, e := c.Write([]byte(data)); e != nil {
				return e
			}
		}
		return nil
	}
	go func() {
		for _, commands := range [][]string{{"ping"}, {"info", "info"}} {
			c, err := ln.Accept()
			if err != nil {
				done <- err
				return
			}
			if err := serve(c, commands...); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	ep := Endpoint{Kind: EndpointStandalone, TLS: true, Trust: trust, Address: ln.Addr().String()}
	b, e := json.Marshal(ep)
	var decoded Endpoint
	var legacy plainEndpoint
	if e != nil || json.Unmarshal(b, &decoded) != nil || decoded.Trust == nil || *decoded.Trust != *trust || !decoded.TLS || json.Unmarshal(b, &legacy) == nil {
		t.Fatal("worker protocol")
	}
	public, _ := json.Marshal(ep.View())
	if bytes.Contains(public, []byte(p.CA)) || bytes.Contains(public, []byte(p.Key)) {
		t.Fatal("trust leak")
	}
	spec := validSpec()
	spec.Source = decoded
	if !syncReaderOptions(spec).TlsConfig.Verified || !scanReaderOptions(spec).TlsConfig.Verified {
		t.Fatal("reader TLS lost")
	}
	c := connect(ctx, decoded, decoded.Address)
	c.Close()
	r, _, e := resumePrimary(ctx, decoded, decoded.Address, "test-machine")
	if e != nil {
		t.Fatal(e)
	}
	r.Close()
	if e := <-done; e != nil {
		t.Fatal(e)
	}
}

func TestMigrationTLSCompatibility(t *testing.T) {
	for _, tls := range []bool{false, true} {
		e := Endpoint{Kind: EndpointStandalone, Address: "host:6379", TLS: tls}
		b, _ := json.Marshal(e)
		legacy, _ := json.Marshal(plainEndpoint(e))
		var v Endpoint
		if !bytes.Equal(b, legacy) || json.Unmarshal(b, &v) != nil || v.TLS != tls || v.Trust != nil {
			t.Fatal("changed legacy profile")
		}
	}
	for _, bad := range []string{`{"tls":{}}`, `{"tls":{"ca_file":"system","cert_file":"/client.pem"}}`, `{"tls":{"ca_file":"relative"}}`} {
		if json.Unmarshal([]byte(bad), &Endpoint{}) == nil {
			t.Fatal(bad)
		}
	}
}
