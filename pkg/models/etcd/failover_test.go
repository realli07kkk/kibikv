package etcd

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/realli07kkk/kibikv/pkg/models"
)

func TestFailoverTransitionAndSnapshot(t *testing.T) {
	id := models.ClusterIdentity{ID: uuid.NewString(), Generation: 2, Name: "orders"}
	term := models.Term{ClusterIdentity: id, Epoch: 12, Leadership: models.Leadership{Phase: models.RecoveryOnly}}
	f := &models.Failover{ClusterIdentity: id, OperationID: uuid.NewString(), Epoch: 12, Group: 1, Phase: models.Preparing, Source: models.Resource{ID: "a", Address: "a:1"}, Candidate: models.Resource{ID: "b", Address: "b:2", BootID: "next"}, History: "h", MaxDown: 10, Slots: []int{0}, Entries: []models.FailoverEntry{{Token: "p", Boot: "boot"}}, Times: map[string]int64{models.Preparing: 12}}
	if !validTransition(nil, f, term) {
		t.Fatal("start rejected")
	}
	g := &models.Group{Id: 1, Failover: f, Servers: []*models.GroupServer{{Addr: "a:1"}, {Addr: "b:2"}}}
	g.Promoting.State, g.Promoting.Index, g.Promoting.RunID, g.Promoting.ReplID, g.Promoting.MaxDown, g.Promoting.HAUnsubmitted = models.ActionPreparing, 1, "next", "h", 10, true
	key, group := models.FailoverPath(id.Name), models.GroupPath(id.Name, 1)
	data, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	snap := &Snapshot{term: term, versions: map[string]int64{key: 42, group: 42}, data: map[string][]byte{key: data, group: g.Encode()}}
	if got, err := snap.Failover(); err != nil || got.Revision != 42 {
		t.Fatal("valid snapshot", got, err)
	}
	snap.versions[group]++
	if _, err = snap.Failover(); err == nil {
		t.Fatal("split revision")
	}
	snap.versions[group]--
	g.Promoting.Index = 99
	snap.data[group] = g.Encode()
	if _, err = snap.Failover(); err == nil {
		t.Fatal("unbound candidate")
	}
	for _, phase := range []string{models.EntryFrozen, models.OldPrimaryFenced, models.PromotionPermitted, models.PromotionPossiblySubmitted, models.RoleConfirmed, models.RouteConfirmed, models.Completed} {
		next := f.Clone()
		next.Phase = phase
		next.Times[phase] = 20
		if phase == models.OldPrimaryFenced {
			next.FenceGeneration, next.ProofRevision = 3, 8
		}
		if !validTransition(f, next, term) {
			t.Fatal(phase)
		}
		for _, change := range []func(*models.Failover){
			func(x *models.Failover) { x.Entries = nil },
			func(x *models.Failover) { x.Entries[0].Boot = "new" },
			func(x *models.Failover) { x.Candidate.BootID = "another" },
			func(x *models.Failover) { x.Slots[0]++ },
			func(x *models.Failover) { x.History = "another" },
			func(x *models.Failover) { x.Times[models.Preparing] = 77 },
			func(x *models.Failover) { x.Epoch++ },
			func(x *models.Failover) { x.Phase = models.Preparing },
		} {
			bad := next.Clone()
			change(bad)
			if validTransition(f, bad, term) {
				t.Fatal("mutation accepted", phase, bad)
			}
		}
		f = next
	}
	updated := &models.Proxy{Token: "p", StartTime: "boot", AdmissionDigest: "reconciled", AdmissionEpoch: term.Epoch}
	if !f.HasEntry(updated) || f.OriginalEntry(updated) {
		t.Fatal("updated proxy must be freezable without accepting a second rewrite")
	}
	takeover := term
	takeover.Epoch++
	claimed := f.Clone()
	claimed.Epoch++
	if validTransition(f, claimed, takeover) {
		t.Fatal("old generation")
	}
	claimed.FenceGeneration++
	claimed.ProofRevision++
	if !validTransition(f, claimed, takeover) {
		t.Fatal("new generation rejected")
	}
	blocked := claimed.Clone()
	blocked.Hold = "old_writer_unknown"
	if !validTransition(claimed, blocked, takeover) || validTransition(blocked, claimed, takeover) {
		t.Fatal("lost durable freeze")
	}
}
