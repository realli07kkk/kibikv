package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/internal/oteltest"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/models/etcd"
	"github.com/realli07kkk/kibikv/pkg/telemetry"
	"github.com/realli07kkk/kibikv/pkg/topom"
	"go.opentelemetry.io/otel/attribute"
)

func TestSharedConditionTransitions(t *testing.T) {
	now := time.Unix(1000, 0)
	var e candidateEvidence
	for _, tc := range []struct {
		at             int
		code           int
		status, reason string
		changed        int
	}{
		{0, 200, "true", "ready", 0}, {1, 200, "true", "ready", 0}, {2, 503, "false", "not_ready", 2},
		{3, 408, "unknown", "probe_timeout", 3}, {4, 0, "unknown", "probe_unavailable", 3},
		{8, -1, "unknown", "expired", 3}, {9, 200, "true", "ready", 9}, {13, -1, "unknown", "expired", 12},
	} {
		at := now.Add(time.Duration(tc.at) * time.Second)
		if tc.code >= 0 {
			e = candidateObservation(e, tc.code, true, at)
		}
		x := candidateCondition(models.ClusterIdentity{}, "node", e, at)
		if x.Status != tc.status || x.Reason != tc.reason || x.Changed != now.UnixMilli()+int64(tc.changed)*1000 || x.Sampled != e.At.UnixMilli() || x.Message == "" {
			t.Fatalf("%+v %+v", tc, x)
		}
	}
	prior := condition{Type: "takeover", Epoch: 100, Sampled: 200, Changed: 100, Status: "true"}
	newer := prior
	newer.Epoch++
	if newer.transition(&prior).Changed != 200 {
		t.Fatal("change time from previous tenure")
	}
}

func TestSharedConditionRouting(t *testing.T) {
	for _, tc := range []struct {
		counts topom.RouteProgress
		status string
	}{
		{topom.RouteProgress{}, "unknown"},
		{topom.RouteProgress{Stopped: 2}, "false"},
		{topom.RouteProgress{Required: 2, Confirmed: 1}, "unknown"},
		{topom.RouteProgress{Required: 2, Confirmed: 1, Conflict: true}, "false"},
		{topom.RouteProgress{Required: 2, Confirmed: 2, Stopped: 1}, "true"},
	} {
		x := routeCondition(condition{}, tc.counts)
		if x.Status != tc.status || x.Required != tc.counts.Required || x.Confirmed != tc.counts.Confirmed || x.Message == "" {
			t.Fatal(x)
		}
	}
}

func TestSharedConditionReadOnly(t *testing.T) {
	var probes atomic.Int32
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { probes.Add(1); w.WriteHeader(503) }))
	defer peer.Close()
	n := &CoreNode{manifest: nodeManifest{NodeID: "a", RebalanceMasters: true}}
	n.routing.Store(true)
	f := newHA(t, 1, nil)
	c := &clusterElection{control: f.elections[0], n: n, ctx: t.Context(), transport: http.DefaultTransport.(*http.Transport).Clone(), plan: models.ControlPlan{Nodes: map[string]string{"a": "a:1", "b": peer.Listener.Addr().String()}, Retry: 1, Deadline: 3}}
	defer c.transport.CloseIdleConnections()
	c.status.Store("follower")
	c.loss.Store("")
	sample := c.probeCandidates(t.Context(), true)
	if sample["b"].Reason != "not_ready" || sample.canRelocate(c.plan.Nodes, time.Now()) {
		t.Fatal("unsupported peer", sample)
	}
	for range 5 {
		w := httptest.NewRecorder()
		c.leadershipStatus(w, etcd.LeadershipView{}, nil)
		var decoded struct {
			Conditions []condition `json:"conditions"`
		}
		if json.Unmarshal(w.Body.Bytes(), &decoded) != nil || len(decoded.Conditions) != 6 {
			t.Fatal(w.Body.String())
		}
		x := decoded.Conditions
		if x[0].Reason != "no_leader" || x[2].Status != "false" || x[2].Sampled != sample["b"].At.UnixMilli() || x[4].Status != "disabled" || x[5].Status == "true" {
			t.Fatal(x)
		}
	}
	if probes.Load() != 1 {
		t.Fatal("polling changed evidence")
	}
}

func TestSharedConditionTenureIsolation(t *testing.T) {
	id := models.ClusterIdentity{Name: "orders", Generation: 1, ID: "cluster"}
	term := models.Term{ClusterIdentity: id, Epoch: 9, Leadership: models.Leadership{Phase: models.Ready, NodeID: "a"}}
	c := &clusterElection{n: &CoreNode{manifest: nodeManifest{NodeID: "a"}}, plan: models.ControlPlan{ClusterIdentity: id, Retry: 1}}
	v := etcd.LeadershipView{Term: term, Revision: 105}
	current := &tenure{controller: c}
	current.view.Store(&v)
	c.current.Store(current)
	now := time.Now()
	current.recordChecks(topom.RouteProgress{Required: 1, Confirmed: 1}, "", 105, now)
	checks := c.conditions(v, nil, current, nil, now, true, false)
	if checks[1].Status != "true" || checks[2].Status != "disabled" || checks[3].Status != "true" {
		t.Fatal(checks)
	}
	if x := c.conditions(v, nil, current, nil, now.Add(3*time.Second), true, false); x[1].Reason != "expired" || x[3].Reason != "expired" {
		t.Fatal(x)
	}
	c.plan.MetadataWrites = true
	current.scopes.Store(&topom.LeaseScopes{Groups: map[int]string{1: "restricted"}})
	current.recordChecks(topom.RouteProgress{}, "restricted_resources", 106, now.Add(time.Second))
	if x := c.conditions(v, nil, current, nil, now.Add(time.Second), false, false); x[1].Status != "false" || x[2].Reason != "restricted_resources" || x[3].Status == "true" {
		t.Fatal(x)
	}
	next := v
	next.Term.Epoch++
	if x := c.conditions(next, nil, current, nil, now, false, false); x[1].Status != "unknown" || x[3].Confirmed != 0 {
		t.Fatal("old receipt crossed tenure", x)
	}
	next.Term.NodeID = "b"
	if x := c.conditions(next, nil, current, nil, now, false, false); x[1].Reason != "remote_leader" || x[0].Status != "true" {
		t.Fatal(x)
	}
}

