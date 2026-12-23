package topom

import (
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
)

func TestAutoCacheClusterLease(t *testing.T) {
	s := openTopom(t)
	defer s.Close()
	cfg := func(c *proxy.Config) {
		c.HotKeyCacheBroadcastEnabled = true
		c.HotKeyCacheBroadcastTimeout.Set(time.Second)
	}
	const key = "products:one"
	var updated atomic.Bool
	var reads atomic.Int64
	server := redistest.NewServer(t, func(args []string) *redistest.Resp {
		switch strings.ToUpper(args[0]) {
		case "GET":
			reads.Add(1)
			if updated.Load() {
				return redistest.Bulk("new")
			}
			return redistest.Bulk("original")
		case "SET":
			updated.Store(true)
		}
		return redistest.OK()
	})
	a, c := openConfiguredProxy(t, cfg)
	defer c.Shutdown()
	b, d := openConfiguredProxy(t, cfg)
	defer d.Shutdown()
	contextCreateProxy(t, s, a)
	contextCreateProxy(t, s, b)
	for _, p := range []*proxy.ApiClient{c, d} {
		if e := p.FillSlots(&models.Slot{Id: int(proxy.Hash([]byte(key)) % models.MaxSlotNum), BackendAddr: server.Addr(), BackendAddrGroupId: 1, ForwardMethod: models.ForwardSync}); e != nil {
			t.Fatal(e)
		}
		if e := p.StartWithDashboard(s.model.AdminAddr); e != nil {
			t.Fatal(e)
		}
	}
	rev := int64(0)
	rules := json.RawMessage(fmt.Sprintf(`[{"id":"hot","mode":"enforce","prefix":"products:","db":0,"ttl_ms":5000,"window_seconds":5,"min_reads":50,"max_writes":1,"max_value_bytes":256,"max_keys":16,"accept_stale":true,"targets":[%q]}]`, a.Token))
	v, e := s.policyView(proxy.AutoCachePolicy, &PolicyUpdate{Expected: &rev, Rules: rules})
	if e != nil || len(v.Proxies) != 2 || v.Proxies[0].Status != "ready" {
		t.Fatal(v, e)
	}
	if e := c.AutoCacheLease(proxy.AutoCacheLease{PolicyVersion: proxy.PolicyVersion{Revision: 1, Digest: v.Digest()}, Start: "previous-process", Until: time.Now().Add(time.Second).UnixMilli()}); e == nil {
		t.Fatal("lease for another process")
	}
	status := func(state string) {
		t.Helper()
		for until := time.Now().Add(3 * time.Second); ; {
			st, e := c.Policy(proxy.AutoCachePolicy, nil)
			if e != nil || len(st.Counters) != 1 || st.Counters[0].Automatic == nil {
				t.Fatal(st, e)
			}
			if st.Counters[0].Automatic.State == state {
				return
			}
			if time.Now().After(until) {
				t.Fatalf("want %s, got %+v, stats %#v", state, st.Counters[0].Automatic, s.readStatsView().proxies)
			}
			time.Sleep(25 * time.Millisecond)
		}
	}
	sample := func() {
		f, e := s.RefreshProxyStats(time.Second)
		if e != nil {
			t.Fatal(e)
		}
		f.Wait()
		s.renewAutoCache()
	}
	s.renewAutoCache()
	status("waiting")
	sample()
	status("active")
	client := func(addr string) *redis.Conn {
		n, e := net.DialTimeout("tcp", addr, time.Second)
		if e != nil {
			t.Fatal(e)
		}
		conn := redis.NewConn(n, 4096, 4096)
		conn.ReaderTimeout = time.Second
		conn.WriterTimeout = time.Second
		t.Cleanup(func() { conn.Close() })
		return conn
	}
	// 仅填充目标键所在的 slot，直接发送 RESP，避免测试客户端先向随机 slot 发 PING。
	reader, writer := client(a.ProxyAddr), client(b.ProxyAddr)
	call := func(conn *redis.Conn, want string, args ...string) {
		t.Helper()
		multi := make([]*redis.Resp, len(args))
		for i, x := range args {
			multi[i] = redis.NewBulkBytes([]byte(x))
		}
		if e := conn.EncodeMultiBulk(multi, true); e != nil {
			t.Fatal(e)
		}
		out, e := conn.Decode()
		if e != nil || out.IsError() || string(out.Value) != want {
			t.Fatal(out, e)
		}
	}
	get := func(want string) { t.Helper(); call(reader, want, "GET", key) }
	for range 51 {
		get("original")
	}
	for end := time.Now().Add(7 * time.Second); ; {
		st, e := c.Policy(proxy.AutoCachePolicy, nil)
		if e != nil {
			t.Fatal(e)
		}
		if st.Counters[0].Automatic.Eligible == 1 {
			break
		}
		if time.Now().After(end) {
			t.Fatal("no automatic admission", st.Counters[0])
		}
		time.Sleep(50 * time.Millisecond)
	}
	get("original")
	n := reads.Load()
	get("original")
	if reads.Load() != n {
		t.Fatal("second read reached backend")
	}
	call(writer, "OK", "SET", key, "new")
	for end := time.Now().Add(2 * time.Second); ; {
		st, e := c.StatsSimple()
		if e != nil {
			t.Fatal(e)
		}
		if st.HotKeyCache != nil && st.HotKeyCache.RemoteInvalidations > 0 {
			break
		}
		if time.Now().After(end) {
			t.Fatal("no invalidation from non-canary peer")
		}
		time.Sleep(10 * time.Millisecond)
	}
	get("new")
	if e := d.Shutdown(); e != nil {
		t.Fatal(e)
	}
	sample()
	status("waiting")
	rev = 1
	if v, e := s.policyView(proxy.AutoCachePolicy, &PolicyUpdate{Expected: &rev, Rollback: new(int64)}); e != nil || v.Revision != 2 {
		t.Fatal(v, e)
	}
	st, e := c.Policy(proxy.AutoCachePolicy, nil)
	if e != nil || len(st.Counters) != 0 {
		t.Fatal(st, e)
	}
}
