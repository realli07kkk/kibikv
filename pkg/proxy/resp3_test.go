package proxy

import (
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
)

func TestRESP3HelloIdentity(t *testing.T) {
	var deny atomic.Bool
	srv := redistest.NewServer(t, func(a []string) *redis.Resp {
		if a[0] == "ACL" && deny.Load() {
			return redistest.Bulk("not allowed")
		}
		return redistest.OK()
	})
	d := newTestRouterWith(t, srv.Addr(), func(c *Config) {
		c.CodisACLEnabled = true
		c.RESP3Enabled = true
		c.ClientExtensionsEnabled = true
		c.BackendNumberDatabases = 3
	})
	acl := aclTestACL(1, true, "user", "private-password")
	db := 2
	acl.Users[0].DB = &db
	if e := d.SetACL(acl); e != nil {
		t.Fatal(e)
	}
	s := &Session{config: d.config, Id: 35}
	auth := func(v, pass, name string) *redis.Resp {
		t.Helper()
		return streamCall(t, s, d, "HELLO", v, "SETNAME", name, "AUTH", "user", pass)
	}
	streamRespErrorContains(t, auth("3", "bad", "client"), "WRONGPASS")
	deny.Store(true)
	streamRespErrorContains(t, auth("3", "private-password", "bad"), "NOPERM")
	if s.resp3.Load() || s.getDatabase() != 0 || s.isAuthorized() || s.names().Name != "" {
		t.Fatal("partial negotiation")
	}
	deny.Store(false)
	if v := auth("3", "private-password", "good"); v.Type != redis.TypeMap || len(v.Array) < 8 || string(v.Array[1].Value) != "codis-proxy" || string(v.Array[7].Value) != "35" {
		t.Fatal(v)
	}
	if s.getDatabase() != 2 || !s.isACLAuthorized(d) || !s.resp3.Load() {
		t.Fatal("DB binding")
	}
	user := s.getACLIdentity()
	policy, err := compileCommandPolicy([]byte(`[{"id":"deny","mode":"enforce","action":"deny","commands":["CLIENT|SETNAME"]}]`))
	if err != nil {
		t.Fatal(err)
	}
	policy.install(d, "")
	streamRespErrorContains(t, auth("2", "private-password", "bad"), commandDenied)
	streamRespErrorContains(t, auth("2", "not-password", "bad"), "WRONGPASS")
	if user != s.getACLIdentity() || s.getDatabase() != 2 || s.names().Name != "good" || !s.resp3.Load() {
		t.Fatal("failed change leaked")
	}
	for _, a := range srv.Commands() {
		if slices.Contains(a, "private-password") || a[0] == "HELLO" {
			t.Fatal("credential forwarded in preflight")
		}
	}
	if !commandExists(srv.Commands(), []string{"ACL", "DRYRUN", "user", "HELLO", "3"}) || !commandExists(srv.Commands(), []string{"ACL", "DRYRUN", "user", "CLIENT", "SETNAME", "good"}) {
		t.Fatal("missing ACL preflight")
	}
}

func TestRESP3Reactor(t *testing.T) {
	srv := newReactorGateServer(t)
	srv.set(func(a []string) *redis.Resp {
		switch a[0] {
		case "HELLO":
			return &redis.Resp{Type: redis.TypeMap, Array: []*redis.Resp{bulkReply("proto"), intReply(3)}}
		case "HGETALL":
			return &redis.Resp{Type: redis.TypeMap, Array: []*redis.Resp{bulkReply("a"), bulkReply("v")}}
		case "GET":
			return bulkReply("shared")
		}
		return RespOK
	}, nil)
	d := newReactorTestRouter(t, srv.Addr(), func(c *Config) { c.ProxyRawPassthrough = true; c.RESP3Enabled = true; c.BackendPrimaryParallel = 1 })
	_, addr := startReactorEngine(t, d, reactorOptions{})
	c := dialReactorTest(t, addr)
	c.c.SetReadDeadline(time.Now().Add(4 * time.Second))
	c.send("GET", "k")
	c.send("HELLO", "3")
	c.send("HGETALL", "k")
	c.send("HELLO", "2")
	c.send("GET", "k")
	if c.replyValue() != "shared" {
		t.Fatal("RESP2")
	}
	for _, key := range []string{"server", "a"} {
		limit := 4096
		v, e := c.dec.DecodeRESP3(&limit)
		if e != nil || v.Type != redis.TypeMap || string(v.Array[0].Value) != key {
			t.Fatal(v, e)
		}
	}
	if !c.reply().IsArray() || c.replyValue() != "shared" {
		t.Fatal("switch back failed")
	}
	if !commandExists(srv.commands(), []string{"HELLO", "3"}) || commandExists(srv.commands(), []string{"HELLO", "2"}) {
		t.Fatal(srv.commands())
	}
}

