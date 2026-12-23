package backup

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"time"

	"github.com/google/uuid"
)

const restoreRecord = "restore.state"

// RestoreJob 只公开计数与指纹，检查和执行不接受地址、文件名或凭据。
type RestoreJob struct {
	Coordinated bool `json:"coordinated,omitempty"`

	ID         string `json:"id"`
	SetID      string `json:"set_id"`
	Operation  string `json:"operation"`
	State      string `json:"state"`
	Error      string `json:"error,omitempty"`
	Topology   string `json:"topology_digest"`
	Manifest   string `json:"manifest_digest,omitempty"`
	Generation string `json:"generation,omitempty"`
	Created    int64  `json:"created_at"`
	Updated    int64  `json:"updated_at"`
	Groups     int    `json:"groups"`
	Checked    int    `json:"checked"`
	Completed  int    `json:"completed"`
	Keys       int64  `json:"keys"`
	Restored   int64  `json:"restored"`
	Expired    int64  `json:"expired"`
	Verified   int64  `json:"verified"`
	Libraries  int    `json:"libraries"`
	Skew       int64  `json:"skew_seconds"`
	Oldest     int64  `json:"oldest_snapshot"`
}

func (m *Manager) loadRestore() error {
	_ = m.root.Remove(restoreRecord + ".part")
	if _, e := m.root.Lstat(restoreRecord); errors.Is(e, os.ErrNotExist) {
		return nil
	}
	f, n, e := regular(m.root, restoreRecord)
	if e != nil {
		return e
	}
	defer f.Close()
	b, e := io.ReadAll(io.LimitReader(f, 65537))
	var state restoreState
	if e != nil || n > 65536 || json.Unmarshal(b, &state) != nil || !validUUID(state.ID) || !validUUID(state.SetID) || len(state.History) > maxRestoreHistory {
		return fmt.Errorf("invalid restore record")
	}
	j := state.RestoreJob
	for _, x := range state.History {
		if !x.valid() {
			return fmt.Errorf("invalid restore history")
		}
	}
	m.history = nil
	if state.Source != "" && state.Source == m.cfg.BackupRestoreSourceProduct {
		m.history = state.History
	}
	if state.Source != "" && state.Source != m.cfg.BackupRestoreSourceProduct {
		// 不能让旧预检授权另一套来源，原文件保留给旧来源重新接管时核对。
		m.restore = nil
		return nil
	}
	if j.State == "running" || j.Operation == "preflight" && j.State == "done" {
		j.State, j.Error = "review", "interrupted"
		if !m.publishRestore(j) {
			return fmt.Errorf("restore record unavailable")
		}
		return nil
	}
	m.restore = &j
	return nil
}

func validUUID(id string) bool { u, e := uuid.Parse(id); return e == nil && u.String() == id }

// 必须持有 m.mu；异步执行者拥有独立的任务副本。
func (m *Manager) publishRestore(j RestoreJob) bool {
	j.Updated = time.Now().Unix()
	state := m.restoreState(j)
	b, e := json.Marshal(state)
	if m.broken || e != nil || len(b) > 65536 || m.saveFile(restoreRecord, b) != nil {
		m.broken = true
		j.State, j.Error = "review", "storage"
	} else {
		m.history = state.History
	}
	m.restore = &j
	return !m.broken
}

