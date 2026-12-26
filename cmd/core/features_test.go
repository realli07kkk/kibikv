package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/models"
)

func TestManagedFeatureMatrix(t *testing.T) {
	raw, err := os.ReadFile("../../deploy/testdata/managed-features.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases [][4]json.RawMessage
	if err := json.Unmarshal(raw, &cases); err != nil || len(cases) < 25 {
		t.Fatal("missing scenarios", err)
	}
	for _, tc := range cases {
		var name string
		var want bool
		if json.Unmarshal(tc[0], &name) != nil || json.Unmarshal(tc[3], &want) != nil {
			t.Fatal("bad fixture")
		}
		t.Run(name, func(t *testing.T) {
			var m nodeManifest
			var h leaseSettings
			err := decodeJSON(bytes.NewReader(tc[1]), &m)
			if err == nil {
				err = decodeJSON(bytes.NewReader(tc[2]), &h)
			}
			if err == nil {
				err = h.checkFeatures()
			}
			if (err == nil) != want {
				t.Fatalf("want %t got %v", want, err)
			}
			if err != nil {
				return
			}
			p := models.ControlPlan{ClusterIdentity: models.ClusterIdentity{ID: "5d4311ec-20dd-4859-8fab-68efbbabb19f", Name: "fixture", Generation: 1}, Nodes: map[string]string{"a": "a:1", "b": "b:1"}, TTL: h.TTL, Deadline: h.Deadline, Retry: h.Retry, DrainTimeout: h.Drain, EtcdID: 1, Protocol: models.LeaseProtocol, Fingerprint: "fixture", OnlineSlotMoves: h.OnlineSlotMoves, Failover: h.FailoverPolicy, MetadataWrites: h.Writes}
			if h.SharedTasks {
				p.Work = models.WorkPolicy{Enabled: true, Parallel: 1, Notifications: h.TaskChannel != ""}
			}
			if err := p.ValidatePlan(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
func TestManagedFeatureDependencies(t *testing.T) {
	spec := nodeSpec(t, consoleauth.NewKey(), "orders")
	spec.Mode = models.ManagedLease
	spec.HA = &leaseSettings{SharedTasks: true}
	m := nodeManifest{NodeID: "a", Nodes: map[string]string{"a": "a:1", "b": "b:1"}}
	cfg, err := spec.config(filepath.Join(t.TempDir(), "state"), "a:1")
	if err != nil {
		t.Fatal(err)
	}
	cfg.TasksEnabled = false
	if _, _, _, err := m.plan(spec, cfg, 1); err == nil || !strings.Contains(err.Error(), "tasks_enabled") {
		t.Fatal("missing tasks_enabled", err)
	}
	cfg.TasksEnabled = true
	spec.HA.TaskChannel = "missing"
	if _, _, _, err := m.plan(spec, cfg, 1); err == nil || !strings.Contains(err.Error(), "webhook") {
		t.Fatal("unknown notification target", err)
	}
	spec.HA = &leaseSettings{FailoverPolicy: models.FailoverPolicy{Mode: models.FailoverAuto, Fence: models.ExternalFence, MaxDown: "5s", Drain: "1s"}}
	if _, _, _, err := m.plan(spec, cfg, 1); err == nil || !strings.Contains(err.Error(), "independently admitted") {
		t.Fatal("unauthorized automatic promotion", err)
	}
}

func TestManagedFeatureRuntime(t *testing.T) {
	for _, body := range []string{`{"rebalance_masters":false,"rebalance_masters":true}`, `{"rebalance_masters":true,"REBALANCE_MASTERS":true}`} {
		var m nodeManifest
		if decodeJSON(strings.NewReader(body), &m) == nil {
			t.Error("duplicate key", body)
		}
	}
	c := clusterElection{n: &CoreNode{}}
	for _, f := range c.featureStatus(true, true, false, true, nil) {
		if !f.Supported || f.Check != "disabled" {
			t.Fatal(f)
		}
	}
	c.n.manifest.RebalanceMasters = true
	c.plan.OnlineSlotMoves = true
	c.plan.Work.Enabled = true
	c.plan.Failover.Mode = models.FailoverObserve
	for _, active := range []bool{false, true} {
		rows := c.featureStatus(true, true, false, active, []condition{{Type: "proxy_routes", Status: map[bool]string{false: "unknown", true: "true"}[active]}})
		if len(rows) != 4 {
			t.Fatal(rows)
		}
		for _, f := range rows {
			want := "required"
			if f.Name == "failover_mode" {
				want = "observe"
			} else if !active && f.Name != "shared_tasks" {
				want = "blocked"
			}
			if f.Check != want || f.Stage != "experimental" || f.Reason == "" || f.Message == "" {
				t.Fatal(f)
			}
		}
	}
	if f := c.featureStatus(true, true, true, true, nil); f[2].Check != "blocked" {
		t.Fatal("draining", f)
	}
}

func TestManagedRawManifest(t *testing.T) {
	data, err := os.ReadFile("../../deploy/testdata/managed-manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases [][3]json.RawMessage
	if json.Unmarshal(data, &cases) != nil || len(cases) < 6 {
		t.Fatal("missing raw cases")
	}
	for _, tc := range cases {
		var name, raw string
		var ok bool
		if json.Unmarshal(tc[0], &name) != nil || json.Unmarshal(tc[1], &raw) != nil || json.Unmarshal(tc[2], &ok) != nil {
			t.Fatal("fixture")
		}
		var m nodeManifest
		err := decodeJSON(strings.NewReader(raw), &m)
		if (err == nil) != ok || (ok && len(m.Nodes) != 2) {
			t.Fatalf("%s: %v", name, err)
		}
	}
}
