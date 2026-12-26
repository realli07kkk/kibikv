package topom

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/realli07kkk/kibikv/pkg/models"
)

func TestManagedMoveLiveEntry(t *testing.T) {
	var current atomic.Pointer[models.Proxy]
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != "GET" || r.URL.Path != "/api/proxy/model" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(400)
			return
		}
		if p := current.Load(); p != nil {
			json.NewEncoder(w).Encode(p)
		} else {
			w.WriteHeader(503)
		}
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	t1 := models.Term{ClusterIdentity: models.ClusterIdentity{Name: "orders"}, Epoch: 33}
	p := models.Proxy{Token: "entry", ProductName: t1.Name, AdminAddr: addr, ProxyAddr: "proxy.test:12", StartTime: "old", SlotMoveProtocol: models.SlotMoveProtocol, ControlProtocol: models.LeaseProtocol, AdmissionEpoch: t1.Epoch}
	s := &Topom{config: NewDefaultConfig(), managed: &managedRuntime{resources: map[string]models.Resource{addr: {Kind: "proxy", Token: p.Token, Address: addr, BootID: p.StartTime, Aliases: []string{p.ProxyAddr}}}}}
	s.config.ProductName = t1.Name
	for i, modify := range []func(*models.Proxy){
		func(*models.Proxy) {}, func(v *models.Proxy) { v.SlotMoveProtocol = 0 }, func(v *models.Proxy) { v.ControlProtocol++ }, func(v *models.Proxy) { v.StartTime = "new" },
		func(v *models.Proxy) { v.Token = "different" }, func(v *models.Proxy) { v.ProductName = "another" }, nil, func(*models.Proxy) {},
	} {
		v := p
		if modify == nil {
			current.Store(nil)
		} else {
			modify(&v)
			current.Store(&v)
		}
		err := s.verifyMoveEntry(t.Context(), t1, &p)
		if (err == nil) != (i == 0 || i == 7) || calls.Load() != int64(i+1) {
			t.Fatalf("case %d: %v, reads %d", i, err, calls.Load())
		}
	}
	p.SlotMoveProtocol = 0
	if s.verifyMoveEntry(t.Context(), t1, &p) == nil || calls.Load() != 8 {
		t.Fatal("legacy registration contacted")
	}
}
