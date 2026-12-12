package topom

import (
	"bufio"
	"bytes"
	stdcontext "context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/realli07kkk/kibikv/pkg/migration"
	"github.com/realli07kkk/kibikv/pkg/shake/commands"
	"github.com/realli07kkk/kibikv/pkg/utils/httpx"
)

type migrationInspection struct {
	id     string
	cancel stdcontext.CancelFunc
	done   chan struct{}
}

func (m *DataMigrationManager) beginInspection(ctx stdcontext.Context, id string, timeout time.Duration) (stdcontext.Context, func(*migration.CheckResult), error) {
	if m.closed || !m.enabled {
		return nil, nil, fmt.Errorf("migration checks unavailable")
	}
	if m.inspection != nil {
		return nil, nil, fmt.Errorf("another migration inspection is running")
	}
	if e := m.binExecutable(); e != nil {
		return nil, nil, e
	}
	ctx, cancel := stdcontext.WithTimeout(ctx, timeout)
	job := &migrationInspection{id: id, cancel: cancel, done: make(chan struct{})}
	m.inspection = job
	return ctx, func(result *migration.CheckResult) {
		cancel()
		m.mu.Lock()
		if result != nil {
			m.tasks[id].check = result
		}
		m.inspection = nil
		close(job.done)
		m.mu.Unlock()
	}, nil
}

func loadMigrationCheck(dir string) *migration.CheckResult {
	path := filepath.Join(dir, "check.json")
	st, e := os.Lstat(path)
	if e != nil || !st.Mode().IsRegular() || st.Size() > 1<<20 {
		return nil
	}
	data, e := os.ReadFile(path)
	v := new(migration.CheckResult)
	if e != nil || json.Unmarshal(data, v) != nil {
		return nil
	}
	if v.State == "running" {
		v.State = "review"
		v.Error = "interrupted"
	}
	return v
}
func saveMigrationCheck(dir string, v *migration.CheckResult) error {
	b, e := json.Marshal(v)
	if e != nil || len(b) > 1<<20 {
		return fmt.Errorf("invalid check report")
	}
	f, e := os.CreateTemp(dir, ".check-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	if _, e = f.Write(b); e == nil {
		e = f.Sync()
	}
	if cerr := f.Close(); e == nil {
		e = cerr
	}
	if e != nil {
		return e
	}
	return os.Rename(f.Name(), filepath.Join(dir, "check.json"))
}

// 检查进程只能接收 --inspect 参数。旧版 worker 无该参数时直接失败，不会进入迁移流程。
func (m *DataMigrationManager) inspect(ctx stdcontext.Context, mode, dir string, in migration.CheckInput, onProgress func(*migration.CheckResult)) *migration.CheckResult {
	now := time.Now().Unix()
	failed := func() *migration.CheckResult {
		v := &migration.CheckResult{State: "failed", Phase: mode, Started: now, Updated: time.Now().Unix(), Error: "worker"}
		if ctx.Err() == stdcontext.Canceled {
			v.State = "canceled"
			v.Error = "canceled"
		}
		if ctx.Err() == stdcontext.DeadlineExceeded {
			v.Error = "timeout"
		}
		return v
	}
	data, e := json.Marshal(in)
	if e != nil {
		return failed()
	}
	cmd := exec.CommandContext(ctx, m.shakeBin, "--inspect="+mode)
	cmd.Dir = dir
	cmd.Stdin = bytes.NewReader(data)
	stdout, e := cmd.StdoutPipe()
	if e != nil || cmd.Start() != nil {
		return failed()
	}
	reader := bufio.NewScanner(stdout)
	reader.Buffer(make([]byte, 4096), 1<<20)
	var result *migration.CheckResult
	for reader.Scan() {
		v := new(migration.CheckResult)
		if json.Unmarshal(reader.Bytes(), v) != nil || result != nil {
			_ = cmd.Process.Kill()
			break
		}
		if v.State == "running" {
			if onProgress != nil {
				onProgress(v)
			}
		} else {
			result = v
		}
	}
	if reader.Err() != nil {
		_ = cmd.Process.Kill()
	}
	if e := cmd.Wait(); e != nil || ctx.Err() != nil || result == nil || reader.Err() != nil {
		return failed()
	}
	return result
}

func (m *DataMigrationManager) precheck(parent stdcontext.Context, q *DataMigrationCreateRequest) (*migration.CheckResult, error) {
	spec, e := m.buildSpec(q)
	if e != nil {
		return nil, e
	}
	spec.ID = "preflight"
	if e = spec.Validate(); e != nil {
		return nil, e
	}
	m.mu.Lock()
	ctx, done, e := m.beginInspection(parent, "", 45*time.Second)
	m.mu.Unlock()
	if e != nil {
		return nil, e
	}
	defer done(nil)
	return m.inspect(ctx, "preflight", "", migration.CheckInput{Spec: *spec}, nil), nil
}

