package topom

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/audit"
	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

func TestAuditAPI(t *testing.T) {
	cfg := *config
	cfg.AuditDirectory = t.TempDir()
	cfg.AuditEnabled = true
	s, e := New(newDiskClient(t), &cfg)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	if e = s.Start(false); e != nil {
		t.Fatal(e)
	}
	a, c := openConfiguredProxy(t, func(x *proxy.Config) { x.AuditEnabled = true; x.AuditDirectory = cfg.AuditDirectory })
	defer c.Shutdown()
	b, off := openProxy(t)
	defer off.Shutdown()
	contextCreateProxy(t, s, a)
	contextCreateProxy(t, s, b)
	cli := newApiClient(s)
	path := cli.encodeURL("/api/topom/audit/%s", cli.xauth)
	var v audit.Result
	if rpc.ApiGetJson(cli.encodeURL("/api/topom/audit/invalid"), &v) == nil {
		t.Fatal("xauth")
	}
	if rpc.ApiGetJson(path+"?limit=999", &v) == nil {
		t.Fatal("invalid filter")
	}
	action := proxy.AuditControl{Operation: "start", Seconds: 60, Match: proxy.RequestMatch{Key: "private-audit-arg"}}
	if err := rpc.ApiPutJson(path, action, &v); err != nil || len(v.Sources) != 3 {
		t.Fatal(err, v)
	}
	var live, disabled bool
	for _, x := range v.Sources {
		if x.Token == a.Token && x.ExpiresAt > 0 {
			live = true
		}
		if x.Token == b.Token && x.State == "disabled" {
			disabled = true
		}
	}
	if !live || !disabled {
		t.Fatal(v)
	}
	var out json.RawMessage
	e = rpc.ApiPutJson(cli.encodeURL("/api/topom/proxy/qps-limit/%s", cli.xauth), map[string]int{"limit": 9}, &out)
	if e != nil {
		t.Fatal(e)
	}
	rejected := serveTopomAPIRequest(t, newApiServer(s), topomAPIRequest{method: "GET", path: "/api/topom/audit/" + cli.xauth, headers: map[string]string{consoleauth.Header: "fake-user"}})
	requireTopomAPIStatus(t, rejected, http.StatusForbidden)
	var got, denied bool
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); {
		v = audit.Result{}
		if err := rpc.ApiGetJson(path+"?kind=admin", &v); err != nil {
			t.Fatal(err)
		}
		for _, r := range v.Records {
			if r.Operation == "console_auth" && r.User == "unauthenticated" && r.Code == "403" && r.Outcome == "error" {
				denied = true
			}
			if r.Operation == "PUT /api/topom/proxy/qps-limit" && strings.Contains(r.Before, "qps=0") && strings.Contains(r.After, "qps=9") && r.Outcome == "ok" {
				got = true
			}
		}
		if got && denied {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !got || !denied {
		t.Fatal("audit change missing", v)
	}
	resp, err := http.Get(path + "?format=jsonl&kind=admin")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil || len(data) == 0 || !bytes.Contains(data, []byte("qps=9")) {
		t.Fatal(err, string(data))
	}
	for _, secret := range []string{cli.xauth, action.Match.Key, cfg.ProductAuth} {
		if bytes.Contains(data, []byte(secret)) {
			t.Fatal("audit leak")
		}
	}
	for _, line := range bytes.Split(bytes.TrimSpace(data), []byte{'\n'}) {
		var r audit.Record
		if err = json.Unmarshal(line, &r); err != nil || r.Kind != "admin" {
			t.Fatal(r, err)
		}
	}
	action = proxy.AuditControl{Operation: "stop"}
	v = audit.Result{}
	if err = rpc.ApiPutJson(path+"?token="+a.Token, action, &v); err != nil || len(v.Sources) != 1 || v.Sources[0].ExpiresAt != 0 {
		t.Fatal(v, err)
	}
	if e = c.Shutdown(); e != nil {
		t.Fatal(e)
	}
	if err = rpc.ApiGetJson(path, &v); err != nil || !v.Incomplete {
		t.Fatal("missing coverage", err)
	}
}
