package topom

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/models/modelstest"
	"github.com/realli07kkk/kibikv/pkg/route"
	"github.com/realli07kkk/kibikv/pkg/utils/assert"
)

func journalTopom(t *testing.T, c models.Client) *Topom {
	t.Helper()
	tm, err := New(c, config)
	assert.MustNoError(t, err)
	assert.MustNoError(t, tm.Start(false))
	t.Cleanup(func() { tm.Close() })
	return tm
}

func journalProxy(t *testing.T, tm *Topom, name string, handler http.HandlerFunc) {
	t.Helper()
	svr := httptest.NewServer(handler)
	t.Cleanup(svr.Close)
	contextCreateProxy(t, tm, &models.Proxy{Token: name, AdminAddr: strings.TrimPrefix(svr.URL, "http://")})
}

func TestRouteJournalLostReplyAndTakeover(t *testing.T) {
	state := modelstest.NewState()
	tm := journalTopom(t, state.NewClient())
	contextCreateGroup(t, tm, statsTestGroup(1, "127.0.0.1:1"))
	contextUpdateSlotMapping(t, tm, &models.SlotMapping{Id: 9, GroupId: 1})
	var calls atomic.Int32
	journalProxy(t, tm, "A", func(w http.ResponseWriter, r *http.Request) {
		var slots []*models.Slot
		if err := json.NewDecoder(r.Body).Decode(&slots); err != nil || len(slots) != 1 || r.URL.Query().Get("receipt") != "1" {
			t.Errorf("bad dispatch %v", err)
			return
		}
		if calls.Add(1) == 1 {
			// 模拟已经收到载荷、应用完成后丢失回执。
			c, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			c.Close()
			return
		}
		if slots[0].BackendAddr != "127.0.0.1:2" {
			t.Error("replayed stale route")
		}
		json.NewEncoder(w).Encode(&route.Receipt{Epoch: slots[0].DispatchEpoch, Seq: slots[0].DispatchSeq, Digest: route.Digest(slots, false)})
	})
	journalProxy(t, tm, "B", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `"OK"`) })
	if err := tm.ResyncGroup(1); err == nil {
		t.Fatal("acknowledged lost reply")
	}
	j := tm.routeJournal.Load()
	if j.PendingCount() != 1 || j.Pending[0].Targets[0].State != route.Unknown || j.Pending[0].Targets[1].State != route.Legacy {
		t.Fatalf("missing per-proxy evidence %+v", j)
	}
	assert.MustNoError(t, tm.Close())
	next := journalTopom(t, state.NewClient())
	if op := next.routeJournal.Load().Pending[0]; op.ID != j.Pending[0].ID || op.Epoch >= next.lockRevision.Load() {
		t.Fatal(op)
	}
	contextUpdateGroup(t, next, statsTestGroup(1, "127.0.0.1:2"))
	next.reconcileRoutes()
	current := next.routeJournal.Load()
	if calls.Load() != 2 || current.PendingCount() != 0 || current.Last == nil || current.Last.Epoch != next.lockRevision.Load() || current.Last.Targets[0].State != route.Confirmed || current.Last.Targets[1].State != route.Legacy {
		t.Fatalf("reconciliation failed %+v", current)
	}
}

func TestRouteJournalFencesLateAck(t *testing.T) {
	state := modelstest.NewState()
	tm := journalTopom(t, state.NewClient())
	contextCreateGroup(t, tm, statsTestGroup(1, "127.0.0.1:1"))
	contextUpdateSlotMapping(t, tm, &models.SlotMapping{Id: 3, GroupId: 1})
	started, release := make(chan struct{}), make(chan struct{})
	journalProxy(t, tm, "A", func(w http.ResponseWriter, r *http.Request) { close(started); <-release; fmt.Fprint(w, `"OK"`) })
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	result := make(chan error, 1)
	go func() { result <- tm.ResyncGroup(1) }()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("no dispatch")
	}
	other := state.NewClient()
	defer other.Close()
	ok, err := other.DeleteByCreateRevision(models.LockPath(config.ProductName), tm.lockRevision.Load())
	if !ok || err != nil {
		t.Fatal(err)
	}
	next := journalTopom(t, state.NewClient())
	close(release)
	if err := <-result; !errors.Is(err, models.ErrLockOwnershipChanged) {
		t.Fatalf("late result accepted %v", err)
	}
	if err := next.loadRouteJournal(); err != nil {
		t.Fatal(err)
	}
	j := next.routeJournal.Load()
	if j.PendingCount() != 1 || j.Last != nil || j.Pending[0].Targets[0].State != route.Unknown {
		t.Fatal("old owner recorded a late success")
	}
	if err := tm.ResyncGroup(1); !errors.Is(err, models.ErrLockOwnershipChanged) {
		t.Fatalf("stale owner issued request %v", err)
	}
}

