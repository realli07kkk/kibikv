package topom

import (
	"bufio"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

func TestCommandControlLifecycle(t *testing.T) {
	s := openTopom(t)
	defer s.Close()
	a, c := openProxy(t)
	defer c.Shutdown()
	b, d := openProxy(t)
	defer d.Shutdown()
	contextCreateProxy(t, s, a)
	contextCreateProxy(t, s, b)
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	if err := d.Start(); err != nil {
		t.Fatal(err)
	}
	x, y := sessionSocket(t, a.ProxyAddr), sessionSocket(t, b.ProxyAddr)
	cli := newApiClient(s)
	path := cli.encodeURL("/api/topom/policies/%s/command-control", cli.xauth)
	var v PolicyView
	req := json.RawMessage(fmt.Sprintf(`{"expected_revision":0,"rules":[{"id":"lock","mode":"enforce","action":"deny","commands":["select"],"match":{"db":3},"targets":[%q]}]}`, a.Token))
	if e := rpc.ApiPutJson(path, req, &v); e != nil || v.Revision != 1 {
		t.Fatal(e, v)
	}
	for _, node := range v.Proxies {
		if node.Status != "ready" {
			t.Fatal(node)
		}
	}
	send := []byte("*2\r\n$6\r\nSELECT\r\n$1\r\n2\r\n")
	x.Write(send)
	y.Write(send)
	if resp, err := bufio.NewReader(x).ReadString('\n'); err != nil || resp != "-NOPERM command denied by proxy policy\r\n" {
		t.Fatal(resp, err)
	}
	if resp, err := bufio.NewReader(y).ReadString('\n'); err != nil || resp != "+OK\r\n" {
		t.Fatal(resp, err)
	}
	if e := rpc.ApiPutJson(path, json.RawMessage(`{"expected_revision":1,"rollback":0}`), &v); e != nil || v.Revision != 2 {
		t.Fatal(e, v)
	}
	x.Write(send)
	if resp, err := bufio.NewReader(x).ReadString('\n'); err != nil || resp != "+OK\r\n" {
		t.Fatal(resp, err)
	}
}
