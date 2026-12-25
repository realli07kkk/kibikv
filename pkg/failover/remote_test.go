package failover

import (
	"context"
	"crypto/sha256"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/realli07kkk/kibikv/internal/testtls"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/utils/tlsconfig"
)

func TestFailoverRemote(t *testing.T) {
	client, server := testtls.New(t), testtls.New(t)
	identity := models.ClusterIdentity{Name: "store", ID: uuid.NewString(), Generation: 1}
	term := models.Term{ClusterIdentity: identity, Epoch: 12, Leadership: models.Leadership{Phase: models.RecoveryOnly}}
	f := &models.Failover{ClusterIdentity: identity, OperationID: uuid.NewString(), Revision: 22, Epoch: 12, Phase: models.EntryFrozen, Source: models.Resource{ID: "node", BootID: "old"}, Candidate: models.Resource{ID: "replica", BootID: "new"}, Slots: []int{1}, Entries: []models.FailoverEntry{{Token: "entry"}}}
	host := &fixture{term: term, record: f}
	authority := &Authority{Dir: t.TempDir(), Host: host, Reader: host}
	srvTLS, _, err := (tlsconfig.Files{CertFile: server.Cert, KeyFile: server.Key, ClientCAFile: client.CA}).Server()
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := tlsconfig.ProxyClient(server.CA, client.Cert, client.Key)
	if err != nil {
		t.Fatal(err)
	}
	open := func(handler http.Handler) *Remote {
		srv := httptest.NewUnstartedServer(handler)
		srv.TLS = srvTLS.Clone()
		srv.StartTLS()
		t.Cleanup(srv.Close)
		r, err := NewRemote(srv.URL, identity, cfg)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	for _, addr := range []string{"http://example.invalid", "https://example.invalid/path", "https://example.invalid?x=y"} {
		if _, err := NewRemote(addr, identity, cfg); err == nil {
			t.Fatal("invalid URL")
		}
	}
	if _, err := NewRemote("https://example.invalid", identity, nil); err == nil {
		t.Fatal("unverified TLS")
	}
	ctx := t.Context()
	denied := open(AuthorityHandler(identity, [32]byte{}, authority))
	if _, err = denied.ExecuteFence(ctx, term, f); !errors.Is(err, ErrDenied) {
		t.Fatal(err)
	}
	approved := sha256.Sum256(cfg.Certificates[0].Certificate[0])
	remote := open(AuthorityHandler(identity, approved, authority))
	stale := term
	stale.Epoch--
	other := f.Clone()
	other.Revision--
	if _, err = remote.ExecuteFence(ctx, stale, f); err == nil {
		t.Fatal("old term authorized")
	}
	if _, err = remote.ExecuteFence(ctx, term, other); err == nil || host.fences != 0 {
		t.Fatal("stale record authorized")
	}
	if _, err = remote.ExecuteFence(ctx, term, f); !errors.Is(err, models.ErrResultUnknown) || host.fences != 1 {
		t.Fatal(err)
	}
	current, err := remote.Query(ctx, term, f)
	if err != nil || current.State != Fencing {
		t.Fatal(err, current.State)
	}
	proof, err := remote.ExecuteFence(ctx, term, f)
	if err != nil || proof.State != Fenced || host.fences != 1 {
		t.Fatal("repeated effect or invalid proof")
	}
	for _, code := range []int{200, 307, 503} {
		invalid := open(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Location", remote.endpoint)
			w.WriteHeader(code)
			_, _ = w.Write([]byte("{}"))
		}))
		if _, err = invalid.Query(ctx, term, f); !errors.Is(err, models.ErrResultUnknown) {
			t.Fatal(code, err)
		}
	}
	expired, cancel := context.WithDeadline(ctx, time.Now().Add(-time.Second))
	defer cancel()
	if _, err = remote.Query(expired, term, f); err == nil {
		t.Fatal("expired request")
	}
}
