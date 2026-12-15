package main

import (
	"bufio"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"flag"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/tools/kibikv-bench/internal/engine"
)

func TestCredentialsAndCommandRedaction(t *testing.T) {
	t.Setenv("KIBIKV_BENCH_PASSWORD", "envsecret")
	t.Setenv("KIBIKV_BENCH_BACKEND_PASSWORD", "backsecret")
	for _, tc := range []struct {
		args          []string
		pass, backend string
	}{
		{nil, "envsecret", "backsecret"},
		{[]string{"--password", "firstsecret", "--password=secondsecret", "-backend-password", "-thirdsecret"}, "secondsecret", "-thirdsecret"},
		{[]string{"-password=firstsecret", "--backend-password="}, "firstsecret", ""},
		{[]string{"--user", "--password", "--password", "firstsecret", "-backend-password=secondsecret"}, "firstsecret", "secondsecret"},
	} {
		fs := flag.NewFlagSet("test", flag.ContinueOnError)
		var client, backend connectionFlags
		client.register(fs, "", "target")
		backend.register(fs, "backend-", "server")
		if err := fs.Parse(tc.args); err != nil {
			t.Fatal(err)
		}
		cfg := engine.Config{DB: 3}
		if err := configureConnections(fs, &cfg, client, backend); err != nil {
			t.Fatal(err)
		}
		if cfg.Password != tc.pass || cfg.BackendOptions().Password != tc.backend {
			t.Fatal("wrong password precedence")
		}
		b, err := json.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(commandLine(fs, tc.args)+string(b), "secret") {
			t.Fatal("password in evidence")
		}
	}
}

func TestPreflightMTLSOnlyAuthenticatesSelectsAndPings(t *testing.T) {
	// 用测试证书验证双向握手；服务端另行检查收到的应用层命令和次序。
	server := httptest.NewTLSServer(nil)
	pair := server.TLS.Certificates[0]
	server.Close()
	key, err := x509.MarshalPKCS8PrivateKey(pair.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certPath, keyPath := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: pair.Certificate[0]}), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}), 0600); err != nil {
		t.Fatal(err)
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{pair}, ClientAuth: tls.RequireAnyClientCert})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	done := make(chan error, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			done <- err
			return
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(5 * time.Second))
		reader := bufio.NewReader(c)
		for i, want := range []string{"AUTH user demo-secret", "SELECT 5", "PING"} {
			var n int
			if _, err := fmt.Fscanf(reader, "*%d\n", &n); err != nil {
				done <- err
				return
			}
			var parts []string
			for j := 0; j < n; j++ {
				line, err := reader.ReadString('\n')
				if err != nil {
					done <- err
					return
				}
				size, err := strconv.Atoi(strings.TrimSpace(line[1:]))
				if err != nil {
					done <- err
					return
				}
				b := make([]byte, size+2)
				if _, err := io.ReadFull(reader, b); err != nil {
					done <- err
					return
				}
				parts = append(parts, string(b[:size]))
			}
			if strings.Join(parts, " ") != want {
				done <- fmt.Errorf("unexpected command %d", i)
				return
			}
			if i == 2 {
				io.WriteString(c, "+PONG\r\n")
			} else {
				io.WriteString(c, "+OK\r\n")
			}
		}
		_, err = reader.ReadByte()
		if err != io.EOF {
			done <- fmt.Errorf("expected close after PING: %v", err)
			return
		}
		done <- nil
	}()
	output := filepath.Join(dir, "report.json")
	code := run([]string{"--target", ln.Addr().String(), "--user", "user", "--password=demo-secret", "--db", "5", "--preflight", "--all", "--calibrate", "--persistence", "disable", "--tls-ca-file", certPath, "--tls-cert-file", certPath, "--tls-key-file", keyPath, "--output", output})
	if code != 0 {
		t.Fatalf("preflight code %d", code)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "demo-secret") || !strings.Contains(string(raw), `"tls": true`) || !strings.Contains(string(raw), `"id": "preflight"`) {
		t.Fatal("TLS or redaction evidence incorrect")
	}
}
