package alert

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
	"time"
)

func TestHistoricalAlertReplay(t *testing.T) {
	var old struct{ Rules []Rule }
	data, err := os.ReadFile("../../deploy/observability/testdata/0f363650.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &old); err != nil {
		t.Fatal(err)
	}
	find := func(rules []Rule, id string) Rule {
		t.Helper()
		for _, r := range rules {
			if r.ID == id {
				return r
			}
		}
		t.Fatalf("missing historical rule %q", id)
		return Rule{}
	}
	if len(old.Rules) == 0 {
		t.Fatal("missing historical alerts")
	}
	for _, want := range old.Rules {
		if got := find(templates(), want.ID); !reflect.DeepEqual(got, want) {
			t.Errorf("alert changed %s: %+v", want.ID, got)
		}
	}
	for _, version := range []struct {
		name  string
		rules []Rule
	}{{"previous", old.Rules}, {"current", templates()}} {
		t.Run(version.name, func(t *testing.T) {
			dir := t.TempDir()
			open := func() *Engine {
				e, err := Open(dir, "test", 10*time.Second, nil)
				if err != nil {
					t.Fatal(err)
				}
				return e
			}
			e := open()
			r := find(version.rules, "proxy-down")
			apply(t, e, Change{Op: "save", Rule: &r})
			sample(e, 100, 1)
			sample(e, 110, 0)
			sample(e, 120)
			for at := int64(130); at <= 160; at += 10 {
				sample(e, at, 0)
			}
			key := r.ID + "/proxy/p"
			if v := e.View(); v.Active[key].Fired != 160 || len(v.History) != 2 || v.History[0].Action != "firing" || v.History[1].Action != "save" {
				t.Fatal("first observation and gap", v)
			}
			sample(e, 170)
			if v := e.View(); !v.Active[key].Missing || len(v.History) != 2 || v.History[0].Action != "firing" || v.History[1].Action != "save" {
				t.Fatal("gap resolved an alarm", v)
			}
			e = open()
			sample(e, 180, 0)
			sample(e, 190, 1)
			v := e.View()
			if len(v.Active) != 0 || len(v.History) != 3 || v.History[0].Action != "resolved" || v.History[1].Action != "firing" || v.History[2].Action != "save" {
				t.Fatal("restart or recovery", v.History)
			}
			if panels["proxy.online"].UID != "kibikv-ingress" || panels["proxy.online"].Panel < 1 || guides["proxy.online"].Title == "" {
				t.Fatal("historical panel or guidance missing")
			}
		})
	}
}