func TestRESP3PipelineBeforeGlobalQuery(t *testing.T) {
	for _, op := range []string{"DBSIZE", "RANDOMKEY"} {
		t.Run(op, func(t *testing.T) {
			gate, early := make(chan struct{}), make(chan struct{}, 1)
			release := sync.OnceFunc(func() { close(gate) })
			defer release()
			var written atomic.Bool
			srv := newReactorGateServer(t)
			srv.set(func(a []string) *redis.Resp {
				switch a[0] {
				case "HELLO":
					return &redis.Resp{Type: redis.TypeMap, Array: []*redis.Resp{bulkReply("proto"), intReply(3)}}
				case "SET":
					<-gate
					written.Store(true)
				case "SLOTSINFO":
					if !written.Load() {
						early <- struct{}{}
						return arrayReply(slotSize("0", "0"))
					}
					return arrayReply(slotSize("0", "1"))
				case "RANDOMKEY":
					return bulkReply("k")
				}
				return RespOK
			}, nil)
			d := newTestRouterWith(t, srv.Addr(), func(c *Config) {
				c.RESP3Enabled, c.GlobalDBSizeEnabled, c.GlobalRandomKeyEnabled = true, true, true
				c.BackendPrimaryParallel = 1
			})
			w := newWireSession(t, d, nil)
			w.send(rawRespCommand("HELLO", "3"))
			budget := 4096
			if v, err := w.dec.DecodeRESP3(&budget); err != nil || v.Type != redis.TypeMap {
				t.Fatal(v, err)
			}
			w.send(append(rawRespCommand("SET", "k", "v"), rawRespCommand(op)...))
			waitUntil(t, func() bool { return w.session.Ops.Load() == 3 })
			select {
			case <-early:
				t.Error("内部 RESP2 查询超越了 RESP3 写入")
			case <-time.After(75 * time.Millisecond):
			}
			release()
			if v, err := w.dec.DecodeRESP3(&budget); err != nil || string(v.Value) != "OK" {
				t.Fatal(v, err)
			}
			want := map[string]string{"DBSIZE": "1", "RANDOMKEY": "k"}[op]
			if v, err := w.dec.DecodeRESP3(&budget); err != nil || string(v.Value) != want {
				t.Fatalf("%s 返回 %v, %v", op, v, err)
			}
		})
	}
}

func TestRESP3PoolLifecycle(t *testing.T) {
	srv := newReactorGateServer(t)
	srv.set(func(a []string) *redis.Resp {
		return &redis.Resp{Type: redis.TypeMap, Array: []*redis.Resp{bulkReply("proto"), intReply(3)}}
	}, nil)
	bc := NewBackendConn(srv.Addr(), 0, newProxyConfig())
	defer bc.Close()
	if bc.twin.Load() != nil {
		t.Fatal("eager RESP3 dial")
	}
	var wg sync.WaitGroup
	for range 24 {
		wg.Go(func() {
			twin := bc.protocol3()
			if twin == nil || twin != bc.twin.Load() || !twin.resp3 {
				t.Error("duplicate protocol connection")
			}
		})
	}
	wg.Wait()
	waitUntil(t, func() bool { return bc.twin.Load().IsConnected() })
	bc.Close()
	if !bc.twin.Load().isClosed() {
		t.Fatal("orphaned connection")
	}
	for _, input := range []string{">1\r\n+ping\r\n", "|0\r\n>1\r\n+ping\r\n"} {
		limit := 1024
		if _, err := decodeRESP3Reply(redis.NewDecoder(strings.NewReader(input)), &limit); err == nil {
			t.Fatal("unexpected asynchronous message accepted")
		}
	}
}
