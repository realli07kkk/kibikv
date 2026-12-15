package cases

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/realli07kkk/kibikv/tools/kibikv-bench/internal/cluster"
	"github.com/realli07kkk/kibikv/tools/kibikv-bench/internal/evidence"
	"github.com/realli07kkk/kibikv/tools/kibikv-bench/internal/sysinfo"
)

func TestResolveSelectionAndRWRatio(t *testing.T) {
	def, err := ResolveSelection(nil, nil, false)
	if err != nil || len(def) != len(DefaultCaseIDs) {
		t.Fatalf("default selection=%v err=%v", def, err)
	}
	all, err := ResolveSelection(nil, nil, true)
	if err != nil || len(all) != len(AllCaseIDs) {
		t.Fatalf("all selection=%v err=%v", all, err)
	}
	only, err := ResolveSelection([]string{"pprof", "direct-master"}, nil, false)
	if err != nil || len(only) != 2 || only[0] != "direct-master" || only[1] != "pprof" {
		t.Fatalf("canonical ordering broken: %v err=%v", only, err)
	}
	if _, err := ResolveSelection([]string{"nonexistent"}, nil, false); err == nil {
		t.Fatalf("expected error on unknown case")
	}

	r, w, err := ParseRWRatio("get:set=9:1")
	if err != nil || r != 9 || w != 1 {
		t.Fatalf("ParseRWRatio got (%d,%d,%v)", r, w, err)
	}
	if _, _, err := ParseRWRatio("0:0"); err == nil {
		t.Fatalf("expected error on 0:0 ratio")
	}
}

func TestResolveABSequence(t *testing.T) {
	seq, err := resolveABSequence("", 2)
	if err != nil || len(seq) != 4 || seq[0] != "A" || seq[1] != "B" || seq[2] != "A" || seq[3] != "B" {
		t.Fatalf("unexpected default ABAB sequence: %v %v", seq, err)
	}
	seq2, err := resolveABSequence("BABA", 0)
	if err != nil || len(seq2) != 4 || seq2[0] != "B" {
		t.Fatalf("unexpected BABA sequence: %v %v", seq2, err)
	}
	if _, err := resolveABSequence("AA", 0); err == nil {
		t.Fatalf("expected error when B is missing")
	}
}

func TestExistingPoliciesAreNotOverwritten(t *testing.T) {
	for _, name := range []string{"scenario-acl", "scenario-qps"} {
		t.Run(name, func(t *testing.T) {
			ctrl := testControl(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" {
					t.Errorf("unexpected write %s", r.Method)
				}
				fmt.Fprint(w, `{"revision":5,"enabled":false,"limit":330,"sync_status":"ready","users":[{"name":"existing","db":4}]}`)
			})
			doc := evidence.NewDocument("test", "", "", "", sysinfo.HostFingerprint{}, io.Discard)
			b := &Context{Cluster: ctrl.Spec, Control: ctrl}
			if name == "scenario-acl" {
				runScenarioACL(t.Context(), doc, b)
			} else {
				runScenarioQPS(t.Context(), doc, b)
			}
			if doc.ComputeStatus() != evidence.StatusBlocked {
				t.Fatal("must block a configured cluster")
			}
		})
	}
}

func testControl(t *testing.T, handler http.HandlerFunc) *cluster.Control {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return cluster.NewControl(&cluster.Spec{Dashboard: &cluster.DashboardSpec{Addr: strings.TrimPrefix(srv.URL, "http://")}, XAuth: "test", Proxies: []cluster.ProxySpec{{Addr: "host:19000", AdminAddr: "host:11080"}}}, "", "")
}

func TestRestoreChecksRevision(t *testing.T) {
	for _, newer := range []bool{true, false} {
		t.Run(fmt.Sprint(newer), func(t *testing.T) {
			revision := int64(6)
			if newer {
				revision++
			}
			var writes atomic.Int32
			ctrl := testControl(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "GET" {
					fmt.Fprintf(w, `{"revision":%d,"limit":300,"enabled":true,"users":[{"name":"temp"}]}`, revision)
					return
				}
				writes.Add(1)
				var req map[string]any
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
				}
				if strings.Contains(r.URL.Path, "/acl/") {
					if req["enabled"] != false || req["expected_revision"] != float64(6) {
						t.Errorf("unguarded ACL update: %v", req)
					}
				} else if req["limit"] != float64(0) {
					t.Errorf("wrong QPS reset: %v", req)
				}
				fmt.Fprint(w, `{"revision":7,"limit":0,"enabled":false,"sync_status":"ready"}`)
			})
			doc := evidence.NewDocument("test", "", "", "", sysinfo.HostFingerprint{}, io.Discard)
			acl := doc.StartCase("acl", "acl")
			restoreACL(acl, ctrl, 5, "temp")
			acl.Finish()
			qps := doc.StartCase("qps", "qps")
			restoreQPS(qps, ctrl, 5, 300)
			qps.Finish()
			if newer && (writes.Load() != 0 || doc.ComputeStatus() != evidence.StatusFailed) {
				t.Fatal("should not overwrite a newer revision")
			}
			if !newer && (writes.Load() != 2 || doc.ComputeStatus() != evidence.StatusPassed) {
				t.Fatal("owned change was not restored")
			}
		})
	}
}

func TestCheckForcedDatabase(t *testing.T) {
	var acl cluster.ACLView
	if err := json.Unmarshal([]byte(`{"enabled":true,"users":[{"name":"default","db":3}],"revision":7}`), &acl); err != nil {
		t.Fatal(err)
	}
	p := cluster.ProxyView{}
	p.Stats.ACL = true
	p.Stats.ACLRevision = 7
	snap := &cluster.Snapshot{Proxies: map[string]cluster.ProxyView{"p": p}}
	if err := checkACLDatabase(snap, acl, "", 0); err == nil || !strings.Contains(err.Error(), "--db=3") {
		t.Fatalf("wrong DB: %v", err)
	}
	if err := checkACLDatabase(snap, acl, "", 3); err != nil {
		t.Fatal(err)
	}
	acl.Revision++
	if err := checkACLDatabase(snap, acl, "", 3); err == nil {
		t.Fatal("ACL revision drift accepted")
	}
}

func TestABWithBlockedRoundCannotPass(t *testing.T) {
	doc := evidence.NewDocument("test", "", "", "", sysinfo.HostFingerprint{}, io.Discard)
	args := ABOptions{TargetsA: []string{"127.0.0.1:1"}, TargetsB: []string{"127.0.0.1:2"}, Selected: []string{"proxy-multi"}, Order: "AB"}
	if err := RunAB(t.Context(), doc, args, sysinfo.HostFingerprint{}); err != nil {
		t.Fatal(err)
	}
	if doc.ExitCode() != 2 || len(doc.Cases) != 1 || doc.Cases[0].Data["comparisons"] != nil {
		t.Fatal("incomplete rounds should not produce comparisons")
	}
}
