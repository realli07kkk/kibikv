package proxy

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/models"
)

type routeAuthority struct {
	testAuthority
	op *models.Failover
}

func (a *routeAuthority) ReadFailover(ctx context.Context, t models.Term, q models.RoutePermit) (*models.Failover, error) {
	if a.CheckTerm(ctx, t) != nil || q != a.op.Permit(q.Action) {
		return nil, errRouteConflict
	}
	return a.op.Clone(), nil
}

func TestFailoverDrainAndRoute(t *testing.T) {
	cfg := newProxyConfig()
	id := models.ClusterIdentity{ID: uuid.NewString(), Name: cfg.ProductName, Generation: 1}
	term := models.Term{ClusterIdentity: id, Epoch: 8, Mod: 24, Owner: uuid.NewString(), Leadership: models.Leadership{Protocol: models.LeaseProtocol, NodeID: "a", BootID: uuid.NewString(), Phase: models.RecoveryOnly}}
	a := &routeAuthority{testAuthority: testAuthority{term}}
	p, err := New(cfg, WithControl(id, "a:1", consoleauth.NewKey(), a))
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	p.SetTopomAdminAddr("")
	if err := p.FillSlots([]*models.Slot{
		{Id: 0, BackendAddr: "127.0.0.1:13791", BackendAddrGroupId: 1, DispatchEpoch: 8, DispatchSeq: 1},
		{Id: 1, BackendAddr: "127.0.0.1:13791", BackendAddrGroupId: 1, DispatchEpoch: 8, DispatchSeq: 1},
		{Id: 2, BackendAddr: "127.0.0.1:13792", BackendAddrGroupId: 2, DispatchEpoch: 8, DispatchSeq: 1},
	}); err != nil {
		t.Fatal(err)
	}
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	m := p.Model()
	f := &models.Failover{ClusterIdentity: id, OperationID: uuid.NewString(), Epoch: 8, Revision: 100, Group: 1, Phase: models.Preparing, Source: models.Resource{Address: "127.0.0.1:13791"}, Candidate: models.Resource{Address: "127.0.0.1:13793"}, Slots: []int{0, 3}, Entries: []models.FailoverEntry{{Token: m.Token, Boot: m.StartTime, Epoch: 8, Digest: "ok"}}}
	a.op = f
	run := func(action string) error { return p.applyPermit(t.Context(), term, f.Permit(action)) }
	if run(models.RouteFreeze) == nil || p.Slots()[0].Locked {
		t.Fatal("partial freeze of mismatched batch")
	}
	f.Slots[1] = 1
	f.Entries[0].Stopped = uuid.NewString()
	if run(models.RouteFreeze) == nil || p.Slots()[0].Locked {
		t.Fatal("stopped entry accepted a live permit")
	}
	f.Entries[0].Stopped = ""
	s := &p.router.slots[0]
	old := s.state.Load()
	s.stripes[0].inflight.Add(1)
	defer func() { s.stripes[0].inflight.Store(0) }()
	for _, interval := range []time.Duration{time.Millisecond, 5 * time.Millisecond} {
		ctx, cancel := context.WithTimeout(t.Context(), interval)
		err = p.applyPermit(ctx, term, f.Permit(models.RouteFreeze))
		cancel()
		if !errors.Is(err, errDrainPending) || !p.Slots()[0].Locked || !p.Slots()[1].Locked || p.Slots()[2].Locked || s.state.Load().backendBC != old.backendBC || s.inflightTotal() != 1 {
			t.Fatal("drain timeout released old connection, reference, or lock", err)
		}
	}
	s.stripes[0].inflight.Add(-1)
	if err = run(models.RouteFreeze); err != nil {
		t.Fatal(err)
	}
	if run(models.RouteRelease) == nil {
		t.Fatal("release without role or stage")
	}
	f.Phase = models.RoleConfirmed
	f.Revision++
	if err = run(models.RouteStage); err != nil {
		t.Fatal(err)
	}
	if !p.Slots()[0].Locked || p.Slots()[0].BackendAddr != f.Candidate.Address {
		t.Fatal("missing staged route")
	}
	stale := f.Permit(models.RouteRelease)
	f.Phase = models.RouteConfirmed
	f.Revision++
	if p.applyPermit(t.Context(), term, stale) == nil || !p.Slots()[0].Locked {
		t.Fatal("stale unlock accepted")
	}
	for range 2 {
		if err = run(models.RouteRelease); err != nil {
			t.Fatal(err)
		}
	}
	if p.Slots()[0].Locked || p.Slots()[1].Locked || p.Slots()[2].DispatchSeq != 1 {
		t.Fatal("unexpected route change")
	}
	// 一台入口已解锁，其他入口尚未回执。新版本冻结后，原许可和新版本的解锁都失效。
	prev := f.Permit(models.RouteRelease)
	f.Hold = "old_writer_unknown"
	f.Revision++
	if err = run(models.RouteFreeze); err != nil {
		t.Fatal(err)
	}
	if p.applyPermit(t.Context(), term, prev) == nil || run(models.RouteRelease) == nil || !p.Slots()[0].Locked {
		t.Fatal("reopened after isolation loss")
	}
	for _, e := range []int64{5, 3} {
		if err = p.switchMasterEpochs(map[int]string{1: "127.0.0.1:13794"}, map[int]int64{1: e}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if p.router.masterRoutes()[1].PendingEpoch != 5 || !p.Slots()[0].Locked || p.Slots()[0].BackendAddr != f.Candidate.Address || run(models.RouteRelease) == nil {
		t.Fatal("Sentinel bypassed freeze")
	}
}
