package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

func captureTraffic(d *Router, rate int) {
	d.configureTraffic(TrafficCapture{TrafficPolicy{rate, 300}, strings.Repeat("1f", 32)}, time.Now())
}

func TestTrafficKeys(t *testing.T) {
	for _, c := range []struct {
		args []string
		keys []string
	}{
		{[]string{"MSET", "k", "secret", "v", "another"}, []string{"k", "v"}},
		{[]string{"SINTERCARD", "2", "{z}a", "{z}b", "LIMIT", "3"}, []string{"{z}a", "{z}b"}},
		{[]string{"ZUNIONSTORE", "{x}d", "1", "{x}s"}, []string{"{x}s", "{x}d"}},
		{[]string{"EVAL", "secret", "1", "k", "v"}, []string{"k"}},
		{[]string{"EVAL", "secret", "0", "v"}, nil},
		{[]string{"XREAD", "STREAMS", "{t}q", "{t}w", "0", "0"}, []string{"{t}q", "{t}w"}},
		{[]string{"XGROUP", "CREATE", "q", "g", "$"}, []string{"q"}},
		{[]string{"AUTH", "password"}, nil},
		{[]string{"unknown", "secret"}, nil},
	} {
		r := &Request{OpStr: c.args[0], Multi: redisMultiBulk(c.args...)}
		keys := r.keysForPolicy()
		if keys.n != len(c.keys) {
			t.Fatal(c.args, keys.n)
		}
		for i, want := range c.keys {
			if string(keys.at(i)) != want {
				t.Fatal(c.args, i)
			}
		}
	}
}

func TestTrafficMultiAccountingAndReset(t *testing.T) {
	d := NewRouter(newProxyConfig())
	defer d.Close()
	captureTraffic(d, 1)
	key := "not-for-display\x00\xff"
	r := &Request{OpStr: "MGET", Multi: redisMultiBulk("MGET", key, "other", key), Database: 3, ACLIdentity: &SessionACLIdentity{Username: "shop", Password: []byte("bad-secret")}}
	d.startTraffic(r)
	r.traffic.hit(2)
	resp := redis.NewArray([]*redis.Resp{redis.NewBulkBytes([]byte("one")), redis.NewBulkBytes(nil), redis.NewBulkBytes([]byte("one"))})
	r.traffic.finish(r, resp.Type, resp, nil)
	v := d.trafficSnapshot(time.Now(), 60)
	if v.Totals.Requests != 1 || v.Totals.Reads != 3 || v.Totals.Sampled != 3 || v.Totals.NilReads != 1 || v.Totals.Hits != 1 ||
		v.Totals.Input+v.Totals.UnassignedInput != uint64(r.inputSize()) || v.Totals.Output+v.Totals.UnassignedOutput != uint64(mirrorRespSize(resp)) {
		t.Fatalf("totals %+v", v.Totals)
	}
	if len(v.Keys) != 2 || v.Keys[0].Reads != 2 || v.Keys[0].DB != 3 || v.Keys[0].Hits != 1 || v.Keys[0].Owner.User != "shop" {
		t.Fatalf("%+v", v.Keys)
	}
	if len(v.Slots) != 2 || v.Slots[0].Latency.Samples+v.Slots[1].Latency.Samples != 3 || len(v.Clients) != 1 || v.Clients[0].Requests != 1 {
		t.Fatal("coverage")
	}
	payload, err := json.Marshal(v)
	if err != nil || bytes.Contains(payload, []byte("not-for-display")) || bytes.Contains(payload, []byte("bad-secret")) || bytes.Contains(payload, []byte(strings.Repeat("1f", 16))) {
		t.Fatal("key or credential leak", err)
	}
	if v := d.trafficSnapshot(time.Now().Add(61*time.Second), 60); len(v.Slots) != 0 || v.Totals.Requests != 0 {
		t.Fatal("stale")
	}
	d.startTraffic(r)
	captureTraffic(d, 1)
	r.traffic.finish(r, resp.Type, resp, nil)
	if v := d.trafficSnapshot(time.Now(), 60); v.Totals.Requests != 0 {
		t.Fatal("old run")
	}
	d.configureTraffic(TrafficCapture{}, time.Now())
	if d.traffic.active.Load() != nil {
		t.Fatal("clear")
	}
}

func TestTrafficRawLifetimeAndDB(t *testing.T) {
	d := NewRouter(newProxyConfig())
	defer d.Close()
	captureTraffic(d, 1)
	for _, db := range []int32{0, 1} {
		r := &Request{Database: db, OpStr: "GET", rawRequest: true, RawKey: []byte("sample")}
		r.RawReq.Store(redis.NewRawBuffer(rawRespCommand("GET", "sample")))
		d.startTraffic(r)
		r.releaseRawReq()
		clear(r.RawKey)
		r.traffic.finish(r, redis.TypeBulkBytes, nil, []byte("$-1\r\n"))
	}
	v := d.trafficSnapshot(time.Now(), 60)
	if len(v.Keys) != 2 || v.Keys[0].ID != v.Keys[1].ID || v.Keys[0].DB == v.Keys[1].DB || v.Keys[0].Slot != int(Hash([]byte("sample"))%MaxSlotNum) || v.Totals.NilReads != 2 {
		t.Fatal(v.Keys, v.Totals)
	}
}

