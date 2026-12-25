// Package ops 管理单个 Core 持锁期的有界运维队列，不保存任意命令或凭据。
package ops

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/realli07kkk/kibikv/internal/identifier"
	"github.com/realli07kkk/kibikv/pkg/utils/localstate"
)

const (
	Queued    = "queued"
	Running   = "running"
	Canceling = "canceling"
	Review    = "review"
	Canceled  = "canceled"
	Failed    = "failed"
	Succeeded = "succeeded"
	Closed    = "closed"

	Health  = "health"
	Balance = "rebalance-preview"
	Probe   = "proxy-probe"
	Publish = "policy-sync"
	Rollout = "proxy-rollout"

	maxJobs     = 256
	maxLog      = 48
	maxAttempts = 8
)

type Spec struct {
	Kind     string   `json:"kind"`
	At       int64    `json:"at,omitempty"`
	Retries  int      `json:"retries,omitempty"`
	Targets  []string `json:"targets,omitempty"`
	Policy   string   `json:"policy,omitempty"`
	Revision int64    `json:"revision,omitempty"`
	Digest   string   `json:"digest,omitempty"`
	Plan     string   `json:"plan_digest,omitempty"`
}
type Change struct {
	Action  string `json:"action"`
	ID      string `json:"id"`
	Version int    `json:"version,omitempty"`
	Spec    *Spec  `json:"spec,omitempty"`
}
type Entry struct {
	At      int64  `json:"at"`
	Message string `json:"message"`
}
type Task struct {
	Spec
	ID       string  `json:"id"`
	User     string  `json:"user"`
	Version  int     `json:"version"`
	State    string  `json:"state"`
	Created  int64   `json:"created"`
	Updated  int64   `json:"updated"`
	Due      int64   `json:"due"`
	Attempt  int     `json:"attempt"`
	Recorded bool    `json:"recorded,omitempty"`
	Progress int     `json:"progress"`
	Log      []Entry `json:"log"`
}
type Snapshot struct {
	Status   string        `json:"status"`
	Limit    int           `json:"limit"`
	Tasks    []Task        `json:"tasks"`
	Observed []Observation `json:"observed"`
}
type Result struct {
	State, Message string
}
type Report func(int, string)
type Runner func(context.Context, Spec, Report) Result
type Notify func(kind, id, state string)
type state struct {
	Binding  *queueBinding `json:"binding,omitempty"`
	Tasks    map[string]Task
	Observed map[string]Observation
}
type Queue struct {
	owner           *OwnerKey
	mu              sync.Mutex
	wg              sync.WaitGroup
	file            localstate.File
	data            state
	limit           int
	cancels         map[string]context.CancelFunc
	runner          Runner
	notify          Notify
	record          func(Task) error
	broken, stopped bool
}

var idRE = identifier.MustCompile(8, 64, "[a-zA-Z0-9_-]+")
var targetRE = identifier.MustCompile(1, 96, "[a-zA-Z0-9_.:-]+")
var digestRE = regexp.MustCompile("^[a-f0-9]{64}$")

func (s Spec) valid() bool {
	if s.Kind != Rollout && s.Plan != "" {
		return false
	}
	if s.Retries < 0 || s.Retries > 3 || s.At < 0 || len(s.Targets) > 128 {
		return false
	}
	for i, t := range s.Targets {
		if !targetRE.MatchString(t) || slices.Contains(s.Targets[:i], t) {
			return false
		}
	}
	switch s.Kind {
	case Health, Balance:
		if len(s.Targets) != 0 {
			return false
		}
	case Probe:
		if len(s.Targets) == 0 {
			return false
		}
	case Rollout:
		return s.Retries == 0 && len(s.Targets) > 0 && len(s.Targets) <= 8 && digestRE.MatchString(s.Plan) && digestRE.MatchString(s.Digest) && s.Policy == "" && s.Revision == 0
	case Publish:
		return s.Retries == 0 && len(s.Targets) > 0 && targetRE.MatchString(s.Policy) && s.Revision > 0 && digestRE.MatchString(s.Digest)
	default:
		return false
	}
	return s.Policy == "" && s.Revision == 0 && s.Digest == ""
}

