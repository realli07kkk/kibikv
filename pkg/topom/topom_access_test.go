package topom

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

func TestAccessPreviewAndRollback(t *testing.T) {
	s := openTopom(t)
	defer s.Close()
	a, c := openProxy(t)
	defer c.Shutdown()
	b, d := openProxy(t)
	defer d.Shutdown()
	contextCreateProxy(t, s, a)
	contextCreateProxy(t, s, b)
	cli := newApiClient(s)
	path := cli.encodeURL("/api/topom/policies/%s/access-control", cli.xauth)
	body := fmt.Sprintf(`[{"id":"g","action":"group","sources":["192.0.2.0/24"]},{"id":"w","mode":"enforce","action":"whitelist","groups":["g"],"targets":[%q]}]`, a.Token)
	preview := cli.encodeURL("/api/topom/access-preview/%s", cli.xauth)
	resp, err := http.Post(preview, "application/json", bytes.NewBufferString(`{"ip":"127.0.0.1","rules":`+body+"}"))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var decisions map[string]proxy.AccessDecision
	if e := json.NewDecoder(resp.Body).Decode(&decisions); e != nil || len(decisions) != 2 || decisions[a.Token].Allowed || !decisions[b.Token].Allowed {
		t.Fatal(decisions, e)
	}
	x, e := c.Policy(proxy.AccessPolicy, nil)
	if e != nil || x.Revision != 0 || len(x.Counters) > 0 {
		t.Fatal("preview mutated rules")
	}
	var v PolicyView
	req := json.RawMessage(`{"expected_revision":0,"rules":` + body + "}")
	if err = rpc.ApiPutJson(path, req, &v); err != nil || v.Revision != 1 {
		t.Fatal(v, err)
	}
	for _, row := range v.Proxies {
		if row.Status != "ready" || (row.Token == a.Token) != (len(row.Counters) == 1) {
			t.Fatal(row)
		}
	}
	if err = rpc.ApiPutJson(path, json.RawMessage(`{"expected_revision":1,"rollback":0}`), &v); err != nil || v.Revision != 2 || string(v.Rules) != "[]" {
		t.Fatal(err, v)
	}
	if err = rpc.ApiPutJson(path, json.RawMessage(`{"expected_revision":2,"rollback":1}`), &v); err != nil || v.Revision != 3 {
		t.Fatal(err, v)
	}
	if err = s.ReinitProxy(a.Token); err != nil {
		t.Fatal(err)
	}
}
