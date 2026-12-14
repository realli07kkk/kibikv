package proxy

import (
	"strings"
	"testing"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
)

func TestReplicaBarrierContract(t *testing.T) {
	view := commandCatalog{config: NewDefaultConfig()}
	if view.visible("WAIT") || view.visible("WAITAOF") {
		t.Fatal("defaults")
	}
	view.config.WaitEnabled = true
	if !view.visible("wait") || view.visible("waitaof") {
		t.Fatal("wait not independent")
	}
	for _, cmd := range []string{"WAIT 10 0", "WAITAOF 1 2 1", "WAIT 0 1", "WAIT -3 1", "WAIT 1 18446744073709551615", "WAIT 1 2 3", "WAITAOF 2 1 1", "WAIT 2147483648 1", "WAIT 1 02"} {
		fields := strings.Fields(cmd)
		r := &Request{Multi: queryArgs(fields...), OpStr: fields[0]}
		_, ok := parseWait(r)
		if ok != (cmd == "WAIT 10 0" || cmd == "WAITAOF 1 2 1" || cmd == "WAIT 0 1") {
			t.Fatal(cmd)
		}
	}
	for _, v := range []*redis.Resp{nil, intReply(1), arrayReply(intReply(2), intReply(3)), arrayReply(intReply(1), intReply(-2)), arrayReply(intReply(0), bulkReply("5"))} {
		if _, ok := readWaitCounts(v, true); ok {
			t.Fatal(v)
		}
	}
}

func TestReactorWriteBarrier(t *testing.T) {
	be := redistest.NewServer(t, func(a []string) *redis.Resp {
		switch a[0] {
		case "WAIT":
			return intReply(2)
		case "WAITAOF":
			return arrayReply(intReply(1), intReply(1))
		}
		return redistest.OK()
	})
	d := newReactorTestRouter(t, be.Addr(), func(c *Config) { c.ProxyRawPassthrough = true; c.WaitEnabled = true; c.WaitAOFEnabled = true })
	_, addr := startReactorEngine(t, d, reactorOptions{})
	c := dialReactorTest(t, addr)
	c.send("SET", "k", "v")
	c.send("WAIT", "1", "200")
	c.send("WAITAOF", "1", "1", "200")
	if v := c.reply(); string(v.Value) != "OK" {
		t.Fatal(v)
	}
	if v := c.reply(); string(v.Value) != "2" {
		t.Fatal(v)
	}
	if v := c.reply(); len(v.Array) != 2 || string(v.Array[1].Value) != "1" {
		t.Fatal(v)
	}
}