func (t *Task) note(now int64, msg string) {
	t.Updated = now
	t.Version++
	if len(t.Log) >= maxLog {
		t.Log = t.Log[len(t.Log)-maxLog+1:]
	}
	t.Log = append(slices.Clip(t.Log), Entry{At: now, Message: msg})
}
func active(s string) bool { return s == Queued || s == Running || s == Canceling || s == Review }

func Open(dir, product string, limit int, runner Runner, notify Notify) (*Queue, error) {
	return openQueue(dir, product, limit, runner, notify, nil)
}
func openQueue(dir, product string, limit int, runner Runner, notify Notify, owner *OwnerKey) (*Queue, error) {
	if limit < 1 || limit > 8 || runner == nil {
		return nil, fmt.Errorf("invalid queue settings")
	}
	f, e := localstate.Open(dir, product, "tasks.json", 12<<20)
	if e != nil {
		return nil, e
	}
	q := &Queue{owner: owner, file: f, limit: limit, cancels: map[string]context.CancelFunc{}, runner: runner, notify: notify,
		data: state{Tasks: map[string]Task{}, Observed: map[string]Observation{}}}
	exists, e := f.Read(&q.data)
	if e != nil {
		return nil, e
	}
	if exists && !q.data.belongs(owner) {
		return nil, fmt.Errorf("unverified queue owner")
	}
	if q.data.Tasks == nil || q.data.Observed == nil || len(q.data.Tasks) > maxJobs || len(q.data.Observed) > maxJobs {
		return nil, fmt.Errorf("invalid task store")
	}
	now := time.Now().Unix()
	for id, t := range q.data.Tasks {
		if id != t.ID || !idRE.MatchString(id) || !t.Spec.valid() || t.Version < 1 || t.Attempt < 0 || t.Attempt > maxAttempts || (t.State == Queued && t.Attempt == maxAttempts) || len(t.Log) > maxLog || !slices.Contains([]string{Running, Queued, Canceling, Review, Failed, Succeeded, Canceled, Closed}, t.State) {
			return nil, fmt.Errorf("invalid task")
		}
		if t.State == Running || t.State == Canceling {
			t.State = Review
			t.note(now, "Core 已重启，需核对执行结果")
			q.data.Tasks[id] = t
		}
	}
	for k, o := range q.data.Observed {
		if !o.Terminal {
			o.State = Review
			o.Terminal = true
			q.data.Observed[k] = o
		}
	}
	if e = q.write(q.data); e != nil {
		return nil, e
	}
	return q, nil
}
func (q *Queue) save(next state) error {
	if q.broken || q.write(next) != nil {
		q.broken = true
		return fmt.Errorf("task storage unavailable")
	}
	q.data = next
	return nil
}
func (q *Queue) event(kind, id, state string) {
	if q.notify != nil {
		q.notify(kind, id, state)
	}
}
func (q *Queue) replace(t Task) error {
	next := q.data
	next.Tasks = maps.Clone(next.Tasks)
	if _, ok := next.Tasks[t.ID]; !ok && len(next.Tasks) >= maxJobs {
		var last Task
		for _, other := range next.Tasks {
			if !active(other.State) && (last.ID == "" || other.Updated < last.Updated) {
				last = other
			}
		}
		if last.ID == "" {
			return fmt.Errorf("task queue full")
		}
		delete(next.Tasks, last.ID)
	}
	if q.record != nil && (t.Kind == Publish || t.Kind == Rollout) {
		if old, ok := q.data.Tasks[t.ID]; !ok || old.State != t.State || old.Attempt != t.Attempt {
			if err := q.record(t); err != nil {
				// 取消信号不能因协调器不可达而被拦下。此前的在途标记仍会保留。
				if t.State != Canceling && t.State != Canceled {
					return err
				}
			} else {
				// 旧 tasks.json 可在首次启动时补登记。已登记任务缺失证据则不得自动重放。
				t.Recorded = true
			}
		}
	}
	next.Tasks[t.ID] = t
	if e := q.save(next); e != nil {
		return e
	}
	if !active(t.State) || t.State == Review {
		q.event(t.Kind, t.ID, t.State)
	}
	return nil
}
func (q *Queue) Apply(c Change, user string, now int64) error {
	return q.ApplyChecked(c, user, now, nil)
}

