package rpc

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/consoleauth"
)

func TestDashboardSigningOptIn(t *testing.T) {
	v := &consoleauth.Verifier{Root: consoleauth.NewKey(), Product: "test"}
	k := filepath.Join(t.TempDir(), "ha.key")
	if e := v.Root.Derive(consoleauth.HA).Save(k); e != nil {
		t.Fatal(e)
	}
	t.Setenv("CODIS_DASHBOARD_KEY_FILE", k)
	old := dashboardSigner.Load()
	defer dashboardSigner.Store(old)
	if e := ConfigureDashboardClient(consoleauth.HA); e != nil {
		t.Fatal(e)
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/proxy/model" {
			if r.Header.Get(consoleauth.Header) != "" {
				t.Error("dashboard identity sent to proxy")
			}
		} else if id, ok := v.Verify(r, time.Now()); !ok || id.Role != consoleauth.HA {
			t.Error("missing service identity", id)
		}
		w.Write([]byte("{}"))
	}))
	defer s.Close()
	if err := ApiGetJson(s.URL+"/api/topom/model", nil); err != nil {
		t.Fatal(err)
	}
	if err := ApiGetJson(s.URL+"/api/proxy/model", nil); err != nil {
		t.Fatal(err)
	}
	if err := ApiPutJson(s.URL+"/api/topom/group/promote/key/1/node", map[string]int{"a": 1}, nil); err != nil {
		t.Fatal(err)
	}
	if err := ApiPutJson(s.URL+"/api/topom/shutdown/key", nil, nil); err == nil {
		t.Fatal("service permission bypass")
	}
}
