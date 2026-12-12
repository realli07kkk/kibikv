package topom

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

func pubsubFrame(t *testing.T, v *redis.Resp, want ...string) {
	t.Helper()
	got := make([]string, 0, len(v.Array))
	for _, item := range v.Array {
		if item.Value == nil {
			got = append(got, "(nil)")
		} else {
			got = append(got, string(item.Value))
		}
	}
	if !v.IsArray() || v.Array == nil || !slices.Equal(got, want) {
		t.Fatalf("expected %q got %q %q", want, got, v.Value)
	}
}

func TestPubSubValkey(t *testing.T) {
	p, nodes := compatibilityProxy(t, func(cfg *proxy.Config) { cfg.PubSubEnabled = true })
	c, x := dialCompatibility(t, p), dialCompatibility(t, p)
	a, b := compatibilityKeys(t)
	a += "\x00A"
	ack := func(want ...string) { t.Helper(); pubsubFrame(t, c.recv(), want...) }
	c.send("SUBSCRIBE", a, b, a)
	c.send("PSUBSCRIBE", "key:*")
	c.send("SSUBSCRIBE", b, a)
	c.send("PING", "hi")
	ack("subscribe", a, "1")
	ack("subscribe", b, "2")
	ack("subscribe", a, "2")
	ack("psubscribe", "key:*", "3")
	ack("ssubscribe", b, "1")
	ack("ssubscribe", a, "2")
	ack("pong", "hi")
	c.send("GET", "k")
	if !c.recv().IsError() {
		t.Fatal("escaped subscribed mode")
	}
	if v := string(x.do("CLIENT", "LIST", "TYPE", "pubsub").Value); !strings.Contains(v, "flags=P db=0 sub=2 psub=1 ssub=2") {
		t.Fatal(v)
	}
	if v := string(x.do("CLIENT", "LIST", "TYPE", "normal").Value); strings.Contains(v, "flags=P") {
		t.Fatal(v)
	}
	x.do("SELECT", "1")
	for _, name := range []string{a, b} {
		if v := x.do("PUBLISH", name, "m\x00"); !v.IsInt() || string(v.Value) != "2" {
			t.Fatal(v)
		}
		ack("message", name, "m\x00")
		ack("pmessage", "key:*", name, "m\x00")
		if v := x.do("SPUBLISH", name, "s"); !v.IsInt() || string(v.Value) != "1" {
			t.Fatal(v)
		}
		ack("smessage", name, "s")
	}
	for _, cmd := range []string{"NUMSUB", "SHARDNUMSUB"} {
		pubsubFrame(t, x.do("PUBSUB", cmd, b, a, "none", b), b, "1", a, "1", "none", "0", b, "1")
		pubsubFrame(t, x.do("PUBSUB", cmd))
	}
	for _, cmd := range []string{"CHANNELS", "SHARDCHANNELS"} {
		compatMembers(t, x.do("PUBSUB", cmd, "key:*"), a, b)
		pubsubFrame(t, x.do("PUBSUB", cmd, "none*"))
	}
	if v := x.do("PUBSUB", "NUMPAT"); !v.IsInt() || string(v.Value) != "1" {
		t.Fatal(v)
	}
	if v := x.do("PUBSUB", "HELP"); len(v.Array) < 5 {
		t.Fatal(v)
	}
	c.send("UNSUBSCRIBE", b, b)
	ack("unsubscribe", b, "2")
	ack("unsubscribe", b, "2")
	c.send("UNSUBSCRIBE")
	ack("unsubscribe", a, "1")
	c.send("UNSUBSCRIBE")
	ack("unsubscribe", "(nil)", "1")
	c.send("SUNSUBSCRIBE", a, b)
	ack("sunsubscribe", a, "1")
	ack("sunsubscribe", b, "0")
	if string(x.do("PUBLISH", b, "still").Value) != "1" {
		t.Fatal("lost pattern subscription")
	}
	ack("pmessage", "key:*", b, "still")
	c.send("PUNSUBSCRIBE")
	ack("punsubscribe", "key:*", "0")
	c.do("SET", "k", "yes")
	if v := string(c.do("GET", "k").Value); v != "yes" {
		t.Fatal(v)
	}
	if string(x.do("PUBLISH", b, "none").Value) != "0" {
		t.Fatal("leaked subscription")
	}
	c.send("SUBSCRIBE", a)
	ack("subscribe", a, "1")
	id := int(proxy.Hash([]byte(a)) % models.MaxSlotNum)
	if err := p.FillSlot(&models.Slot{Id: id, BackendAddr: nodes[id%2].addr, Locked: true}); err != nil {
		t.Fatal(err)
	}
	c.SetReadDeadline(time.Now().Add(2 * time.Second))
	var one [1]byte
	if _, e := c.Read(one[:]); e == nil || strings.Contains(e.Error(), "timeout") {
		t.Fatalf("subscription survived slot update: %v", e)
	}
}

func TestPubSubQuotaPreflightValkey(t *testing.T) {
	p, _ := compatibilityProxy(t, func(c *proxy.Config) { c.PubSubEnabled = true; c.DedicatedMaxPerUser = 1 })
	a, b := compatibilityKeys(t)
	c, x := dialCompatibility(t, p), dialCompatibility(t, p)
	c.send("SUBSCRIBE", a, b)
	if v := c.recv(); !v.IsError() || !strings.HasPrefix(string(v.Value), "BUSY") {
		t.Fatal(v)
	}
	if string(x.do("PUBLISH", a, "no").Value) != "0" {
		t.Fatal("partial success")
	}
	pubsubFrame(t, c.do("SUBSCRIBE", a), "subscribe", a, "1")
	c.send("PSUBSCRIBE", "*")
	if v := c.recv(); !v.IsError() || !strings.HasPrefix(string(v.Value), "BUSY") {
		t.Fatal(v)
	}
	if string(x.do("PUBLISH", a, "ok").Value) != "1" {
		t.Fatal("lost previous subscription")
	}
	pubsubFrame(t, c.recv(), "message", a, "ok")
	pubsubFrame(t, c.do("UNSUBSCRIBE"), "unsubscribe", a, "0")
	pubsubFrame(t, c.do("PUNSUBSCRIBE"), "punsubscribe", "(nil)", "0")
}
