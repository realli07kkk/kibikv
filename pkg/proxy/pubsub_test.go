package proxy

import (
	"net"
	"strings"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
)

func TestPubSubDefaultAndACL(t *testing.T) {
	srv := redistest.NewServer(t, func(a []string) *redis.Resp {
		if a[0] == "ACL" {
			return redistest.Bulk("channel denied")
		}
		return redistest.OK()
	})
	d := newTestRouterWith(t, srv.Addr(), nil)
	s := &Session{config: d.config}
	for _, name := range []string{"PUBLISH", "SPUBLISH", "SUBSCRIBE", "UNSUBSCRIBE", "PSUBSCRIBE", "PUNSUBSCRIBE", "SSUBSCRIBE", "SUNSUBSCRIBE"} {
		r := &Request{Multi: queryArgs(name, "private", "body")}
		if err := s.handleRequest(r, d); err == nil || !strings.Contains(err.Error(), "not allowed") {
			t.Fatal(name, err)
		}
		if r.keysForPolicy().n != 0 || opTable[name].Flag&FlagMirrorDeny == 0 || srv.CountCommand(name) != 0 {
			t.Fatal(name)
		}
	}
	if v := streamCall(t, s, d, "PUBSUB", "NUMPAT"); !v.IsString() || srv.CountCommand("PUBSUB") != 1 {
		t.Fatal("legacy query changed", v)
	}
	d2 := newTestRouterWith(t, srv.Addr(), func(c *Config) { c.PubSubEnabled = true; c.CodisACLEnabled = true })
	if e := d2.SetACL(aclTestACL(1, true, "app_ro", "secret")); e != nil {
		t.Fatal(e)
	}
	s = &Session{config: d2.config}
	streamRespErrorContains(t, streamCall(t, s, d2, "SUBSCRIBE", "secret"), "NOAUTH")
	s.setACLIdentity(aclTestIdentity(1))
	streamRespErrorContains(t, streamCall(t, s, d2, "SUBSCRIBE", "secret"), "NOPERM")
	if srv.CountCommand("SUBSCRIBE") != 0 || srv.CountCommand("ACL") != 1 || d2.dedicated.active.Load() != 0 {
		t.Fatal(srv.Commands())
	}
}

func TestPubSubFeedBudgets(t *testing.T) {
	q := NewRequestChan()
	f := &pushFeed{tasks: q}
	f.pause()
	for i := range maxPushCount {
		if !f.enqueue([]byte{byte(i)}) {
			t.Fatal(i)
		}
	}
	if !q.IsEmpty() || f.enqueue([]byte("overflow")) {
		t.Fatal("pause or count limit lost")
	}
	f.resume()
	for i := range maxPushCount {
		r, ok := q.popOne()
		if !ok || !r.push.unsolicited || int(r.push.data[0]) != i {
			t.Fatal(i)
		}
		f.sent(len(r.push.data))
		releaseRequest(r)
	}
	f.pause()
	if !f.enqueue(make([]byte, maxPushBytes)) || f.enqueue([]byte("overflow")) {
		t.Fatal("byte limit")
	}
	f.discardPending()
	f.close()
	if f.bytes != 0 || f.count != 0 || f.enqueue([]byte("after close")) {
		t.Fatal("leaked pushes")
	}
}

func TestPubSubReactorOrder(t *testing.T) {
	listener, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	defer listener.Close()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				dec, enc := redis.NewDecoder(conn), redis.NewEncoder(conn)
				for {
					a, err := dec.DecodeMultiBulk()
					if err != nil {
						return
					}
					switch string(a[0].Value) {
					case "SUBSCRIBE":
						enc.Encode(arrayReply(bulkReply("subscribe"), a[1], intReply(1)), true)
						enc.Encode(arrayReply(bulkReply("message"), a[1], bulkReply("early")), true)
						enc.Encode(arrayReply(bulkReply("subscribe"), a[2], intReply(2)), true)
					case "UNSUBSCRIBE":
						for i, name := range a[1:] {
							enc.Encode(arrayReply(bulkReply("unsubscribe"), name, intReply(int64(1-i))), true)
						}
					default:
						enc.Encode(RespOK, true)
					}
				}
			}()
		}
	}()
	d := newReactorTestRouter(t, listener.Addr().String(), func(c *Config) { c.PubSubEnabled = true; c.ProxyRawPassthrough = true })
	_, addr := startReactorEngine(t, d, reactorOptions{})
	c := dialReactorTest(t, addr)
	c.c.SetReadDeadline(time.Now().Add(4 * time.Second))
	c.send("SUBSCRIBE", "alpha", "beta")
	for i, kind := range []string{"subscribe", "subscribe", "message"} {
		v := c.reply()
		if len(v.Array) != 3 || string(v.Array[0].Value) != kind {
			t.Fatalf("reply %d %v", i, v)
		}
	}
	c.send("SET", "beta", "v")
	streamRespErrorContains(t, c.reply(), "subscribed mode")
	c.send("PING")
	if v := c.reply(); len(v.Array) != 2 || string(v.Array[0].Value) != "pong" || v.Array[1].Value == nil {
		t.Fatal(v)
	}
	c.send("UNSUBSCRIBE")
	for i := range 2 {
		v := c.reply()
		if len(v.Array) != 3 || string(v.Array[0].Value) != "unsubscribe" || string(v.Array[1].Value) != []string{"alpha", "beta"}[i] {
			t.Fatal(v)
		}
	}
	c.send("GET", "beta")
	if c.replyValue() != "OK" || d.dedicated.active.Load() != 0 {
		t.Fatal("shared mode not restored")
	}
}

func TestPubSubSlowConsumerDisconnect(t *testing.T) {
	cfg := newProxyConfig()
	d := NewRouter(cfg)
	defer d.Close()
	frontend, client := net.Pipe()
	defer client.Close()
	s := &Session{owner: d, Id: 99, config: cfg, Conn: &redis.Conn{Sock: frontend}, feed: &pushFeed{tasks: NewRequestChan()}}
	dc, e := d.reserveDedicated(&Request{SessionID: 99}, "node", dedicatedAllSlots, d.topoVersion.Load(), dedicatedPubSub)
	if e != nil {
		t.Fatal(e)
	}
	backend, publisher := net.Pipe()
	defer publisher.Close()
	publisher.SetWriteDeadline(time.Now().Add(3 * time.Second))
	dc.wire = &queryWire{conn: backend, dec: redis.NewDecoder(backend)}
	link := &subscriptionLink{dedicatedConn: dc, finished: make(chan struct{})}
	go link.read(s)
	enc := redis.NewEncoder(publisher)
	for range maxPushCount + 1 {
		if e := enc.Encode(arrayReply(bulkReply("message"), bulkReply("c"), bulkReply("m")), true); e != nil {
			t.Fatal(e)
		}
	}
	select {
	case <-link.finished:
	case <-time.After(2 * time.Second):
		t.Fatal("slow consumer not evicted")
	}
	if !s.broken.IsTrue() || d.dedicated.active.Load() != 0 || s.feed.tasks.Buffered() != maxPushCount {
		t.Fatal("push backlog leak")
	}
}