// 按原有 JSON 契约比较。空过滤切片与 nil 经 omitempty 落盘后等价。
func sameMigrationInputs(spec *migration.Spec, j *DataMigrationJob) bool {
	view := func(a, b migration.EndpointView, f migration.Filter) []byte {
		raw, _ := json.Marshal([]any{a, b, f})
		return raw
	}
	return spec.ID == j.ID && spec.Mode == j.Mode && bytes.Equal(view(spec.Source.View(), spec.Target.View(), spec.Filter), view(j.Source, j.Target, j.Filter))
}

func (m *DataMigrationManager) verification(id, action string, options migration.CheckOptions) (*migration.CheckResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t := m.tasks[id]
	if t == nil {
		return nil, fmt.Errorf("migration task not found")
	}
	if action == "get" {
		if t.check == nil {
			return &migration.CheckResult{State: "none"}, nil
		}
		return t.check, nil
	}
	if action == "cancel" {
		if m.inspection == nil || m.inspection.id != id {
			return nil, fmt.Errorf("no running check for this task")
		}
		m.inspection.cancel()
		return t.check, nil
	}
	if action != "start" || options.Validate() != nil {
		return nil, fmt.Errorf("invalid verification action or limits")
	}
	j := t.snapshot()
	spec, e := migration.LoadSpec(filepath.Join(j.Dir, migration.SpecFileName))
	if e != nil || !sameMigrationInputs(spec, j) {
		return nil, fmt.Errorf("missing or changed migration specification")
	}
	checkTask := &dataMigrationTask{spec: spec, currentSource: t.currentSource, currentTarget: t.currentTarget}
	if m.topologyChanged(checkTask) {
		return nil, fmt.Errorf("migration topology has changed")
	}
	ctx, done, e := m.beginInspection(stdcontext.Background(), id, 24*time.Hour)
	if e != nil {
		return nil, e
	}
	spec.ParentPID = os.Getpid()
	now := time.Now().Unix()
	t.check = &migration.CheckResult{State: "running", Phase: "preflight", Started: now, Updated: now}
	if e = saveMigrationCheck(j.Dir, t.check); e != nil {
		m.inspection.cancel()
		close(m.inspection.done)
		m.inspection = nil
		t.check = &migration.CheckResult{State: "failed", Error: "storage"}
		return nil, fmt.Errorf("cannot store verification report")
	}
	go func() {
		v := m.inspect(ctx, "verify", j.Dir, migration.CheckInput{Spec: *spec, Options: options}, func(p *migration.CheckResult) {
			m.mu.Lock()
			t.check = p
			m.mu.Unlock()
		})
		v.AfterFinish = j.FinishedAt != nil && dataMigrationStateIsTerminal(j.State)
		if v.State == "equal" && m.topologyChanged(checkTask) {
			v.State = "review"
			v.Error = "topology"
		}
		if e := saveMigrationCheck(j.Dir, v); e != nil {
			v.State = "review"
			v.Error = "storage"
		}
		if m.topom != nil && v.State != "equal" && v.State != "canceled" {
			m.topom.recordEvent("migration_check", "migration/"+id, v.State)
		}
		done(v)
	}()
	return t.check, nil
}

func (a *apiServer) checkManager(w http.ResponseWriter, r *http.Request) *DataMigrationManager {
	w.Header().Set("Cache-Control", "no-store")
	if e := a.verifyXAuth(r); e != nil {
		a.writeError(w, e)
		return nil
	}
	m, e := a.dataMigrationManager()
	if e != nil {
		a.writeError(w, e)
		return nil
	}
	return m
}

func (a *apiServer) DataMigrationCommands(w http.ResponseWriter, r *http.Request) {
	if a.checkManager(w, r) != nil {
		a.writeJSON(w, commands.Catalog())
	}
}

func (a *apiServer) DataMigrationPreflight(w http.ResponseWriter, r *http.Request) {
	m := a.checkManager(w, r)
	if m == nil {
		return
	}
	var q DataMigrationCreateRequest
	// 与已有创建请求保持一致，未设置的可选 shards 会被编码成 null。
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	d.DisallowUnknownFields()
	if d.Decode(&q) != nil || d.Decode(new(any)) != io.EOF {
		a.writeError(w, fmt.Errorf("invalid migration preview"))
		return
	}
	v, e := m.precheck(r.Context(), &q)
	if e != nil {
		a.writeError(w, e)
		return
	}
	a.writeJSON(w, v)
}
func (a *apiServer) DataMigrationCheck(w http.ResponseWriter, r *http.Request) {
	m := a.checkManager(w, r)
	if m == nil {
		return
	}
	var q struct {
		Action string `json:"action"`
		migration.CheckOptions
	}
	if r.Method == http.MethodPut {
		b, e := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
		if e != nil || httpx.DecodeStrictJSON(b, &q) != nil || q.Action == "get" {
			a.writeError(w, fmt.Errorf("invalid verification request"))
			return
		}
	} else {
		q.Action = "get"
	}
	v, e := m.verification(r.PathValue("id"), q.Action, q.CheckOptions)
	if e != nil {
		a.writeError(w, e)
		return
	}
	a.writeJSON(w, v)
}