func TestSharedConditionOwnerSamples(t *testing.T) {
	c := &clusterElection{plan: models.ControlPlan{Retry: 1}}
	now := time.Unix(100, 0)
	sample := etcd.LeadershipView{Term: models.Term{Epoch: 9}}
	c.recordOwner(sample, nil, now)
	none := etcd.LeadershipView{}
	if got := c.ownerCondition(none, etcd.ErrNoProgress, now.Add(time.Millisecond)); got.Changed != 0 {
		t.Fatal("poll created change time", got)
	}
	c.recordOwner(none, etcd.ErrNoProgress, now.Add(time.Second))
	c.recordOwner(none, etcd.ErrNoProgress, now.Add(2*time.Second))
	for _, ms := range []time.Duration{2100, 2400} {
		if got := c.ownerCondition(none, etcd.ErrNoProgress, now.Add(ms*time.Millisecond)); got.Changed != now.Add(time.Second).UnixMilli() {
			t.Fatal(got)
		}
	}
	c.recordOwner(sample, nil, now.Add(3*time.Second))
	if got := c.ownerCondition(sample, nil, now.Add(3100*time.Millisecond)); got.Changed != now.Add(3*time.Second).UnixMilli() {
		t.Fatal("old success time reused", got)
	}
}

func TestSharedConditionOTLPRoutes(t *testing.T) {
	id := models.ClusterIdentity{Name: "orders", Generation: 1, ID: "00000000-0000-4000-8000-000000000001"}
	c := &clusterElection{n: &CoreNode{}, plan: models.ControlPlan{ClusterIdentity: id, Deadline: 60, Retry: 1}}
	term := models.Term{Epoch: 7, ClusterIdentity: id, Leadership: models.Leadership{Phase: models.RecoveryOnly}}
	now := time.Now()
	v := &tenure{controller: c, ctx: t.Context(), born: now}
	v.view.Store(&etcd.LeadershipView{Term: term})
	c.current.Store(v)
	v.leaseOK.Store(true)
	v.kvOK.Store(true)
	for i, tc := range []struct {
		revision          int64
		confirmed         int
		checked, conflict bool
		age               time.Duration
		want              int
	}{
		{104, 1, true, false, 0, 1}, {105, 2, true, false, 0, 0},
		// 即使目录或拓扑读取更新，新的入口证据不全也不能沿用上一轮的全体确认。
		{106, 1, true, false, 0, 1},
		{107, 2, true, false, 3 * time.Second, -1}, {108, 1, true, true, 0, -1}, {109, 0, false, false, 0, -1}, {110, 1, true, false, 0, -1},
	} {
		v.recordChecks(topom.RouteProgress{Required: 2, Confirmed: tc.confirmed, Checked: tc.checked, Conflict: tc.conflict}, "proxy_receipt_pending", tc.revision, now)
		if tc.revision == 105 || tc.revision == 106 {
			got := c.conditions(*v.view.Load(), nil, v, nil, now, true, false)
			x := got[len(got)-1]
			if x.Type != "proxy_routes" || x.Revision != tc.revision || x.Required != 2 || x.Confirmed != tc.confirmed || (x.Status == "true") != (tc.revision == 105) || tc.revision == 106 && x.Reason != "routes_pending" {
				t.Fatal("confirmation crossed sample", x)
			}
		}
		if tc.revision == 110 {
			term.Epoch++
			v.view.Store(&etcd.LeadershipView{Term: term})
		}
		recv := oteltest.Start(t)
		p, err := telemetry.Open("core", "", func(s *telemetry.Snapshot) {
			v.collectRoutes(s, []attribute.KeyValue{attribute.String("cluster_id", id.ID), attribute.String("kibikv.product", id.Name)}, now.Add(tc.age))
		})
		mustNode(t, err)
		p.Close()
		if tc.want >= 0 {
			recv.CheckAdditions(t, "routes", map[string]string{id.ID: id.Name})
		}
		pts := recv.Metrics["kibikv_core_proxy_routes_pending"].GetGauge().GetDataPoints()
		if tc.want < 0 && len(pts) != 0 || tc.want >= 0 && (len(pts) != 1 || pts[0].GetAsDouble() != float64(tc.want)) {
			t.Fatal(i, pts)
		}
	}
}
