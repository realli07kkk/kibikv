package proxy

import (
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
)

func TestParameterValidation(t *testing.T) {
	for _, bad := range []string{
		`[{"component":"proxy","id":"x","values":{"proxy_max_clients":0}}]`,
		`[{"component":"dashboard","id":"x","values":{"proxy_max_clients":3}}]`,
		`[{"component":"valkey","id":"x","values":{"maxmemory":10}}]`,
		`[{"component":"proxy","id":"x","values":{"session_auth":1}}]`,
		`[{"component":"proxy","id":"x","values":{"proxy_raw_passthrough":2}}]`,
		`[{"component":"proxy","id":"x","targets":["p"],"template":true,"values":{"proxy_max_clients":6}}]`,
		`[{"component":"proxy","id":"x","values":{"proxy_max_clients":6}},{"component":"proxy","id":"y","targets":["p"],"values":{"proxy_max_clients":3}}]`,
		`[{"component":"proxy","id":"x","values":{"proxy_max_clients":5,"proxy_max_clients":3}}]`,
	} {
		if err := ValidatePolicy(ParameterPolicy, []byte(bad)); err == nil {
			t.Fatal("accepted", bad)
		}
	}
}

func TestParameterEnginesAndRollback(t *testing.T) {
	for _, reactor := range []bool{false, true} {
		t.Run(fmt.Sprint(reactor), func(t *testing.T) {
			d, addr := policyTestRouter(t, reactor, true, hotKeyWireServer(t).Addr())
			const spec = `[{"component":"proxy","id":"small","targets":["selected"],"values":{"session_max_pipeline":14,"session_recv_timeout":4500,"session_send_timeout":4100,"proxy_raw_passthrough":0}}]`
			lookup := func(c *reactorTestConn) *Session {
				t.Helper()
				c.send("SELECT", "0")
				if got := c.replyValue(); got != "OK" {
					t.Fatal(got)
				}
				for _, s := range d.sessions.registry.snapshot() {
					if s.owner == d && s.Conn.RemoteAddr() == c.remoteAddr() {
						return s
					}
				}
				t.Fatal("session missing")
				return nil
			}
			older := lookup(dialReactorTest(t, addr))
			policy := models.Policy{Kind: ParameterPolicy, Revision: 1, Rules: json.RawMessage(spec)}
			if e := d.applyPolicy("selected", policy); e != nil {
				t.Fatal(e)
			}
			recent := lookup(dialReactorTest(t, addr))
			if !older.useRaw() || recent.useRaw() || recent.pipelineLimit() != 14 || recent.params.recv != 4500*time.Millisecond || recent.params.send != 4100*time.Millisecond {
				t.Fatal("wrong profile")
			}
			if !reactor && (recent.Conn.ReaderTimeout != 4500*time.Millisecond || recent.Conn.WriterTimeout != 4100*time.Millisecond) {
				t.Fatal("wrong socket deadlines")
			}
			if older.pipelineLimit() != d.config.SessionMaxPipeline {
				t.Fatal("mutated existing")
			}
			policy.Revision = 2
			policy.Rules = json.RawMessage("[]")
			if e := d.applyPolicy("selected", policy); e != nil {
				t.Fatal(e)
			}
			if next := lookup(dialReactorTest(t, addr)); !next.useRaw() || next.params != nil || recent.useRaw() {
				t.Fatal("rollback affected established sessions")
			}
		})
	}
}
func TestParameterSnapshotsConcurrent(t *testing.T) {
	d := NewRouter(newProxyConfig())
	defer d.Close()
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := range 75 {
			rules := fmt.Sprintf(`[{"component":"proxy","id":"x","values":{"proxy_max_clients":%d,"session_max_pipeline":%d}}]`, i+1, i+1)
			if e := d.applyPolicy("p", models.Policy{Kind: ParameterPolicy, Revision: int64(i + 1), Rules: json.RawMessage(rules)}); e != nil {
				t.Error(e)
				return
			}
		}
	})
	for range 500 {
		v := d.policyStatus(ParameterPolicy)
		if v.Revision > 0 && (v.Parameters.Current["proxy_max_clients"] != fmt.Sprint(v.Revision) || v.Parameters.Current["session_max_pipeline"] != fmt.Sprint(v.Revision)) {
			t.Fatal("torn read")
		}
	}
	wg.Wait()
}
