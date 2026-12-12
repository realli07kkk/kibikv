package topom

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

func TestProxyPolicyLifecycle(t *testing.T) {
	s := openTopom(t)
	defer s.Close()
	a, c := openProxy(t)
	defer c.Shutdown()
	b, d := openProxy(t)
	defer d.Shutdown()
	contextCreateProxy(t, s, a)
	contextCreateProxy(t, s, b)
	for _, x := range []*proxy.ApiClient{c, d} {
		if e := x.Start(); e != nil {
			t.Fatal(e)
		}
	}
	api := newApiClient(s)
	endpoint := api.encodeURL("/api/topom/policies/%s/rate-limit", api.xauth)
	var result PolicyView
	if e := rpc.ApiGetJson(endpoint, &result); e != nil || result.Revision != 0 || len(result.Proxies) != 2 {
		t.Fatal(e, result)
	}
	for _, body := range []string{
		`{"rules":[]}`, `{"expected_revision":2,"rules":[]}`, `{"expected_revision":0}`,
		`{"expected_revision":0,"rules":null}`, `{"expected_revision":0,"rules":[{"mode":"observe","id":"x","qps":1,"targets":["gone"]}]}`,
		`{"expected_revision":0,"rules":[],"rollback":1}`, `{"expected_revision":0,"rules":[],"rules":[]}`,
	} {
		if e := rpc.ApiPutJson(endpoint, json.RawMessage(body), &result); e == nil {
			t.Fatal(body)
		}
	}
	put := func(body string) PolicyView {
		t.Helper()
		var v PolicyView
		if e := rpc.ApiPutJson(endpoint, json.RawMessage(body), &v); e != nil {
			t.Fatal(e)
		}
		return v
	}
	v := put(fmt.Sprintf(`{"expected_revision":0,"rules":[{"id":"a","mode":"observe","targets":[%q],"qps":2}]}`, a.Token))
	if v.Revision != 1 || len(v.History) != 1 || v.History[0].Revision != 0 || len(v.Proxies) != 2 {
		t.Fatal(v)
	}
	for _, n := range v.Proxies {
		if n.Status != "ready" || n.Revision != 1 || (n.Token == a.Token) != (len(n.Counters) == 1) {
			t.Fatalf("%+v", n)
		}
	}
	sessionSocket(t, a.ProxyAddr)
	v = put(`{"expected_revision":1,"retry":true}`)
	for _, x := range v.Proxies {
		if x.Token == a.Token && x.Counters[0].Matched != 1 {
			t.Fatal(x)
		}
	}
	v = put(`{"expected_revision":1,"rollback":0}`)
	if v.Revision != 2 || len(v.History) != 2 || v.Proxies[0].Status != "ready" || len(v.Proxies[0].Counters) > 0 {
		t.Fatal(v)
	}
	v = put(`{"expected_revision":2,"rollback":1}`)
	if v.Revision != 3 {
		t.Fatal(v)
	}
	h, e := s.store.LoadPolicy(proxy.RateLimitPolicy)
	if e != nil || h.Digest() != v.Digest() || h.Revision != 3 {
		t.Fatal(h, e)
	}
	if e := s.ReinitProxy(a.Token); e != nil {
		t.Fatal(e)
	}
	newer := h.Policy
	newer.Revision = 20
	if _, e := c.Policy(newer.Kind, &newer); e != nil {
		t.Fatal(e)
	}
	var got PolicyView
	if e := rpc.ApiGetJson(endpoint, &got); e != nil {
		t.Fatal(e)
	}
	for _, x := range got.Proxies {
		if x.Token == a.Token && x.Status != "conflict" {
			t.Fatal(x)
		}
	}
	if e := d.Shutdown(); e != nil {
		t.Fatal(e)
	}
	v = put(`{"expected_revision":3,"rules":[]}`)
	if v.Revision != 4 || len(v.Proxies) != 2 || v.Proxies[0].Status == "ready" || v.Proxies[1].Status == "ready" {
		t.Fatal(v)
	}
	if rpc.ApiGetJson(api.encodeURL("/api/topom/policies/bad/rate-limit"), &v) == nil {
		t.Fatal("missing auth")
	}
}

func TestProxyPolicyRepair(t *testing.T) {
	s := openTopom(t)
	defer s.Close()
	zero := int64(0)
	_, e := s.persistPolicy(proxy.RateLimitPolicy, PolicyUpdate{Expected: &zero, Rules: json.RawMessage(`[{"id":"p","mode":"observe","qps":10}]`)})
	if e != nil {
		t.Fatal(e)
	}
	a, c := openProxy(t)
	defer c.Shutdown()
	contextCreateProxy(t, s, a)
	if _, e := s.readTopoSnapshot(); e != nil {
		t.Fatal(e)
	}
	st, e := c.Stats(0)
	if e != nil || st.Policies[proxy.RateLimitPolicy].Revision != 0 {
		t.Fatal(e)
	}
	s.reconcileProxyConfig(a, st)
	v, e := c.Policy(proxy.RateLimitPolicy, nil)
	if e != nil || v.Revision != 1 {
		t.Fatal(v, e)
	}
	if e := s.ReinitProxy(a.Token); e != nil {
		t.Fatal(e)
	}
	for i := int64(1); i <= 12; i++ {
		if _, e := s.persistPolicy(proxy.RateLimitPolicy, PolicyUpdate{Expected: &i, Rules: json.RawMessage("[]")}); e != nil {
			t.Fatal(e)
		}
	}
	s.dirtyCacheAll()
	snap, e := s.readTopoSnapshot()
	if e != nil {
		t.Fatal(e)
	}
	h := snap.policies[proxy.RateLimitPolicy]
	if h.Revision != 13 || len(h.History) != models.MaxPolicyHistory || h.History[0].Revision != 12 {
		t.Fatal(h)
	}
}
