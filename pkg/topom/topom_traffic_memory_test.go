package topom

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	rt "github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

func TestTrafficCandidateMemory(t *testing.T) {
	s := openTopom(t)
	defer s.Close()
	const key = "private-memory-key"
	be := rt.NewServer(t, func(a []string) *rt.Resp {
		switch strings.ToUpper(a[0]) {
		case "GET":
			return rt.Bulk("ok")
		case "MEMORY":
			return rt.Int("2304")
		case "HOTKEYS":
			return rt.Error("ERR unknown command")
		}
		return rt.OK()
	})
	slot := int(proxy.Hash([]byte(key)) % models.MaxSlotNum)
	contextCreateGroup(t, s, &models.Group{Id: 3, Servers: []*models.GroupServer{{Addr: be.Addr()}}})
	contextUpdateSlotMapping(t, s, &models.SlotMapping{Id: slot, GroupId: 3})
	p, c := openConfiguredProxy(t, func(c *proxy.Config) { c.ProxyRawPassthrough = true })
	defer c.Shutdown()
	contextCreateProxy(t, s, p)
	if e := c.FillSlots(&models.Slot{Id: slot, BackendAddr: be.Addr(), BackendAddrGroupId: 3, ForwardMethod: models.ForwardSync}); e != nil {
		t.Fatal(e)
	}
	if e := c.Start(); e != nil {
		t.Fatal(e)
	}
	if _, e := s.Traffic(&proxy.TrafficPolicy{SampleEvery: 1, Seconds: 60}, 60); e != nil {
		t.Fatal(e)
	}
	conn := sessionSocket(t, p.ProxyAddr)
	in := bufio.NewReader(conn)
	get := func() {
		t.Helper()
		if _, e := fmt.Fprintf(conn, "*2\r\n$3\r\nGET\r\n$%d\r\n%s\r\n", len(key), key); e != nil {
			t.Fatal(e)
		}
		if a, e := in.ReadString('\n'); e != nil || a != "$2\r\n" {
			t.Fatal(e, a)
		}
		if a, e := in.ReadString('\n'); e != nil || a != "ok\r\n" {
			t.Fatal(e, a)
		}
	}
	get()
	view, e := s.Traffic(nil, 60)
	if e != nil || len(view.Keys) != 1 || view.Keys[0].SourceToken != p.Token || len(view.Requests) != 1 || view.Requests[0].Proxy != p.ProxyAddr {
		t.Fatal(e, view.Keys)
	}
	api := newApiClient(s)
	path := api.encodeURL("/api/topom/diagnostics/traffic/memory/%s", api.xauth)
	u := MemoryCheck{Token: p.Token, MemoryCandidate: proxy.MemoryCandidate{DB: 3, Slot: slot, ID: view.Keys[0].ID, CaptureID: view.CaptureID}}
	var result proxy.MemoryResult
	if rpc.ApiPutJson(path, u, &result) == nil {
		t.Fatal("must confirm")
	}
	u.Confirm = true
	invalid := u
	invalid.DB = 0
	if rpc.ApiPutJson(path, invalid, &result) == nil {
		t.Fatal("wrong database")
	}
	if e := rpc.ApiPutJson(path, u, &result); e != nil || result.Status != "waiting" || be.CountCommand("MEMORY") != 0 {
		t.Fatal(result, e)
	}
	get()
	get()
	for deadline := time.Now().Add(time.Second); ; {
		v, e := c.Traffic(nil, 60)
		if e != nil || v.Memory == nil {
			t.Fatal(e)
		}
		if v.Memory.Status == "ok" {
			data, _ := json.Marshal(v)
			if v.Memory.Bytes != 2304 || v.Memory.DB != 3 || bytes.Contains(data, []byte(key)) {
				t.Fatal("bad result")
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal(v.Memory)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if be.CountCommand("MEMORY") != 1 || rpc.ApiPutJson(path, u, &result) == nil {
		t.Fatal("unbounded checks")
	}
	for _, a := range be.Commands() {
		if strings.EqualFold(a[0], "MEMORY") && strings.Join(a[1:], " ") != "USAGE "+key+" SAMPLES 5" {
			t.Fatal("incorrect probe")
		}
	}
	if _, e := s.Traffic(&proxy.TrafficPolicy{SampleEvery: 1, Seconds: 60}, 60); e != nil {
		t.Fatal(e)
	}
	if rpc.ApiPutJson(path, u, &result) == nil {
		t.Fatal("capture replay")
	}
}
