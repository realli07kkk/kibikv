package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/internal/oteltest"
	"github.com/realli07kkk/kibikv/pkg/ops"
	"github.com/realli07kkk/kibikv/pkg/telemetry"
	"github.com/realli07kkk/kibikv/pkg/topom"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

func TestSharedShutdownStartingRuntime(t *testing.T) {
	starting := new(topom.Topom)
	online := new(topom.Topom)
	n := &CoreNode{clusters: map[string]*ClusterRuntime{"starting": {starting: starting}, "online": {topom: online}}}
	n.beginShutdown()
	if !starting.IsClosed() || !online.IsClosed() || n.clusters["starting"].topom != nil || n.clusters["starting"].handler != nil {
		t.Fatal("starting instance still eligible or published")
	}
}

func TestSharedShutdownNoRepublish(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	n := &CoreNode{listener: l}
	n.routing.Store(true)
	n.catalog.high.Store(9)
	n.close()
	if n.catalog.publish(context.Background(), 9, func() { n.routing.Store(true) }) || n.routing.Load() {
		t.Fatal("late directory completion reopened routing")
	}
	for _, path := range []string{"/health/ready", "/clusters/example/health/leader", "/api/v1/clusters", "/clusters/example/api/topom/tasks"} {
		w := httptest.NewRecorder()
		n.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != 503 {
			t.Errorf("after shutdown %s gave %d", path, w.Code)
		}
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(n.close)
	}
	wg.Wait()
}

func nodeSnapshot(t *testing.T, collect func(*telemetry.Snapshot)) *oteltest.Receiver {
	t.Helper()
	r := oteltest.Start(t)
	p, err := telemetry.Open("core", "", collect)
	mustNode(t, err)
	p.Close()
	r.Close()
	return r
}

func checkCoreCounter(t *testing.T, r *oteltest.Receiver, m string, expected map[string]int64) {
	t.Helper()
	seen := map[string]int64{}
	for _, point := range r.Metrics["kibikv_core_"+m].GetSum().GetDataPoints() {
		for _, attr := range point.Attributes {
			if attr.Key == "result" {
				v := attr.Value.GetStringValue()
				if _, dup := seen[v]; dup {
					t.Fatalf("%s repeated result %s", m, v)
				}
				seen[v] = point.GetAsInt()
			}
		}
	}
	for k, v := range expected {
		if got, ok := seen[k]; !ok || got != v {
			t.Fatalf("%s %s got %d present=%t want %d", m, k, got, ok, v)
		}
	}
}

func checkCoreGauge(t *testing.T, r *oteltest.Receiver, m string, want float64) {
	t.Helper()
	points := r.Metrics["kibikv_core_"+m].GetGauge().GetDataPoints()
	if len(points) != 1 || points[0].GetAsDouble() != want {
		t.Fatalf("%s expected %g, got %v", m, want, points)
	}
}