// ApplyChecked 只在首次创建时核对当前拓扑、版本或升级清单。已受理的请求
// 只与原任务比较，避免完成后的版本变化使相同请求重试失败。
func (q *Queue) ApplyChecked(c Change, user string, now int64, check func(Spec) error) error {
	if len(user) > 256 || user == "" || !idRE.MatchString(c.ID) {
		return fmt.Errorf("invalid task or queue unavailable")
	}
	if c.Action == "create" && (c.Version != 0 || c.Spec == nil || !c.Spec.valid() || c.Spec.At > now+30*86400) {
		return fmt.Errorf("invalid task specification")
	}
	var checkErr error
	q.mu.Lock()
	if _, exists := q.data.Tasks[c.ID]; !exists && c.Action == "create" && check != nil && !q.stopped && !q.broken {
		// 预检可能访问多台 Proxy，不持有队列锁。返回后重新检查任务和队列状态。
		q.mu.Unlock()
		checkErr = check(*c.Spec)
		q.mu.Lock()
	}
	defer q.mu.Unlock()
	if q.stopped || q.broken {
		return fmt.Errorf("invalid task or queue unavailable")
	}
	t, exists := q.data.Tasks[c.ID]
	if c.Action == "create" {
		spec := *c.Spec
		// 空列表经 omitempty 落盘再加载会变成 nil，二者表示相同的目标范围。
		if len(spec.Targets) == 0 {
			spec.Targets = nil
		}
		if exists {
			if t.User == user && reflect.DeepEqual(t.Spec, spec) {
				return nil
			}
			return fmt.Errorf("task id conflict")
		}
		if checkErr != nil {
			return checkErr
		}
		t = Task{ID: c.ID, Spec: spec, State: Queued, User: user, Created: now, Due: max(now, spec.At)}
		t.Targets = slices.Clone(t.Targets)
		t.note(now, "已排队")
		return q.replace(t)
	}
	if !exists || c.Spec != nil || t.Version != c.Version {
		return fmt.Errorf("task changed, refresh first")
	}
	var cancel context.CancelFunc
	switch c.Action {
	case "cancel":
		switch t.State {
		case Queued:
			t.State = Canceled
		case Running:
			t.State = Canceling
			cancel = q.cancels[t.ID]
		default:
			return fmt.Errorf("not cancellable")
		}
		t.note(now, user+" 请求取消")
	case "retry":
		if t.Kind == Rollout || t.State != Failed || t.Attempt >= maxAttempts {
			return fmt.Errorf("cannot retry")
		}
		t.State = Queued
		t.Progress = 0
		t.Due = now
		t.note(now, user+" 手动重试")
	case "ack":
		if t.State != Review {
			return fmt.Errorf("task not in review")
		}
		t.State = Closed
		t.note(now, user+" 已人工核对并归档")
	default:
		return fmt.Errorf("unknown task operation")
	}
	if e := q.replace(t); e != nil {
		return e
	}
	if cancel != nil {
		cancel()
	}
	return nil
}

// 同一类诊断串行执行，同一台 Proxy 的探测与补发也互斥。待核对的补发仍锁住补发目标。
func (q *Queue) conflict(t Task) bool {
	for _, a := range q.data.Tasks {
		if a.State == Review {
			if (a.Kind != Publish && a.Kind != Rollout) || (t.Kind != Publish && t.Kind != Rollout) {
				continue
			}
		} else if a.State != Running && a.State != Canceling {
			continue
		}
		if conflictTargets(a.Kind, a.Targets, t) {
			return true
		}
	}
	return false
}

