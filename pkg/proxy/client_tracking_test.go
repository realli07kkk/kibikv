package proxy

import (
	"testing"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

func TestClientTrackingContract(t *testing.T) {
	c := NewDefaultConfig()
	view := commandCatalog{config: c}
	commands := []string{"client|tracking", "client|TRACKINGINFO", "client|CACHING", "client|getredir"}
	for _, cmd := range commands {
		if view.visible(cmd) {
			t.Fatal(cmd)
		}
	}
	c.ClientTrackingBcastEnabled = true
	if c.Validate() == nil {
		t.Fatal("BCAST without tracking")
	}
	c.ClientTrackingEnabled = true
	if c.Validate() == nil {
		t.Fatal("tracking without RESP3")
	}
	c.RESP3Enabled = true
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range commands {
		if !view.visible(cmd) {
			t.Fatal(cmd)
		}
	}
	d := &Router{config: c}
	for _, options := range [][]string{{"optin", "optout"}, {"bcast", "optin"}, {"prefix", "foo"}, {"bcast", "prefix"}, {"bcast", "prefix", string(make([]byte, 4097))}, {"redirect", "2"}, {"on"}} {
		if _, err := parseTracking(d, &Request{}, queryArgs(options...)); err == nil {
			t.Fatal(options)
		}
	}
	if _, err := parseTracking(d, &Request{ACLIdentity: &SessionACLIdentity{}}, queryArgs("BCAST")); err == nil {
		t.Fatal("ACL names visible to another user")
	}
	for _, op := range []string{"WAIT", "WAITAOF", "RESET"} {
		r := Request{OpStr: op, Multi: queryArgs(op, "1", "100")}
		if r.keysForPolicy().n != 0 {
			t.Fatal(op)
		}
	}
}

func TestClientTrackingFrames(t *testing.T) {
	for _, v := range []*redis.Resp{nil, RespOK, arrayReply(bulkReply("invalidate"), arrayReply(bulkReply("a"))), {Type: redis.TypePush, Array: queryArgs("message", "123")}, {Type: redis.TypePush, Array: []*redis.Resp{bulkReply("invalidate"), arrayReply(intReply(1))}}} {
		if validInvalidation(v) {
			t.Fatal(v)
		}
	}
}