func TestSharedShutdownWithPendingDelivery(t *testing.T) {
	var sent atomic.Int32
	received := make(chan struct{}, 2)
	release := make(chan struct{})
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent.Add(1)
		select {
		case received <- struct{}{}:
		default:
		}
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer sink.Close()
	defer close(release)
	f := newHA(t, 1, func(_ *haFixture, s *clusterSpec) {
		s.HA.TaskChannel = "receiver"
		addWorkConfig(t, s, fmt.Sprintf("alerts_enabled=true\n[[alert_channels]]\nname='receiver'\ntype='webhook'\nurl=%q\n", sink.URL))
	})
	n, err := newCoreNode(f.manifest, f.a)
	mustNode(t, err)
	defer n.close()
	paused, resume := make(chan struct{}), make(chan struct{})
	var once sync.Once
	releaseStop := func() { once.Do(func() { close(resume) }) }
	defer releaseStop()
	var steps []string
	n.shutdownStep = func(phase string) {
		steps = append(steps, phase)
		if phase == "admission_closed" {
			close(paused)
			<-resume
		}
	}
	mustNode(t, n.startAll())
	server := &http.Server{Handler: n}
	go server.Serve(n.listener)
	defer server.Close()
	term := f.ready(t, 0, 0)
	ctrl := n.clusters[term.Name].election
	old := ctrl.current.Load()
	path := "/api/topom/tasks/" + rpc.NewXAuth(term.Name)
	id := operationID(t)
	body := `{"action":"create","id":"shutdown-task","notify":true,"spec":{"kind":"health"}}`
	f.request(t, 0, "a", "PUT", path, id, body, 200)
	select {
	case <-received:
	case <-time.After(10 * time.Second):
		t.Fatal("notification did not start")
	}
	for range 2 {
		r := nodeSnapshot(t, ctrl.collect)
		checkCoreCounter(t, r, "task_transitions_total", map[string]int64{"claimed": 1, "submitted": 2, "finished": 1})
		checkCoreGauge(t, r, "task_deliveries_pending", 1)
	}
	// 后续启动的接班进程不继承本次测试的临时采集端。
	t.Setenv("KIBIKV_OTEL_ENABLED", "false")
	done := make(chan error, 1)
	go func() { done <- n.shutdownHTTP(server) }()
	select {
	case <-paused:
	case <-time.After(3 * time.Second):
		t.Fatal("failed to close admission")
	}
	initial := n.shutdownAt
	f.request(t, 0, "a", "PUT", path, operationID(t), body, 503)
	if old.ready() || old.valid() || old.ctx.Err() == nil {
		t.Fatal("old authority survived shutdown")
	}
	if ticket, _, err := old.claimTask(0); ticket != nil || err == nil {
		t.Fatal("old owner admitted task")
	}
	if n.retryStopped("must-not-open") != context.Canceled {
		t.Fatal("reload passed admission")
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(n.enableRouting)
	}
	wg.Wait()
	if n.routing.Load() {
		t.Fatal("refresh restored admission")
	}
	releaseStop()
	mustNode(t, <-done)
	for range 4 {
		wg.Go(n.close)
	}
	wg.Wait()
	if !n.shutdownAt.Equal(initial) || !slices.Equal(steps, []string{"admission_closed", "http_closed", "resources_closed"}) {
		t.Fatal("shutdown order or deadline changed", steps)
	}
	f.start(t, "b")
	next := f.ready(t, 0, term.Epoch)
	if next.NodeID != "b" {
		t.Fatal("old candidate returned")
	}
	f.request(t, 0, next.NodeID, "GET", "/api/v1/operations/"+id, "", "", 200)
	w := awaitTask(t, f.elections[0], func(w *ops.Shared) bool {
		for _, entry := range w.Runs {
			if entry.Notification != nil && entry.Notification.State == ops.Unknown {
				return true
			}
		}
		return false
	})
	if len(w.Runs) != 1 || sent.Load() != 1 || !w.Busy() {
		t.Fatal("old work was replayed or forgotten")
	}
	f.checkPendingDowngrade(t, id, false)
}

func TestSharedShutdownHTTPDeadline(t *testing.T) {
	n := &CoreNode{}
	var steps []string
	n.shutdownStep = func(phase string) { steps = append(steps, phase) }
	n.beginShutdown()
	// 已消耗的预算不能因再次请求停止重置。使用持有中的真实 HTTP 调用。
	n.shutdownAt = time.Now().Add(-11 * time.Second)
	hold := make(chan struct{})
	started := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { close(started); <-hold }))
	defer srv.Close()
	defer close(hold)
	go func() {
		resp, err := srv.Client().Get(srv.URL)
		if err == nil {
			resp.Body.Close()
		}
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("handler not reached")
	}
	if err := n.shutdownHTTP(srv.Config); err != context.DeadlineExceeded || !slices.Equal(steps, []string{"admission_closed", "http_unconfirmed"}) {
		t.Fatal("deadline not conserved", steps, err)
	}
}

// HTTP 可以比集群收尾等待更久。用真实锁和 gate 把清理推迟到排空截止之后，
// 确认本地已经撤权，不再新发释放事务。旧锁由原租约自然到期。
func TestSharedShutdownReleaseDeadline(t *testing.T) {
	f := newHA(t, 1, func(_ *haFixture, s *clusterSpec) { s.HA.Drain = 1; s.HA.TTL = 9 })
	n, err := newCoreNode(f.manifest, f.a)
	mustNode(t, err)
	defer n.close()
	mustNode(t, n.startAll())
	server := &http.Server{Handler: n}
	go server.Serve(n.listener)
	defer server.Close()
	term := f.ready(t, 0, 0)
	ctrl := n.clusters[term.Name].election
	owner := ctrl.current.Load()
	if owner == nil || !owner.enter(t.Context()) {
		t.Fatal("cannot freeze active owner")
	}
	var once sync.Once
	release := func() { once.Do(owner.leave) }
	defer release()
	n.beginShutdown()
	if owner.valid() || owner.ready() {
		t.Fatal("shutdown did not revoke local owner")
	}
	select {
	case <-ctrl.done:
		t.Fatal("cleanup skipped gate")
	case <-time.After(time.Until(n.shutdownAt.Add(3100 * time.Millisecond))):
	}
	before, err := f.elections[0].Observe(t.Context())
	mustNode(t, err)
	if before.Term != term {
		t.Fatal("original lease expired or released while gate held")
	}
	release()
	select {
	case <-ctrl.done:
	case <-time.After(2 * time.Second):
		t.Fatal("cleanup did not return")
	}
	after, err := f.elections[0].Observe(t.Context())
	mustNode(t, err)
	if after.Term != term {
		t.Fatal("shutdown issued a release after cluster deadline")
	}
}