func (m *Manager) StartRestore(action, id, topology, confirm string) (RestoreJob, error) {
	var j RestoreJob
	if !m.cfg.BackupRestoreEnabled || !validUUID(id) {
		return j, fmt.Errorf("invalid restore request")
	}
	if action == "stop_restore" {
		m.mu.Lock()
		defer m.mu.Unlock()
		if topology != "" || confirm != "" || m.active != "restore-"+id || m.cancel == nil || m.restore == nil || m.restore.ID != id {
			return j, fmt.Errorf("no matching restore")
		}
		m.cancel()
		return *m.restore, nil
	}
	t, e := m.hooks.Topology()
	if e != nil || !t.valid() || t.Unstable || t.digest() != topology {
		return j, fmt.Errorf("missing or changed restore target")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if e := m.readyLocked(); e != nil {
		return j, e
	}
	now := time.Now().Unix()
	j = RestoreJob{Operation: action, State: "running", Topology: topology, Created: now, Groups: len(t.Groups)}
	switch action {
	case "preflight":
		if confirm != "" {
			return RestoreJob{}, fmt.Errorf("unexpected preflight confirmation")
		}
		j.SetID = id
	case "restore":
		p := m.restore
		if !m.cfg.inWindow(time.Unix(now, 0)) {
			return RestoreJob{}, fmt.Errorf("outside restore maintenance window")
		}
		if confirm != m.product || p == nil || p.ID != id || p.Operation != "preflight" || p.State != "done" || p.Topology != topology || p.Generation == "" || p.Manifest == "" || p.Updated > now || now-p.Updated > 600 {
			return RestoreJob{}, fmt.Errorf("fresh preflight and exact target confirmation required")
		}
		j.SetID, j.Manifest, j.Generation = p.SetID, p.Manifest, p.Generation
	default:
		return RestoreJob{}, fmt.Errorf("unknown restore action")
	}
	u, e := uuid.NewRandom()
	if e != nil {
		return RestoreJob{}, fmt.Errorf("unable to allocate restore ID")
	}
	j.ID = u.String()
	m.interruptPruneLocked()
	if !m.publishRestore(j) {
		return RestoreJob{}, fmt.Errorf("restore record unavailable")
	}
	ctx, cancel := context.WithTimeout(context.Background(), m.cfg.BackupMaintenanceTimeout.Duration())
	m.active, m.cancel = "restore-"+j.ID, cancel
	initial := *m.restore
	m.wg.Go(func() {
		defer cancel()
		status := m.runRestore(ctx, t, &j)
		j.State, j.Error = "done", status
		if status != "" {
			j.State = "failed"
		}
		if ctx.Err() != nil {
			j.State, j.Error = "review", "interrupted"
		}
		m.mu.Lock()
		m.publishRestore(j)
		final := *m.restore
		m.active, m.cancel = "", nil
		m.mu.Unlock()
		if m.hooks.Notify != nil {
			m.hooks.Notify(Summary{ID: final.ID, Operation: action, State: final.State, Error: final.Error})
		}
	})
	return initial, nil
}

// 源归档只读打开。不要复用 Open 的启动修复、清理和过期逻辑。
func (m *Manager) runRestore(ctx context.Context, t Topology, j *RestoreJob) string {
	src, e := os.OpenRoot(m.cfg.BackupRestoreSourceDirectory)
	if e != nil {
		return "archive"
	}
	defer src.Close()
	source := m.cfg.BackupRestoreSourceProduct
	dir := fmt.Sprintf("%x", sha256.Sum256([]byte(source)))
	if st, e := src.Lstat(dir); e != nil || !st.IsDir() {
		return "archive"
	}
	root, e := src.OpenRoot(dir)
	if e != nil {
		return "archive"
	}
	defer root.Close()
	f, n, e := regular(root, j.SetID+".json")
	if e != nil {
		return "manifest"
	}
	b, e := io.ReadAll(io.LimitReader(f, maxMetadata+1))
	f.Close()
	var set Set
	hash := fmt.Sprintf("%x", sha256.Sum256(b))
	if e != nil || n > maxMetadata || int64(len(b)) != n || json.Unmarshal(b, &set) != nil || set.ID != j.SetID || set.Product != source ||
		set.State != "done" || set.Changed || set.Topology.Unstable || !set.Topology.valid() || set.OnlyGroup != 0 || len(set.Files) != len(t.Groups) ||
		len(set.Topology.Groups) != len(t.Groups) || !slices.Equal(set.Topology.Slots, t.Slots) || j.Manifest != "" && j.Manifest != hash {
		return "manifest"
	}
	j.Manifest = hash
	set.recalc()
	if set.Coordinated || set.SnapshotWindow != nil || set.Operation == "coordinated" || m.cfg.BackupRestoreRequireCoordinated {
		if !set.validCoordination() {
			return "coordination"
		}
		j.Coordinated = true
	}
	if set.Skew == nil || set.Collected != len(t.Groups) || set.Bytes > m.cfg.BackupMaxBytes.Int64() {
		return "incomplete"
	}
	j.Skew = *set.Skew
	occupied := make(map[string]bool)
	groups := make(map[int]bool)
	for _, g := range set.Topology.Groups {
		occupied[g.Primary] = true
		for _, addr := range g.Replicas {
			occupied[addr] = true
		}
	}
	var total int64
	for i, file := range set.Files {
		g, old := t.Groups[i], set.Topology.Groups[i]
		if old.ID != g.ID || old.Primary == "" || g.Primary == "" || len(g.Replicas) > 0 || occupied[g.Primary] {
			return "isolation"
		}
		occupied[g.Primary] = true
		groups[g.ID] = true
		if file.Snapshot > time.Now().Unix()+60 {
			return "snapshot_time"
		}
		if file.Group != g.ID || file.Error != "" || file.OffSlot != 0 || file.Size < 18 || file.Size > m.cfg.BackupMaxFileBytes.Int64() ||
			file.Size > m.cfg.BackupMaxBytes.Int64()-total || len(file.SHA256) != 64 || file.Format != "VALKEY081" || !file.CRC || file.Snapshot <= 0 || file.Keys < 0 {
			return "incomplete"
		}
		total += file.Size
		if j.Oldest == 0 || file.Snapshot < j.Oldest {
			j.Oldest = file.Snapshot
		}
	}
	for _, gid := range t.Slots {
		if !groups[gid] {
			return "ownership"
		}
	}
	a := &Archive{Target: t, files: set.Files, source: &Manager{root: root, hooks: m.hooks}, id: set.ID}
	return m.hooks.Restore(ctx, a, j, func() bool {
		if ctx.Err() != nil {
			return false
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		return !m.stopped && m.publishRestore(*j)
	})
}

// InRestoreWindow 窗口结束后不再开始下一组。已写入的数据仍完成持久化与检查。
func (o Options) InRestoreWindow(now time.Time) bool {
	return o.BackupRestoreEnabled && o.inWindow(now)
}
