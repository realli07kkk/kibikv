package topom

import (
	stdcontext "context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
	"github.com/realli07kkk/kibikv/pkg/route"
	"github.com/realli07kkk/kibikv/pkg/utils/assert"
)

func TestRecoveryInspectionReadsActualRoutes(t *testing.T) {
	tm := openTopom(t)
	defer tm.Close()
	server := redistest.NewServer(t, func(args []string) *redistest.Resp {
		if strings.EqualFold(args[0], "INFO") {
			return redistest.Bulk("run_id:node-1\r\nrole:master\r\nmaster_replid:history-a\r\nmaster_repl_offset:123\r\nauth:private-test-marker\r\n")
		}
		return statsTestHandler(args)
	})
	contextCreateGroup(t, tm, statsTestGroup(1, server.Addr()))
	p, c := openProxy(t)
	defer c.Shutdown()
	contextCreateProxy(t, tm, p)
	if _, err := NewApiClient(tm.model.AdminAddr).Recovery(); err == nil {
		t.Fatal("unauthenticated inspection")
	}
	slots := make([]*models.SlotMapping, MaxSlotNum)
	for i := range slots {
		slots[i] = &models.SlotMapping{Id: i, GroupId: 1}
	}
	assert.MustNoError(t, tm.SlotsAssignGroup(slots))
	assert.MustNoError(t, c.Start())
	cli := newApiClient(tm)
	v, err := cli.Recovery()
	assert.MustNoError(t, err)
	if v.Placement != nil {
		t.Fatal("ordinary recovery should keep its wire format")
	}
	inspected, e := cli.InspectPlacement()
	assert.MustNoError(t, e)
	if layout := inspected.Placement; layout == nil || len(layout.Owners) != MaxSlotNum || layout.Owners[0] != 1 || layout.Owners[1023] != 1 || layout.Dashboard != tm.model.AdminAddr || layout.Proxies[p.Token] != [2]string{p.ProxyAddr, p.AdminAddr} || !inspected.Owner || inspected.Changed {
		t.Fatal("incomplete placement or mismatched sample")
	}
	if !v.Owner || v.Changed || len(v.Groups) != 1 || len(v.Proxies) != 1 || v.Journal.Last == nil || v.Journal.Last.Targets[0].State != route.Confirmed {
		t.Fatalf("%+v", v)
	}
	if x := v.Proxies[0]; x.State != "matched" || !x.Serving || !x.Accepting || x.Legacy || x.Comparison.Expected != x.Comparison.Effective {
		t.Fatalf("unexpected proxy %+v", x)
	}
	if x := v.Groups[0].Servers[0]; x.State != "matched" || x.Offset != "123" {
		t.Fatalf("unexpected INFO %+v", x)
	}
	b, _ := json.Marshal(v)
	if strings.Contains(string(b), "private-test-marker") || strings.Contains(string(b), config.ProductAuth) {
		t.Fatal("leaked detail")
	}
	before := tm.dispatchSeq
	// 让实际路由偏离 Dashboard。检查不能顺便下发、清理或改变这份证据。
	current, err := c.Slots()
	assert.MustNoError(t, err)
	current[3].Locked = true
	current[3].DispatchSeq++
	assert.MustNoError(t, c.FillSlots(current[3]))
	v, err = cli.Recovery()
	assert.MustNoError(t, err)
	if x := v.Proxies[0]; x.State != "route_drift" || len(x.Comparison.Different) != 1 || x.Comparison.Different[0] != 3 || x.Serving || tm.dispatchSeq != before {
		t.Fatal("drift lost", x)
	}
}

func TestRecoveryBoundsCancellation(t *testing.T) {
	tm := openTopom(t)
	defer tm.Close()
	var active atomic.Int32
	started := make(chan struct{}, 24)
	release := make(chan struct{})
	defer close(release)
	for i := range 20 {
		journalProxy(t, tm, fmt.Sprint(i), func(w http.ResponseWriter, r *http.Request) {
			active.Add(1)
			defer active.Add(-1)
			started <- struct{}{}
			select {
			case <-release:
			case <-r.Context().Done():
			}
		})
	}
	ctx, cancel := stdcontext.WithCancel(stdcontext.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() { _, err := tm.Recovery(ctx); result <- err }()
	for range 8 {
		select {
		case <-started:
		case <-time.After(time.Second):
			t.Fatal("inspection did not start")
		}
	}
	if _, err := tm.Recovery(ctx); err == nil {
		t.Fatal("concurrent inspection bypassed admission")
	}
	if active.Load() > 8 {
		t.Fatal("unbounded inspection")
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, stdcontext.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("inspection ignored cancellation")
	}
	until := time.Now().Add(time.Second)
	for active.Load() > 0 && time.Now().Before(until) {
		time.Sleep(time.Millisecond)
	}
	if active.Load() != 0 || len(started) != 0 {
		t.Fatal("pending request survived cancellation")
	}
}

func TestRecoveryDistinguishesReplicaEvidence(t *testing.T) {
	g := RecoveryGroup{Servers: []RecoveryServer{
		{Address: "a", Role: "master", RunID: "1", ReplID: "abc", Offset: "12"},
		{Address: "b", Role: "master", RunID: "2"},
		{Address: "c", Role: "replica", RunID: "3", Upstream: "a", Link: "up", ReplID: "abc", Offset: "11"},
		{Address: "d", Role: "slave", RunID: "4", Upstream: "a", Link: "up", ReplID: "def", Offset: "11"},
		{Address: "e", Role: "replica", RunID: "5", Upstream: "c"},
		{Address: "f", State: route.Unknown},
	}}
	g.classify()
	for i, want := range []string{"matched", "role_mismatch", "matched", "history_mismatch", "upstream_mismatch", route.Unknown} {
		if g.Servers[i].State != want {
			t.Fatal(i, g.Servers[i])
		}
	}
}
