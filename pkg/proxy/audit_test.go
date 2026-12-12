package proxy

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/audit"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

func TestAuditEngines(t *testing.T) {
	for _, engine := range []string{EngineLegacy, EngineReactor} {
		for _, raw := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s-%t", engine, raw), func(t *testing.T) {
				cfg := newProxyConfig()
				cfg.AuditEnabled = true
				cfg.AuditDirectory = t.TempDir()
				cfg.AuditWritePrefix = "private"
				cfg.ProxyEngine = engine
				cfg.ProxyRawPassthrough = raw
				if !cfg.AuditWrites || cfg.AuditQueue != 4096 || strings.Contains(cfg.String(), "private") {
					t.Fatal("audit config")
				}
				backend := newReactorGateServer(t)
				backend.set(func(args []string) *redis.Resp {
					if args[0] == "SET" {
						return RespOK
					}
					return redis.NewBulkBytes([]byte("private-value"))
				}, nil)
				var d *Router
				var addr string
				if engine == EngineReactor {
					d = newReactorTestRouter(t, backend.Addr(), func(c *Config) { c.ProxyRawPassthrough = raw })
					d.audit.init(cfg, "reactor")
					t.Cleanup(d.audit.close)
					_, addr = startReactorEngine(t, d, reactorOptions{})
				} else {
					s, x := openStartedProxy(t, cfg)
					defer s.Close()
					d, addr = s.router, x
				}
				key := "private-key"
				fillReactorSlot(t, d, backend.Addr(), key)
				c := dialReactorTest(t, addr)
				batch := append(rawRespCommand("GET", key), rawRespCommand("SET", key, "private-value")...)
				c.sendRaw(batch)
				for range 2 {
					if r := c.reply(); r.IsError() {
						t.Fatal(string(r.Value))
					}
				}
				if e := d.audit.configure(AuditControl{Operation: "start", Seconds: 10}, time.Now()); e != nil {
					t.Fatal(e)
				}
				c.sendRaw(batch)
				for range 2 {
					if r := c.reply(); r.IsError() {
						t.Fatal(string(r.Value))
					}
				}
				l := d.audit.log
				for end := time.Now().Add(time.Second); l.Status().Written < 3 && time.Now().Before(end); {
					time.Sleep(time.Millisecond)
				}
				q, _ := audit.Parse(nil)
				p := l.Query(t.Context(), q)
				if p.Incomplete || len(p.Records) != 3 {
					t.Fatal(l.Status(), p)
				}
				a, b := p.Records[0], p.Records[1]
				if a.Operation != "SET" || b.Operation != "GET" || a.IP != "127.0.0.1" || a.KeyID == "" || a.KeyID != b.KeyID || a.ClientID != b.ClientID || a.Slot < 0 || b.Write || !a.Write {
					t.Fatal(a, b)
				}
				data, _ := json.Marshal(p)
				if strings.Contains(string(data), "private") || d.latency.summary(time.Now()) != nil || d.audit.pending.Load() != 0 {
					t.Fatal("sensitive data or probe leak")
				}
			})
		}
	}
}
func TestAuditMultiAndTemporary(t *testing.T) {
	cfg := newProxyConfig()
	cfg.AuditEnabled = true
	cfg.AuditDirectory = t.TempDir()
	cfg.AuditWritePrefix = "secret:"
	cfg.AuditWriteUser = "alpha"
	d := NewRouter(cfg)
	defer d.Close()
	d.audit.init(cfg, "test")
	defer d.audit.close()
	s := &Session{peerIP: netip.MustParseAddr("192.0.2.1")}
	req := func(user string, args ...string) *Request {
		r := &Request{OpStr: args[0], OpFlag: opTable[args[0]].Flag, Multi: redisMultiBulk(args...), ACLIdentity: &SessionACLIdentity{Username: user, Password: []byte("private")}}
		d.allowRequest(s, r)
		return r
	}
	if r := req("other", "SET", "secret:a", "x"); r.latency != nil {
		t.Fatal("wrong user")
	}
	if r := req("alpha", "SET", "a", "secret:x"); r.latency != nil {
		t.Fatal("value as key")
	}
	if err := d.audit.configure(AuditControl{Operation: "start", Seconds: 10}, time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if r := req("alpha", "GET", "secret:a"); r.latency != nil {
		t.Fatal("expired")
	}
	r := req("alpha", "MSET", "a", "b", "secret:k", "v")
	if r.latency == nil {
		t.Fatal("expected match")
	}
	r.latency.readyResponse(r, redis.TypeError, nil, []byte("-NOPERM secret:k\r\n"))
	r.latency.trace.finish(time.Now(), false)
	d.audit.close()
	q, _ := audit.Parse(nil)
	p := d.audit.log.Query(t.Context(), q)
	if len(p.Records) != 1 || p.Records[0].KeyCount != 2 || p.Records[0].KeyID != TrafficFingerprint(d.audit.salt, []byte("secret:k")) || p.Records[0].Code != "NOPERM" {
		t.Fatal(p)
	}
}