type unreliableJournalClient struct {
	*modelstest.Client
	writes, failAt int
}

func (c *unreliableJournalClient) Update(path string, data []byte) error {
	if path == models.RouteJournalPath(config.ProductName) {
		c.writes++
		if c.writes == c.failAt {
			return errors.New("uncertain journal response")
		}
	}
	return c.Client.Update(path, data)
}

func TestRouteJournalWriteFailures(t *testing.T) {
	c := &unreliableJournalClient{Client: newDiskClient(t), failAt: 1}
	tm := journalTopom(t, c)
	contextCreateGroup(t, tm, statsTestGroup(1, "127.0.0.1:1"))
	contextUpdateSlotMapping(t, tm, &models.SlotMapping{Id: 1, GroupId: 1})
	var calls atomic.Int32
	journalProxy(t, tm, "A", func(w http.ResponseWriter, r *http.Request) { calls.Add(1); fmt.Fprint(w, `"OK"`) })
	if err := tm.ResyncGroup(1); err == nil || calls.Load() != 0 || !tm.journalUncertain.Load() {
		t.Fatal("dispatch before persistence", err)
	}
	c.failAt = 3
	if err := tm.ResyncGroup(1); err == nil || calls.Load() != 1 || !tm.journalUncertain.Load() {
		t.Fatal("ignored result write failure", err)
	}
	tm.reconcileRoutes()
	if tm.journalUncertain.Load() || tm.routeJournal.Load().PendingCount() != 0 || calls.Load() != 2 {
		t.Fatal("did not recover")
	}
	if j := tm.routeJournal.Load(); j.Last == nil || !slices.Equal(j.Last.Slots, []int{1}) {
		t.Fatal(j)
	}
}

func TestRouteJournalConflict(t *testing.T) {
	tm := journalTopom(t, newDiskClient(t))
	contextCreateGroup(t, tm, statsTestGroup(1, "127.0.0.1:1"))
	contextUpdateSlotMapping(t, tm, &models.SlotMapping{Id: 1, GroupId: 1})
	journalProxy(t, tm, "A", func(w http.ResponseWriter, r *http.Request) {
		var slots []*models.Slot
		if err := json.NewDecoder(r.Body).Decode(&slots); err != nil || len(slots) != 1 {
			t.Error(err)
			return
		}
		json.NewEncoder(w).Encode(&route.Receipt{Epoch: slots[0].DispatchEpoch, Seq: slots[0].DispatchSeq, Digest: route.Digest(slots, false), Pending: []int{1}})
	})
	assert.MustNoError(t, tm.ResyncGroup(1))
	if !getGroup(t, tm, 1).OutOfSync || !tm.pendingRoutes(1) {
		t.Fatal("conflict treated as confirmed")
	}
	tm.mu.Lock()
	defer tm.mu.Unlock()
	ctx, err := tm.newContext()
	assert.MustNoError(t, err)
	if err := tm.resyncSlotMappingsByGroupId(ctx, 1); err == nil {
		t.Fatal("unconfirmed unsafe transition accepted")
	}
}