// 同一集群最多一批升级，其他任务检查实际目标是否交叠。
func conflictTargets(kind string, targets []string, t Task) bool {
	if kind == t.Kind && (kind == Rollout || len(targets) == 0) {
		return true
	}
	for _, id := range t.Targets {
		if slices.Contains(targets, id) {
			return true
		}
	}
	return false
}
func order(a, b Task) int {
	if d := cmp.Compare(a.Due, b.Due); d != 0 {
		return d
	}
	return cmp.Compare(a.ID, b.ID)
}
func (q *Queue) Tick(now int64) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.stopped || q.broken || len(q.cancels) >= q.limit {
		return
	}
	var pending []Task
	for _, t := range q.data.Tasks {
		if t.State == Queued && t.Due <= now {
			pending = append(pending, t)
		}
	}
	slices.SortFunc(pending, order)
	for _, t := range pending {
		if q.conflict(t) {
			continue
		}
		t.State = Running
		t.Attempt++
		t.Progress = 0
		t.note(now, fmt.Sprintf("开始第 %d 次执行", t.Attempt))
		// 先持久化运行态，落盘失败时绝不启动操作。
		switch q.replace(t) {
		case nil:
		case ErrTargetBusy:
			continue
		case ErrIntentMismatch:
			// 旧目录中的排队项已失去执行资格。只更新本地文件，不覆盖其他锁版本下的回执。
			held := q.data.Tasks[t.ID]
			held.State = Review
			held.note(now, "本机任务与接管记录不一致，未启动。请核对原任务和目标状态")
			next := q.data
			next.Tasks = maps.Clone(next.Tasks)
			next.Tasks[t.ID] = held
			if q.save(next) != nil {
				return
			}
			q.event(held.Kind, held.ID, held.State)
			continue
		default:
			return
		}
		timeout := 5 * time.Minute
		if t.Kind == Rollout {
			timeout = 2 * time.Hour
		}
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		q.cancels[t.ID] = cancel
		q.wg.Go(func() { q.execute(ctx, t) })
		if len(q.cancels) >= q.limit {
			return
		}
	}
}

func (q *Queue) progress(id string, p int, msg string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	t := q.data.Tasks[id]
	if t.State != Running && t.State != Canceling {
		return
	}
	t.Progress = max(t.Progress, min(99, p))
	t.note(time.Now().Unix(), msg)
	// 升级在每个外部动作前留下持久记录。存储失败立刻取消，执行器须在调用前再检查上下文。
	if t.Kind == Rollout {
		if q.replace(t) != nil {
			q.cancels[id]()
		}
		return
	}
	// 进度供实时轮询，最终状态一次性落盘，避免每个目标触发 fsync。
	q.data.Tasks[id] = t
}
func (q *Queue) execute(ctx context.Context, job Task) {
	result := Result{Review, "执行异常，需核对结果"}
	func() {
		defer func() { _ = recover() }()
		result = q.runner(context.WithValue(ctx, executionKey{}, job.ID), job.Spec, func(p int, m string) { q.progress(job.ID, p, m) })
	}()
	q.mu.Lock()
	defer q.mu.Unlock()
	id := job.ID
	defer delete(q.cancels, id)
	defer q.cancels[id]()
	now := time.Now().Unix()
	t := q.data.Tasks[id]
	switch result.State {
	case Succeeded:
		t.State = Succeeded
		t.Progress = 100
	case Canceled, Failed:
		t.State = Failed
		if t0 := q.data.Tasks[id]; t0.State == Canceling {
			t.State = Canceled
		} else if q.stopped {
			t.State = Review
		}
	default:
		t.State = Review
	}
	t.note(now, result.Message)
	if t.State == Failed && t.Attempt <= t.Retries {
		t.State = Queued
		t.Due = now + int64(5<<(t.Attempt-1))
		t.note(now, "已安排重试")
	}
	if q.replace(t) != nil {
		t.State = Review
		t.note(now, "写入结果失败，暂停调度并等待核对")
		q.data.Tasks[id] = t
		q.event(t.Kind, id, Review)
	}
}
func (q *Queue) Stop() {
	q.mu.Lock()
	q.stopped = true
	for _, cancel := range q.cancels {
		cancel()
	}
	q.mu.Unlock()
	q.wg.Wait()
}

func (q *Queue) Snapshot() Snapshot {
	q.mu.Lock()
	defer q.mu.Unlock()
	s := Snapshot{Status: "ready", Limit: q.limit, Tasks: []Task{}, Observed: []Observation{}}
	if q.broken {
		s.Status = "storage_error"
	} else if q.stopped {
		s.Status = "stopped"
	}
	for _, t := range q.data.Tasks {
		t.Log = slices.Clone(t.Log)
		t.Targets = slices.Clone(t.Targets)
		s.Tasks = append(s.Tasks, t)
	}
	slices.SortFunc(s.Tasks, func(a, b Task) int {
		if n := cmp.Compare(b.Updated, a.Updated); n != 0 {
			return n
		}
		return cmp.Compare(b.ID, a.ID)
	})
	for _, o := range q.data.Observed {
		s.Observed = append(s.Observed, o)
	}
	slices.SortFunc(s.Observed, func(a, b Observation) int {
		if n := cmp.Compare(b.Updated, a.Updated); n != 0 {
			return n
		}
		return cmp.Compare(b.ID, a.ID)
	})
	return s
}
