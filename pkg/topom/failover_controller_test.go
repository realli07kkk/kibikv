package topom

import (
	"testing"

	"github.com/realli07kkk/kibikv/pkg/models"
)

func TestFailoverCandidateBoundaries(t *testing.T) {
	s := &Topom{managed: &managedRuntime{resources: map[string]models.Resource{"p": {BootID: "p"}, "r": {BootID: "r"}, "s": {BootID: "s"}}}}
	g := &models.Group{Id: 1}
	for _, tc := range []struct {
		name, want string
		change     func(*ServerHealth, *ServerHealth, *ServerHealth)
	}{
		{"best", "candidate", func(p, r, x *ServerHealth) {}},
		{"command error", "probe_inconclusive", func(p, r, x *ServerHealth) { p.CommandError = true }},
		{"missing", "probe_inconclusive", func(p, r, x *ServerHealth) { p.Missing = true }},
		{"prior term", "probe_inconclusive", func(p, r, x *ServerHealth) { p.Probe = false }},
		{"replaced", "replica_changed", func(p, r, x *ServerHealth) { x.RunID = "replaced" }},
		{"history", "history_conflict", func(p, r, x *ServerHealth) { x.ReplID = "fork" }},
		{"link", "primary_still_linked", func(p, r, x *ServerHealth) { r.MasterLinkStatus = "up" }},
		{"age", "replica_too_old", func(p, r, x *ServerHealth) { r.MasterLinkDownSinceSeconds = 11; x.MasterLinkDownSinceSeconds = 12 }},
		{"full sync", "no_candidate", func(p, r, x *ServerHealth) { r.Syncing = true; x.Loading = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &ServerHealth{Timeout: true, Probe: true}
			r := &ServerHealth{RunID: "r", Role: "slave", Probe: true, MasterLinkStatus: "down", MasterAddr: "p", ReplID: "history", Offset: 45, MasterLinkDownSinceSeconds: 10}
			x := *r
			x.RunID, x.Offset = "s", 50
			tc.change(p, r, &x)
			b := groupProbe{servers: []string{"p", "r", "s"}, health: map[string]*ServerHealth{"p": p, "r": r, "s": &x}}
			d := b.decide(s, g, 10)
			if d.Reason != tc.want || tc.want == "candidate" && d.Candidate != "s" || tc.want != "candidate" && d.Candidate != "" {
				t.Fatal(d)
			}
		})
	}
}

func TestFailoverLockAndSnapshot(t *testing.T) {
	g := &models.Group{Id: 1, Failover: &models.Failover{Phase: models.Preparing, Times: map[string]int64{models.Preparing: 1}, Slots: []int{3}}}
	c := &context{group: map[int]*models.Group{1: g}}
	if !c.isGroupLocked(1) {
		t.Fatal("opened during preparing")
	}
	next := cloneGroup(g)
	next.Failover.Times[models.Preparing] = 9
	next.Failover.Slots[0] = 4
	if g.Failover.Times[models.Preparing] != 1 || g.Failover.Slots[0] != 3 {
		t.Fatal("shared phase metadata")
	}
	g.Failover.Phase = models.Completed
	if c.isGroupLocked(1) {
		t.Fatal("did not reopen")
	}
}