func TestRouteJournalIsolatesConflictingGroup(t *testing.T) {
	tm := journalTopom(t, newDiskClient(t))
	for _, gid := range []int{1, 2} {
		contextCreateGroup(t, tm, statsTestGroup(gid, fmt.Sprintf("127.0.0.1:%d", gid)))
		contextUpdateSlotMapping(t, tm, &models.SlotMapping{Id: gid, GroupId: gid})
	}
	var calls atomic.Int32
	journalProxy(t, tm, "A", func(w http.ResponseWriter, r *http.Request) {
		var slots []*models.Slot
		if err := json.NewDecoder(r.Body).Decode(&slots); err != nil || len(slots) == 0 {
			t.Error(err)
			return
		}
		v := route.Receipt{Epoch: slots[0].DispatchEpoch, Seq: slots[0].DispatchSeq, Digest: route.Digest(slots, false)}
		if calls.Add(1) == 1 {
			v.Pending = []int{1}
		}
		json.NewEncoder(w).Encode(v)
	})
	assert.MustNoError(t, tm.ResyncGroupAll())
	j := tm.routeJournal.Load()
	if len(j.Pending) != 1 || !slices.Equal(j.Pending[0].Slots, []int{1}) || j.Pending[0].Requested != 2 || !tm.pendingRoutes(1) || tm.pendingRoutes(2) || getGroup(t, tm, 2).OutOfSync {
		t.Fatalf("其他组被冲突拖住 %+v", j.Pending)
	}
	tm.mu.Lock()
	first, second := tm.checkGroupAvailable(1), tm.checkGroupAvailable(2)
	tm.mu.Unlock()
	if first == nil || second != nil {
		t.Fatalf("组级保护错误 %v %v", first, second)
	}
	assert.MustNoError(t, tm.ResyncGroup(1))
	if tm.pendingRoutes(1) || getGroup(t, tm, 1).OutOfSync {
		t.Fatal("核对后仍锁定")
	}
}

// 重发后响应丢失、进程切换或只收到旧格式 OK，都不能解除前一轮明确报告的主库冲突。
func TestRouteJournalPreservesMasterConflict(t *testing.T) {
	state := modelstest.NewState()
	tm := journalTopom(t, state.NewClient())
	for _, gid := range []int{1, 2} {
		contextCreateGroup(t, tm, statsTestGroup(gid, fmt.Sprintf("127.0.0.1:%d", gid)))
		contextUpdateSlotMapping(t, tm, &models.SlotMapping{Id: gid, GroupId: gid})
	}
	var calls atomic.Int32
	journalProxy(t, tm, "A", func(w http.ResponseWriter, r *http.Request) {
		var slots []*models.Slot
		if err := json.NewDecoder(r.Body).Decode(&slots); err != nil || len(slots) == 0 {
			t.Error("missing slots")
			return
		}
		v := route.Receipt{Epoch: slots[0].DispatchEpoch, Seq: slots[0].DispatchSeq, Digest: route.Digest(slots, false)}
		switch calls.Add(1) {
		case 1:
			v.Pending = []int{1}
		case 2:
			http.Error(w, "reply lost", http.StatusServiceUnavailable)
			return
		case 3:
			json.NewEncoder(w).Encode("OK")
			return
		}
		json.NewEncoder(w).Encode(v)
	})
	assert.MustNoError(t, tm.ResyncGroup(1))
	if !tm.masterConflict(1) {
		t.Fatal("no initial conflict")
	}
	if tm.ResyncGroupAll() == nil {
		t.Fatal("lost reply treated as success")
	}
	if !tm.masterConflict(1) || tm.masterConflict(2) {
		t.Fatal("unknown response erased or widened previous conflict")
	}
	assert.MustNoError(t, tm.Close())
	next := journalTopom(t, state.NewClient())
	if !next.masterConflict(1) || next.masterConflict(2) {
		t.Fatal("conflict lost after restart")
	}
	assert.MustNoError(t, next.ResyncGroupAll())
	if !next.masterConflict(1) || next.pendingRoutes(2) {
		t.Fatal("legacy receipt erased conflict or held other group")
	}
	assert.MustNoError(t, next.ResyncGroup(1))
	if next.masterConflict(1) || next.pendingRoutes(1) {
		t.Fatal("confirmed master still blocked")
	}
}
