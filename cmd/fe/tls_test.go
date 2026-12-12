package main

import (
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/internal/testtls"
	"github.com/realli07kkk/kibikv/pkg/models/modelstest"
	"github.com/realli07kkk/kibikv/pkg/topom"
	"github.com/realli07kkk/kibikv/pkg/utils/tlsconfig"
)

func TestDashboardMutualTLS(t *testing.T) {
	files := testtls.New(t)
	files.Configure(t, true)
	cfg := topom.NewDefaultConfig()
	cfg.AdminAddr = "127.0.0.1:0"
	cfg.ProductName = "orders"
	cfg.DataMigrationEnabled = false
	cfg.Files = tlsconfig.Files{CertFile: files.Cert, KeyFile: files.Key, ClientCAFile: files.CA}
	d, e := topom.New(modelstest.NewState().NewClient(), cfg)
	if e != nil {
		t.Fatal(e)
	}
	defer d.Close()
	if e = d.Start(false); e != nil {
		t.Fatal(e)
	}
	addr := d.Model().AdminAddr
	if d.Model().TLS == nil || !d.Model().TLS.Mutual {
		t.Fatal(d.Model())
	}
	client, e := tlsconfig.DashboardClient()
	if e != nil {
		t.Fatal(e)
	}
	for _, ct := range []*tls.Config{nil, {MinVersion: tls.VersionTLS12, RootCAs: client.RootCAs}} {
		tr := &http.Transport{TLSClientConfig: ct}
		c := &http.Client{Transport: tr, Timeout: 2 * time.Second}
		scheme := "http"
		if ct != nil {
			scheme = "https"
		}
		if r, e := c.Get(scheme + "://" + addr + "/topom"); e == nil {
			r.Body.Close()
			if r.StatusCode == 200 {
				t.Fatal("unauthenticated dashboard")
			}
		}
		tr.CloseIdleConnections()
	}
	routes := map[string]string{"orders": addr}
	inbound, status, e := cfg.Files.Server()
	if e != nil {
		t.Fatal(e)
	}
	r := newDashboardRouter(contractTestLoader{routes: routes}, status, client)
	defer r.Close()
	r.publish(routes)
	cache := &assetCache{}
	l, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	srv := &http.Server{Handler: newFEServer(cache, r), ReadHeaderTimeout: time.Second}
	defer srv.Close()
	go srv.Serve(tlsconfig.Listener(l, inbound))
	tr := &http.Transport{TLSClientConfig: client}
	defer tr.CloseIdleConnections()
	c := &http.Client{Transport: tr, Timeout: 3 * time.Second}
	for _, path := range []string{"/topom?forward=orders", "/console/tls"} {
		rsp, e := c.Get("https://" + l.Addr().String() + path)
		if e != nil {
			t.Fatal(e)
		}
		data, e := io.ReadAll(rsp.Body)
		rsp.Body.Close()
		if e != nil || rsp.StatusCode != 200 || !json.Valid(data) || !strings.Contains(string(data), status.Fingerprint) || strings.Contains(string(data), files.Key) {
			t.Fatalf("missing metadata %q %d %.200s %v", path, rsp.StatusCode, data, e)
		}
	}
}

func TestFETLSOptions(t *testing.T) {
	args := []string{"--listen=:0", "--dashboard-list=test"}
	for _, a := range [][]string{{"--tls-cert-file=x"}, {"--tls-key-file=x"}, {"--tls-client-ca-file=x"}, {"--tls-cert-file=c", "--tls-key-file=k", "--tls-client-ca-file="}} {
		if _, _, e := parseFEArgs(append(args, a...)); e == nil {
			t.Fatal("incomplete flags", a)
		}
	}
	if _, _, e := parseFEArgs(append(args, "--tls-cert-file=c", "--tls-key-file=k")); e != nil {
		t.Fatal(e)
	}
	r := NewReverseProxy(contractTestLoader{routes: map[string]string{}})
	defer r.Close()
	rec := httptest.NewRecorder()
	r.transportStatus(rec)
	if !strings.Contains(rec.Body.String(), `"dashboard_https":false`) {
		t.Fatal(rec.Body)
	}
}
