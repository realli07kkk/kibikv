package rpc

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/internal/testtls"
	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/utils/tlsconfig"
)

func TestDashboardTLSAndSigning(t *testing.T) {
	old := dashboardSigner.Load()
	defer dashboardSigner.Store(old)
	pair := testtls.New(t)
	pair.Configure(t, true)
	root := consoleauth.NewKey()
	verifier := &consoleauth.Verifier{Root: root, Product: "demo"}
	key := filepath.Join(t.TempDir(), "proxy.key")
	if err := root.Derive(consoleauth.Proxy).Save(key); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODIS_DASHBOARD_KEY_FILE", key)
	if err := ConfigureDashboardClient(consoleauth.Proxy); err != nil {
		t.Fatal(err)
	}
	defer CloseDefaultClient()
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, verified := verifier.Verify(r, time.Now())
		if !verified || id.User != consoleauth.Proxy || r.TLS == nil || len(r.TLS.VerifiedChains) == 0 {
			t.Error("TLS service identity missing")
		}
		w.Write([]byte("{}"))
	}))
	var e error
	server.TLS, _, e = (tlsconfig.Files{CertFile: pair.Cert, KeyFile: pair.Key, ClientCAFile: pair.CA}).Server()
	if e != nil {
		t.Fatal(e)
	}
	server.StartTLS()
	defer server.Close()
	url := strings.Replace(server.URL, "https:", "http:", 1)
	if err := ApiGetJson(url+"/api/topom/model", nil); err != nil {
		t.Fatal(err)
	}
	if err := ApiPutJson(url+"/api/topom/hot-key-cache/invalidate/secret", map[string]int{"db": 1}, nil); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/api/proxy/model", "/api/topom/model"} {
		req, _ := http.NewRequest(http.MethodPost, "http://localhost"+p, nil)
		if c, e := dashboardRequest(client, req); e != nil || c != client || req.Header.Get(consoleauth.Header) != "" || req.URL.Scheme != "http" {
			t.Fatal("external transport changed")
		}
	}
}
