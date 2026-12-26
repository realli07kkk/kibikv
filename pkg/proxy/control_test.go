package proxy

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/models"
)

type writeRoutes []string

func (r *writeRoutes) Get(string, http.HandlerFunc)        {}
func (r *writeRoutes) Put(path string, _ http.HandlerFunc) { *r = append(*r, path) }

type testAuthority struct{ current models.Term }

func (a *testAuthority) CheckTerm(_ context.Context, t models.Term) error {
	if a.current != t {
		return errors.New("wrong term")
	}
	return nil
}

func TestControlColdStartAndMixedBatch(t *testing.T) {
	cfg := newProxyConfig()
	cfg.ProductName = "orders"
	id := models.ClusterIdentity{ID: uuid.NewString(), Name: cfg.ProductName, Generation: 1}
	term := models.Term{ClusterIdentity: id, Epoch: 8, Lease: 88, Mod: 9, Owner: uuid.NewString(), Leadership: models.Leadership{Protocol: models.LeaseProtocol, NodeID: "a", BootID: uuid.NewString(), Phase: models.Recovering}}
	key := consoleauth.NewKey()
	a := &testAuthority{term}
	p, err := New(cfg, WithControl(id, "a:1,b:2", key, a))
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	p.SetTopomAdminAddr("")
	m := p.Model()
	api := NewApiClient(m.AdminAddr)
	api.SetXAuth(cfg.ProductName, cfg.ProductAuth, m.Token)
	var routes writeRoutes
	(&apiServer{proxy: p}).registerProxyRoutes(&routes)
	if len(routes) == 0 {
		t.Fatal("empty write coverage")
	}
	for _, path := range routes {
		req := httptest.NewRequest("PUT", strings.ReplaceAll(path, "{xauth}", p.XAuth()), nil)
		rec := httptest.NewRecorder()
		newApiServer(p).ServeHTTP(rec, req)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "control term required") {
			t.Fatal("unguarded", path)
		}
	}
	original := models.Admission{Term: term, Token: m.Token, StartTime: m.StartTime}
	stale := original
	stale.Term.Epoch--
	if api.Admit(t.Context(), stale, nil, key) == nil || api.Admit(t.Context(), original, nil, consoleauth.NewKey()) == nil {
		t.Fatal("old or unauthenticated request admitted first")
	}
	full := &StableConfig{Slots: make([]*models.Slot, models.MaxSlotNum)}
	for i := range full.Slots {
		full.Slots[i] = &models.Slot{Id: i, DispatchSeq: 1, DispatchEpoch: term.Epoch}
	}
	if api.Admit(t.Context(), original, full, key) == nil {
		t.Fatal("admitted without barrier")
	}
	if err := api.Admit(t.Context(), original, nil, key); err != nil {
		t.Fatal(err)
	}
	full.Slots[len(full.Slots)-1].DispatchEpoch--
	if api.Admit(t.Context(), original, full, key) == nil || p.IsOnline() || p.Slots()[0].DispatchEpoch != 0 {
		t.Fatal("applied mixed batch")
	}
	full.Slots[len(full.Slots)-1].DispatchEpoch++
	full.Slots[0].MigrateFrom = "127.0.0.1:6379"
	if api.Admit(t.Context(), original, full, key) == nil || p.IsOnline() {
		t.Fatal("accepted migration")
	}
	full.Slots[0].MigrateFrom = ""
	if err := api.Admit(t.Context(), original, full, key); err != nil {
		t.Fatal(err)
	}
	p.SetTopomAdminAddr("")
	if !p.IsOnline() {
		t.Fatal("valid batch unavailable")
	}
	full.Slots[0].BackendAddr = "127.0.0.1:12345"
	if api.Admit(t.Context(), original, full, key) == nil || p.Slots()[0].BackendAddr != "" {
		t.Fatal("accepted conflicting batch")
	}
	if api.Shutdown() == nil || p.IsClosed() {
		t.Fatal("legacy write accepted")
	}
}

// 接入地址和 token 均不变。先让旧进程对本轮消息实际签收，再用其回执答复新的请求。
func TestSharedControlRestartReceipt(t *testing.T) {
	cfg := newProxyConfig()
	cfg.AdminAddr, cfg.ProxyAddr = "127.0.0.1:0", "127.0.0.1:0"
	cfg.ProductName = "orders"
	id := models.ClusterIdentity{ID: uuid.NewString(), Name: cfg.ProductName, Generation: 1}
	term := models.Term{ClusterIdentity: id, Epoch: 8, Lease: 88, Mod: 9, Owner: uuid.NewString(), Leadership: models.Leadership{Protocol: models.LeaseProtocol, NodeID: "a", BootID: uuid.NewString(), Phase: models.Recovering}}
	key := consoleauth.NewKey()
	start := func() *Proxy {
		p, err := New(cfg, WithControl(id, "a:1,b:2", key, &testAuthority{term}))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { p.Close() })
		p.SetTopomAdminAddr("")
		return p
	}
	old := start()
	m := old.Model()
	oldReq := models.Admission{Term: term, Token: m.Token, StartTime: m.StartTime}
	config := &StableConfig{Slots: make([]*models.Slot, models.MaxSlotNum)}
	for i := range config.Slots {
		config.Slots[i] = &models.Slot{Id: i, DispatchSeq: 1, DispatchEpoch: term.Epoch}
	}
	client := func(addr string) *ApiClient {
		c := NewApiClient(addr)
		c.SetXAuth(cfg.ProductName, cfg.ProductAuth, m.Token)
		return c
	}
	if err := client(m.AdminAddr).Admit(t.Context(), oldReq, nil, key); err != nil {
		t.Fatal(err)
	}
	captured := make(chan string, 1)
	intercept := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		result := httptest.NewRecorder()
		newApiServer(old).ServeHTTP(result, r)
		captured <- result.Body.String()
		w.WriteHeader(result.Code)
		w.Write(result.Body.Bytes())
	}))
	defer intercept.Close()
	if err := client(intercept.Listener.Addr().String()).Admit(t.Context(), oldReq, config, key); err != nil {
		t.Fatal(err)
	}
	receipt := <-captured
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	cfg.AdminAddr, cfg.ProxyAddr, cfg.ProxyToken = m.AdminAddr, m.ProxyAddr, m.Token
	next := start()
	actual := next.Model()
	if actual.Token != m.Token || actual.AdminAddr != m.AdminAddr || actual.ProxyAddr != m.ProxyAddr || actual.StartTime == m.StartTime {
		t.Fatal("same-address restart not reached")
	}
	live := client(actual.AdminAddr)
	if err := live.Admit(t.Context(), oldReq, nil, key); err == nil {
		t.Fatal("new instance took old admission")
	}
	replay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(receipt)) }))
	defer replay.Close()
	fresh := oldReq
	fresh.StartTime = actual.StartTime
	for _, req := range []models.Admission{oldReq, fresh} {
		if _, err := client(replay.Listener.Addr().String()).AdmitWithReceipt(t.Context(), req, config, key); err == nil {
			t.Fatal("reused previous receipt")
		}
	}
	if next.IsOnline() {
		t.Fatal("restart reclaimed old routes")
	}
	if err := live.Admit(t.Context(), fresh, nil, key); err != nil {
		t.Fatal(err)
	}
	if digest, err := live.AdmitWithReceipt(t.Context(), fresh, config, key); err != nil || digest != config.Digest() || !next.IsOnline() {
		t.Fatal("fresh confirmation failed", err)
	}
	next.SetTopomAdminAddr("")
}
