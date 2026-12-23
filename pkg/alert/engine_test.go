package alert

import (
	"bufio"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/monitor"
)

func engine(t *testing.T, channels ...Channel) *Engine {
	t.Helper()
	e, err := Open(t.TempDir(), "test", 10*time.Second, channels)
	if err != nil {
		t.Fatal(err)
	}
	return e
}
func apply(t *testing.T, e *Engine, c Change) {
	t.Helper()
	rev := e.View().Revision
	c.Expected = &rev
	if err := e.Apply(c, 100); err != nil {
		t.Fatal(err)
	}
}
func sample(e *Engine, at int64, v ...float64) {
	f := monitor.NewFrame(at)
	if len(v) > 0 {
		f.Set("proxy/p", "online", v[0])
	}
	if len(v) > 1 {
		f.Set("cluster/total", "error_percent", v[1])
	}
	e.Observe(f)
}
func TestAlertLifecycle(t *testing.T) {
	e := engine(t)
	r := templates()[1]
	r.For = 10
	r.Repeat = 60
	apply(t, e, Change{Op: "save", Rule: &r})
	sample(e, 100, 0)
	sample(e, 110)
	sample(e, 120, 0)
	key := r.ID + "/proxy/p"
	if a := e.View().Active[key]; a.Since != 120 || a.Fired != 0 {
		t.Fatal(a)
	}
	sample(e, 130, 0)
	sample(e, 140)
	a := e.View().Active[key]
	if a.Fired != 130 || !a.Missing || a.Notified != 130 {
		t.Fatal(a)
	}
	sample(e, 190, 0)
	if e.View().History[0].Action != "repeat" {
		t.Fatal(e.View())
	}
	apply(t, e, Change{Op: "ack", IncidentID: a.ID})
	sample(e, 260, 0)
	if e.View().History[0].Action != "ack" {
		t.Fatal("ack repeat")
	}
	sample(e, 270, 1)
	if v := e.View(); len(v.Active) != 0 || v.History[0].Action != "resolved" || v.History[0].Ack == 0 {
		t.Fatal(v)
	}
	sample(e, 280, 0)
	sample(e, 400, 0)
	if e.View().Active[key].Fired != 0 {
		t.Fatal("gap counted")
	}
}
func TestAlertInhibitionSilenceEvents(t *testing.T) {
	e := engine(t)
	root := templates()[4]
	root.For = 0
	r := templates()[1]
	r.For = 0
	r.InhibitBy = root.ID
	for _, x := range []Rule{root, r, templates()[7]} {
		apply(t, e, Change{Op: "save", Rule: &x})
	}
	sample(e, 100, 0, 2)
	key := r.ID + "/proxy/p"
	if e.View().Active[key].Suppressed != "inhibited" {
		t.Fatal(e.View())
	}
	apply(t, e, Change{Op: "silence", ID: r.ID, Until: 130})
	sample(e, 110, 0, 0)
	if e.View().Active[key].Suppressed != "silenced" {
		t.Fatal("silence")
	}
	sample(e, 130, 0, 0)
	if e.View().Active[key].Notified != 130 {
		t.Fatal("silence expiry")
	}
	f := monitor.NewFrame(140)
	f.Event("primary", "group/1", "do-not-forward")
	e.Observe(f)
	if a := e.View().History[0]; a.Action != "event" || a.Resource != "group/1" {
		t.Fatal(a)
	}
	root.InhibitBy = r.ID
	rev := e.View().Revision
	for _, c := range []Change{{Expected: &rev, Op: "save", Rule: &root}, {Op: "delete", ID: r.ID}, {Expected: &rev, Op: "delete", ID: root.ID}, {Expected: &rev, Op: "ack", IncidentID: 22}} {
		if err := e.Apply(c, 150); err == nil {
			t.Fatal(c)
		}
	}
}
func TestAlertRestartAndBounds(t *testing.T) {
	d := t.TempDir()
	c := Channel{Type: "webhook", Name: "local", URL: "http://127.0.0.1:1/secret"}
	open := func() *Engine {
		e, err := Open(d, "x", time.Second, []Channel{c})
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	e := open()
	r := templates()[1]
	r.For = 0
	r.Channels = []string{"local"}
	apply(t, e, Change{Op: "save", Rule: &r})
	f := monitor.NewFrame(120)
	for i := range 550 {
		f.Set(fmt.Sprintf("proxy/%d", i), "online", 0)
	}
	e.Observe(f)
	if v := e.View(); len(v.Active) != maxActive || len(v.History) != maxRecords || v.Dropped != int64(550-cap(e.queue)) {
		t.Fatal("bounds", v.Dropped)
	}
	v := open().View()
	if v.Revision != 1 || !v.Active[r.ID+"/proxy/0"].Missing || v.History[maxRecords-1].Delivery != "unknown" {
		t.Fatal("restart")
	}
	b, _ := json.Marshal(v)
	if strings.Contains(string(b), "secret") {
		t.Fatal("leak")
	}
}
func TestAlertDelivery(t *testing.T) {
	var seen atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.Add(1)
		var v map[string]any
		if err := json.NewDecoder(r.Body).Decode(&v); err != nil {
			t.Error(err)
		}
		switch r.URL.Path {
		case "/hook":
			if v["product"] != "test" {
				t.Error(v)
			}
		case "/redirect":
			http.Redirect(w, r, "/other", 307)
		case "/wecom":
			if v["msgtype"] != "text" {
				t.Error(v)
			}
			fmt.Fprint(w, `{"errcode":0}`)
		case "/feishu":
			ts := fmt.Sprint(v["timestamp"])
			sig := base64.StdEncoding.EncodeToString(hmac.New(sha256.New, []byte(ts+"\nsecret")).Sum(nil))
			if v["sign"] != sig || v["msg_type"] != "text" {
				t.Error(v)
			}
			fmt.Fprint(w, `{"code":0}`)
		case "/bad":
			fmt.Fprint(w, `{"errcode":1}`)
		default:
			t.Error("redirected")
		}
	}))
	defer srv.Close()
	if !(Channel{URL: srv.URL + "/wecom", Type: "wecom"}).send("test", Record{}) || !(Channel{URL: srv.URL + "/feishu", Type: "feishu", Secret: "secret"}).send("test", Record{}) || (Channel{URL: srv.URL + "/bad", Type: "wecom"}).send("test", Record{}) {
		t.Fatal("bot failures")
	}
	e := engine(t, Channel{Name: "web", Type: "webhook", URL: srv.URL + "/hook"}, Channel{Name: "other", Type: "webhook", URL: srv.URL + "/redirect"})
	r := templates()[1]
	r.For = 0
	r.Channels = []string{"web", "other"}
	apply(t, e, Change{Op: "save", Rule: &r})
	sample(e, 120, 0)
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() { e.Run(stop); close(done) }()
	defer func() { close(stop); <-done }()
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); {
		if got := e.View().History[0]; got.Delivery == "partial" && len(got.Failed) == 1 && got.Failed[0] == "other" && seen.Load() == 5 {
			if status := e.Summary(); status.Delivery != "partial" || status.WithChannels != 1 || status.Firing != 1 {
				t.Fatal(status)
			}
			if _, failed, dropped := e.NotificationStats(); failed != 1 || dropped != 0 {
				t.Fatal(failed, dropped)
			}
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal(e.View())
}
func TestAlertChannelValidation(t *testing.T) {
	c := Channel{Name: "ops", Type: "email", SMTP: "mail.invalid:587", From: "ops@example.com", To: []string{"to@example.com"}}
	if err := ValidateChannels([]Channel{c}); err != nil {
		t.Fatal(err)
	}
	c.To[0] += "\r\nBcc: a@example.org"
	for _, x := range []Channel{c, {Name: "xx", Type: "webhook", URL: "file:///no"}, {Name: "xx", Type: "feishu", URL: "http://example.com"}, {Type: "email"}} {
		if ValidateChannels([]Channel{x}) == nil {
			t.Fatal("unsafe channel")
		}
	}
}

func TestAlertSMTP(t *testing.T) {
	fixture := httptest.NewTLSServer(nil)
	defer fixture.Close()
	roots := x509.NewCertPool()
	roots.AddCert(fixture.Certificate())
	for _, implicit := range []bool{true, false} {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		done := make(chan bool, 1)
		go func() {
			passed := false
			defer func() { done <- passed }()
			conn, err := l.Accept()
			if err != nil {
				return
			}
			defer conn.Close()
			conn.SetDeadline(time.Now().Add(3 * time.Second))
			if implicit {
				conn = tls.Server(conn, fixture.TLS)
			}
			fmt.Fprint(conn, "220 smtp.test\r\n")
			r := bufio.NewReader(conn)
			secure := implicit
			for {
				line, err := r.ReadString('\n')
				if err != nil {
					return
				}
				switch {
				case strings.HasPrefix(line, "EHLO "):
					fmt.Fprint(conn, "250-smtp.test\r\n250 STARTTLS\r\n")
				case strings.HasPrefix(line, "STARTTLS"):
					fmt.Fprint(conn, "220 go\r\n")
					conn = tls.Server(conn, fixture.TLS)
					r = bufio.NewReader(conn)
					secure = true
				case strings.HasPrefix(line, "MAIL FROM:"), strings.HasPrefix(line, "RCPT TO:"):
					if !secure {
						return
					}
					fmt.Fprint(conn, "250 OK\r\n")
				case strings.HasPrefix(line, "DATA"):
					fmt.Fprint(conn, "354 input\r\n")
					for {
						v, err := r.ReadString('\n')
						if err != nil {
							return
						}
						if v == ".\r\n" {
							break
						}
						if v == "Alert A\r\n" {
							passed = true
						}
					}
					fmt.Fprint(conn, "250 OK\r\n")
				case strings.HasPrefix(line, "QUIT"):
					fmt.Fprint(conn, "221 done\r\n")
					return
				default:
					return
				}
			}
		}()
		c := Channel{SMTP: l.Addr().String(), Type: "email", ImplicitTLS: implicit, From: "a@example.org", To: []string{"b@example.org"}}
		if !c.mail("Alert A", roots) || !<-done {
			t.Fatal("SMTP TLS", implicit)
		}
	}
}

func TestMigrationAlertTemplates(t *testing.T) {
	e := engine(t)
	for _, r := range templates() {
		if strings.HasPrefix(r.ID, "migration-") {
			apply(t, e, Change{Op: "save", Rule: &r})
		}
	}
	const name = "migration/test"
	for at := int64(100); at <= 160; at += 10 {
		f := monitor.NewFrame(at)
		f.Set(name, "stale", 1)
		f.Set(name, "failed", 1)
		f.Set(name, "lag_bytes", 17<<20)
		if at == 140 {
			f.Event("migration_reconnect", name, "")
			f.Event("migration_check", name, "")
		}
		e.Observe(f)
	}
	v := e.View()
	if len(v.Active) != 3 || len(v.History) != 10 {
		t.Fatal(v.Active, v.History)
	}
	seen := map[string]int{}
	for _, event := range v.History {
		if event.Resource == name {
			seen[event.RuleID+"/"+event.Action]++
		}
	}
	for _, key := range []string{"migration-lag/firing", "migration-stale/firing", "migration-failed/firing", "migration-check/event", "migration-reconnect/event"} {
		if seen[key] != 1 {
			t.Fatal(key, seen)
		}
	}
}

func TestAlertReclaimsOnlyMissingTransientResourcesAtCapacity(t *testing.T) {
	e := engine(t)
	r := Rule{ID: "migration-failed", Severity: "critical", Scope: "migration", Metric: "failed", Op: "eq", Threshold: 1}
	apply(t, e, Change{Op: "save", Rule: &r})
	f := monitor.NewFrame(120)
	for i := range maxActive {
		f.Set(fmt.Sprintf("migration/%d", i), "failed", 1)
	}
	e.Observe(f)
	e.Observe(monitor.NewFrame(130))
	if len(e.View().Active) != maxActive {
		t.Fatal("缺测不等于恢复")
	}
	f = monitor.NewFrame(200)
	f.Set("migration/0", "failed", 1)
	f.Set("migration/new", "failed", 1)
	e.Observe(f)
	v := e.View()
	if len(v.Active) != maxActive || v.Active[r.ID+"/migration/new"].Fired == 0 || v.Active[r.ID+"/migration/0"].Fired != 120 || v.Dropped != 0 {
		t.Fatal("缺测实例占满活动配额", v.Dropped)
	}
	for _, x := range v.History {
		if x.Action == "archived" && x.Missing && x.Resource != "migration/0" {
			return
		}
	}
	t.Fatal("未记录归档原因")
}

func TestManagedACLDriftAlert(t *testing.T) {
	e := engine(t)
	var rule Rule
	for _, r := range templates() {
		if r.ID == "acl-drift" {
			rule = r
			break
		}
	}
	apply(t, e, Change{Op: "save", Rule: &rule})
	for i, value := range []float64{1, 0} {
		f := monitor.NewFrame(int64(10 + i))
		f.Set("server/host:6379", "acl_managed_drift", value)
		e.Observe(f)
		if got := len(e.View().Active); got != int(value) {
			t.Fatalf("active %d for drift %.0f", got, value)
		}
	}
}
