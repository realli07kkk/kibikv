package proxy

import (
	"strings"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
	rt "github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
)

func TestTrafficLargeCommands(t *testing.T) {
	d := NewRouter(newProxyConfig())
	defer d.Close()
	captureTraffic(d, 1)
	r := &Request{OpStr: "MGET", Multi: redisMultiBulk("MGET", "alpha", "bravo")}
	d.startTraffic(r)
	resp := rt.Array(rt.Bulk(strings.Repeat("a", 80)), rt.Bulk(strings.Repeat("b", 100)))
	r.traffic.finish(r, resp.Type, resp, nil)
	v := d.trafficSnapshot(time.Now(), 60)
	if len(v.Requests) != 1 || v.Requests[0].Slot != -1 || v.Requests[0].Keys != 2 || v.Replies[0].Output != uint64(mirrorRespSize(resp)) ||
		v.Totals.MaxRequest != uint64(r.inputSize()) || v.Totals.MaxReply != v.Replies[0].Output {
		t.Fatal(v.LargeCommands)
	}
	for _, k := range v.Keys {
		if k.MaxRequest >= v.Requests[0].Input || k.MaxReply >= v.Replies[0].Output {
			t.Fatal("batch charged to key")
		}
	}
	var top LargeCommands
	for i := range 80 {
		top.observe(LargeCommand{Input: uint64(i), Output: uint64(80 - i)})
	}
	if len(top.Requests) != 16 || top.Requests[0].Input != 79 || top.Replies[0].Output != 80 || top.Requests[15].Input != 64 {
		t.Fatal(top)
	}
}

func TestTrafficMemoryBoundaries(t *testing.T) {
	for _, outcome := range []string{"missing", "unsupported_or_denied", "request_error", "stale", "expired"} {
		t.Run(outcome, func(t *testing.T) {
			be := rt.NewServer(t, func(a []string) *rt.Resp {
				if strings.EqualFold(a[0], "MEMORY") {
					if outcome == "missing" {
						return redis.NewBulkBytes(nil)
					}
					return rt.Error("NOPERM secret")
				}
				return rt.OK()
			})
			d := NewRouter(newProxyConfig())
			defer d.Close()
			d.Start()
			key := "candidate"
			slot := int(Hash([]byte(key)) % MaxSlotNum)
			if e := d.FillSlot(&models.Slot{Id: slot, BackendAddr: be.Addr(), BackendAddrGroupId: 3, ForwardMethod: models.ForwardSync}); e != nil {
				t.Fatal(e)
			}
			captureTraffic(d, 1)
			issue := func(resp *redis.Resp) {
				r := &Request{OpStr: "GET", Multi: redisMultiBulk("GET", key)}
				d.startTraffic(r)
				r.traffic.finish(r, resp.Type, resp, nil)
			}
			issue(rt.Bulk("value"))
			v := d.trafficSnapshot(time.Now(), 60)
			u := MemoryRequest{MemoryCandidate: MemoryCandidate{CaptureID: v.CaptureID, DB: 0, ID: v.Keys[0].ID, Slot: slot}, Group: 3, Primary: be.Addr()}
			if _, e := d.armMemoryCheck(u, time.Now()); e != nil {
				t.Fatal(e)
			}
			if outcome == "expired" {
				if m := d.trafficSnapshot(time.Now().Add(31*time.Second), 60).Memory; m.Status != "expired" {
					t.Fatal(m)
				}
				return
			}
			if outcome == "stale" {
				d.topoVersion.Add(1)
			}
			if outcome == "request_error" {
				issue(rt.Error("ERR failed"))
			} else {
				issue(rt.Bulk("ok"))
			}
			for deadline := time.Now().Add(time.Second); ; {
				m := d.trafficSnapshot(time.Now(), 60).Memory
				if m.Status == outcome {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal(m)
				}
				time.Sleep(time.Millisecond)
			}
			if (outcome == "request_error" || outcome == "stale") && be.CountCommand("MEMORY") != 0 {
				t.Fatal("unsafe query")
			}
		})
	}
}