func TestTrafficRESP3NullReads(t *testing.T) {
	d := NewRouter(newProxyConfig())
	defer d.Close()
	captureTraffic(d, 1)
	for _, tc := range []struct {
		args []string
		wire string
	}{
		{[]string{"GET", "missing"}, "_\r\n"},
		{[]string{"MGET", "missing", "empty", "text"}, "*3\r\n_\r\n$0\r\n\r\n$1\r\nx\r\n"},
		{[]string{"GET", "error"}, "-ERR read failed\r\n"},
	} {
		r := &Request{OpStr: tc.args[0], Multi: redisMultiBulk(tc.args...), resp3: true}
		d.startTraffic(r)
		budget := 4096
		resp, err := redis.NewDecoder(strings.NewReader(tc.wire)).DecodeRESP3(&budget)
		if err != nil {
			t.Fatal(err)
		}
		r.traffic.finish(r, resp.Type, resp, []byte(tc.wire))
	}
	v := d.trafficSnapshot(time.Now(), 60)
	if v.Totals.Requests != 3 || v.Totals.Reads != 5 || v.Totals.NilReads != 2 || v.Totals.StringReads != 2 || v.Totals.Errors != 1 {
		t.Fatalf("RESP3 空值、空字符串和错误应分别计数 %+v", v.Totals)
	}
	if len(v.Keys) != 4 || v.Keys[0].NilReads != 2 || v.Keys[0].Output != 6 {
		t.Fatal(v.Keys)
	}
}

func TestTrafficRankLargeRepliesRotation(t *testing.T) {
	d := NewRouter(newProxyConfig())
	defer d.Close()
	captureTraffic(d, 1)
	normal := redis.NewBulkBytes([]byte("small"))
	large := redis.NewBulkBytes(make([]byte, 1<<20))
	add := func(key string, resp *redis.Resp) {
		r := &Request{OpStr: "GET", Multi: redisMultiBulk("GET", key)}
		d.startTraffic(r)
		r.traffic.finish(r, resp.Type, resp, nil)
	}
	for range 500 {
		add("{group}old", normal)
	}
	add("{group}big", large)
	for i := range 1000 {
		add(fmt.Sprintf("{group}%d", i), normal)
	}
	for range 700 {
		add("{group}new", normal)
	}
	v := d.trafficSnapshot(time.Now(), 60)
	if len(v.Slots) != 1 || v.Totals.Visits() != 2201 || v.Totals.Replacements == 0 || len(v.Keys) > trafficTopPerShard*2*2 || v.Keys[0].Visits() != 700 {
		t.Fatal(v.Totals, len(v.Keys))
	}
	var largeCount uint64
	for _, key := range v.Keys {
		if key.MaxReply > 1<<20 {
			largeCount += key.Visits()
		}
	}
	if largeCount != 1 {
		t.Fatal("lost or duplicated large reply", largeCount)
	}
	// 空窗口不能继承上个窗口的候选。
	if len(d.trafficSnapshot(time.Now().Add(11*time.Second), 10).Keys) > 0 {
		t.Fatal("stale keys")
	}
}

func TestTrafficConcurrentCapture(t *testing.T) {
	d := NewRouter(newProxyConfig())
	defer d.Close()
	var wg sync.WaitGroup
	captureTraffic(d, 1)
	for i := range 8 {
		wg.Go(func() {
			for n := range 200 {
				r := &Request{OpStr: "GET", Multi: redisMultiBulk("GET", fmt.Sprint(i))}
				d.startTraffic(r)
				r.traffic.finish(r, redis.TypeBulkBytes, redis.NewBulkBytes(nil), nil)
				if n%32 == 0 {
					d.trafficSnapshot(time.Now(), 60)
				}
				if i == 0 && n%50 == 0 {
					captureTraffic(d, 1)
				}
			}
		})
	}
	wg.Wait()
	if v := d.trafficSnapshot(time.Now(), 60); v.Totals.Requests != v.Totals.NilReads {
		t.Fatal(v.Totals)
	}
}

func BenchmarkTrafficCapture(b *testing.B) {
	for _, n := range []int{0, 100, 1} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			d := NewRouter(newProxyConfig())
			defer d.Close()
			if n > 0 {
				captureTraffic(d, n)
			}
			resp := redis.NewBulkBytes([]byte("v"))
			r := &Request{OpStr: "GET", Multi: redisMultiBulk("GET", "sample")}
			b.ReportAllocs()
			for b.Loop() {
				d.startTraffic(r)
				r.traffic.finish(r, resp.Type, resp, nil)
				r.traffic = nil
			}
		})
	}
}
