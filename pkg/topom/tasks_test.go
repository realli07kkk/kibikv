package topom

import (
	stdcontext "context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/ops"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

func TestTasksAPIAndDispatch(t *testing.T) {
	cfg := *config
	cfg.TasksEnabled = true
	cfg.TasksDirectory = t.TempDir()
	cfg.HistoryEnabled = true
	s := openTopomWithConfig(t, &cfg)
	defer s.Close()
	p, c := openProxy(t)
	defer c.Shutdown()
	contextCreateProxy(t, s, p)
	if e := c.Start(); e != nil {
		t.Fatal(e)
	}
	rev := int64(0)
	if _, e := s.persistPolicy(proxy.ParameterPolicy, PolicyUpdate{Expected: &rev, Rules: json.RawMessage("[]")}); e != nil {
		t.Fatal(e)
	}
	a := newApiClient(s)
	path := a.encodeURL("/api/topom/tasks/%s", a.xauth)
	var v taskView
	if e := rpc.ApiGetJson(path, &v); e != nil || v.Status != "ready" || len(v.Proxies) != 1 {
		t.Fatal(v, e)
	}
	spec := ops.Spec{Kind: ops.Publish, Targets: []string{p.Token}, Policy: proxy.ParameterPolicy, Revision: 1, Digest: v.Policies[proxy.ParameterPolicy].Digest}
	for i, x := range []ops.Spec{spec, {Kind: ops.Probe, Targets: spec.Targets}, {Kind: ops.Health}} {
		id := "task-id-" + string(rune('a'+i))
		if e := rpc.ApiPutJson(path, ops.Change{Action: "create", Spec: &x, ID: id}, &v); e != nil {
			t.Fatal(e)
		}
		q := s.tasks.Load()
		q.Tick(time.Now().Unix() + 1)
		deadline := time.Now().Add(5 * time.Second)
		for {
			if e := rpc.ApiGetJson(path, &v); e != nil {
				t.Fatal(e)
			}
			done := false
			for _, task := range v.Tasks {
				if task.ID == id && task.State == ops.Succeeded && task.Progress == 100 && task.User == "shared-xauth" {
					done = true
				}
			}
			if done {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal(v)
			}
			time.Sleep(time.Millisecond)
		}
	}
	if st, e := c.Policy(proxy.ParameterPolicy, nil); e != nil || st.Revision != 1 || st.Digest != spec.Digest {
		t.Fatal(st, e)
	}
	spec.Revision = 2
	if e := rpc.ApiPutJson(path, ops.Change{Action: "create", ID: "stale-job", Spec: &spec}, nil); e == nil {
		t.Fatal("stale policy")
	}
	if x := s.runTask(stdcontext.Background(), spec, func(int, string) {}); x.State != ops.Failed {
		t.Fatal(x)
	}
	rev = 1
	if _, e := s.persistPolicy(proxy.ParameterPolicy, PolicyUpdate{Expected: &rev, Rules: json.RawMessage("[]")}); e != nil {
		t.Fatal(e)
	}
	spec.Revision = 1
	replay := ops.Change{Action: "create", ID: "task-id-a", Spec: &spec}
	if e := rpc.ApiPutJson(path, replay, &v); e != nil {
		t.Fatalf("新策略已生效后，同一请求应仍返回原任务 %v", e)
	}
	if len(v.Tasks) != 3 {
		t.Fatal(v.Tasks)
	}
	for _, task := range v.Tasks {
		if task.State != ops.Succeeded || task.Attempt != 1 {
			t.Fatal("重复创建不应再次执行", task)
		}
	}
	replay.ID = "other-job"
	if e := rpc.ApiPutJson(path, replay, nil); e == nil {
		t.Fatal("新任务不能沿用过期策略")
	}
	for _, b := range []string{`{"action":"create","id":"job-test","spec":{"kind":"pitr"}}`, `{"action":"create","id":"job-test","spec":{"kind":"health","secret":"a"}}`} {
		if e := rpc.ApiPutJson(path, json.RawMessage(b), nil); e == nil {
			t.Fatal("invalid action")
		}
	}
	if len(s.history.frame(time.Now()).Events) != 3 {
		t.Fatal("task notifications")
	}
}
func TestTaskObservers(t *testing.T) {
	slot := &models.SlotMapping{}
	slot.Action.State = models.ActionPending
	slot.Action.TargetId = 3
	snap := &topoSnapshot{slots: []*models.SlotMapping{slot}}
	var x slotObservation
	row, ok := x.observe(snap, 1)
	if !ok || row.Terminal {
		t.Fatal(row)
	}
	slot.Action.State = models.ActionNothing
	if r, _ := x.observe(snap, 2); r.State != ops.Review || r.ID != row.ID {
		t.Fatal(r)
	}
	slot.Action.State = models.ActionPending
	x.observe(snap, 3)
	slot.GroupId = 3
	slot.Action.State = models.ActionNothing
	if r, _ := x.observe(snap, 4); r.State != ops.Succeeded || r.Progress != 100 {
		t.Fatal(r)
	}
	p := &PitrJob{ID: "id", State: PitrStateCheckingPrereq, AofDir: "private", Error: "private", mu: new(sync.Mutex)}
	r := &RDBAnalysisJob{ID: "job", Source: "private", Status: RDBAnalysisStatusRunning, BytesRead: 5, FileSize: 10, mu: new(sync.Mutex)}
	s := &Topom{pitr: &PitrManager{jobs: map[string]*PitrJob{"id": p}}, rdbAnalysis: &RDBAnalysisManager{jobs: map[string]*RDBAnalysisJob{"job": r}}}
	rows := s.taskObservations(1)
	b, _ := json.Marshal(rows)
	if strings.Contains(string(b), "private") || len(rows) != 2 || rows[0].Progress != 50 {
		t.Fatal(string(b))
	}
}
