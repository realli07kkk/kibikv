package topom

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

func TestParametersAPIRollout(t *testing.T) {
	s := openTopom(t)
	defer s.Close()
	a, c := openConfiguredProxy(t, func(cfg *proxy.Config) {
		cfg.SessionAuth = "hidden-auth"
		cfg.MirrorPassword = "hidden-mirror"
		cfg.HotKeyCacheKeys = []string{"hidden-key"}
	})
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
	path := api.encodeURL("/api/topom/parameters/%s", api.xauth)
	var base ParametersView
	if e := rpc.ApiGetJson(path, &base); e != nil || base.Revision != 0 || len(base.Nodes) != 3 || len(base.Definitions) < 35 {
		t.Fatal(e, len(base.Definitions))
	}
	for _, def := range base.Definitions {
		if def.Description == "" || def.Category == "" || def.Activation == "" {
			t.Fatal("missing documentation", def)
		}
	}
	rules := json.RawMessage(fmt.Sprintf(`{"expected_revision":0,"rules":[
 {"id":"tpl","template":true,"component":"proxy","values":{"proxy_max_clients":17}},
 {"id":"edge","component":"proxy","targets":[%q],"values":{"session_max_pipeline":41}},
 {"id":"slots","component":"dashboard","values":{"migration_parallel_slots":3,"migration_async_numkeys":97}}]}`, a.Token))
	if e := rpc.ApiPutJson(api.encodeURL("/api/topom/policies/%s/parameters", api.xauth), rules, nil); e == nil {
		t.Fatal("bypassed reserved parameter route")
	}
	var v ParametersView
	if e := rpc.ApiPutJson(path, rules, &v); e != nil {
		t.Fatal(e)
	}
	if e := rpc.ApiPutJson(path, rules, nil); e == nil {
		t.Fatal("accepted old revision")
	}
	if v.Revision != 1 || len(v.History) != 1 || !slices.Equal(v.Inconsistent, []string{"session_max_pipeline"}) {
		t.Fatal(v.Revision, v.Inconsistent)
	}
	for _, p := range v.Nodes {
		if p.Status != "ready" || len(p.Drift) != 0 || p.Revision != 1 {
			t.Fatal("bad status", p)
		}
		switch p.Token {
		case a.Token:
			if p.Current["session_max_pipeline"] != "41" || p.Current["proxy_max_clients"] == "17" {
				t.Fatal("template became live", p)
			}
		case b.Token:
			if p.Current["session_max_pipeline"] == "41" {
				t.Fatal("rollout leak", p)
			}
		default:
			if p.Current["migration_parallel_slots"] != "3" || p.Target["migration_async_numkeys"] != "97" {
				t.Fatal(p)
			}
		}
	}
	if x := s.migrationParameters(); x.keys != 97 || x.parallel != 3 {
		t.Fatal(x)
	}
	if b, _ := json.Marshal(v); bytes.Contains(b, []byte("hidden-")) || bytes.Contains(b, []byte("topom_auth")) {
		t.Fatal("leaked credentials")
	}
	s.mu.Lock()
	s.dirtyCacheAll()
	_, e := s.newContext()
	s.mu.Unlock()
	if e != nil || s.migrationParameters().keys != 97 {
		t.Fatal("not restored", e)
	}
	var off ParametersView
	if e := rpc.ApiPutJson(path, json.RawMessage(`{"expected_revision":1,"rollback":0}`), &off); e != nil || off.Revision != 2 || len(off.Inconsistent) != 0 || s.migrationParameters().keys != s.config.MigrationAsyncNumKeys {
		t.Fatal(e, off)
	}
	if e := rpc.ApiGetJson(api.encodeURL("/api/topom/parameters/bad"), nil); e == nil {
		t.Fatal("missing auth")
	}
}

func TestParameterValkeyObservationOnly(t *testing.T) {
	now := time.Now()
	st := &RedisStats{UnixTime: now.Unix(), Stats: map[string]string{"maxmemory": "500", "maxmemory_policy": "allkeys-lru", "requirepass": "hidden", "masterauth": "hidden", "other": "hidden"}}
	p := parameterServerNode("db", st, now, time.Minute)
	if p.Status != "ready" || len(p.Current) != 2 || p.Current["maxmemory"] != "500" || len(p.Target) != 0 {
		t.Fatal(p)
	}
	st.Stats["maxmemory_policy"] = "unexpected"
	if n := parameterServerNode("db", st, now, time.Minute); len(n.Current) != 1 {
		t.Fatal(n)
	}
	if n := parameterServerNode("db", st, now.Add(time.Hour), time.Minute); n.Status != "stale" || len(n.Current) > 0 {
		t.Fatal(n)
	}
	s := openTopom(t)
	defer s.Close()
	contextCreateGroup(t, s, &models.Group{Id: 1, Servers: []*models.GroupServer{{Addr: "127.0.0.1:0"}}})
	v, e := s.parameterView(nil)
	if e != nil || len(v.Nodes) != 2 || v.Nodes[1].Component != "valkey" || v.Nodes[1].Status != "missing" {
		t.Fatal(v, e)
	}
}
