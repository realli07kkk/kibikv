package backup

import (
	"cmp"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/realli07kkk/kibikv/pkg/models"
)

const maxSets = 512

type Manager struct {
	cfg             Options
	hooks           Hooks
	product         string
	root            *os.Root
	mu              sync.Mutex
	sets            map[string]*Set
	active          string
	cancel          context.CancelFunc
	cancelPrune     context.CancelFunc
	stopped, broken bool
	wg              sync.WaitGroup
	lastCleanup     int64
	restore         *RestoreJob
	history         []RestoreOutcome
}

func Open(cfg Options, product string, h Hooks) (*Manager, error) {
	if cfg.BackupRestoreEnabled && (cfg.BackupRestoreSourceProduct == product || h.Restore == nil) || !cfg.BackupEnabled || cfg.Validate() != nil || models.ValidateProduct(product) != nil || h.Topology == nil || h.Slot == nil {
		return nil, fmt.Errorf("invalid backup settings")
	}
	dir := filepath.Join(cfg.BackupDirectory, fmt.Sprintf("%x", sha256.Sum256([]byte(product))))
	if e := os.MkdirAll(dir, 0700); e != nil {
		return nil, fmt.Errorf("backup directory unavailable")
	}
	root, e := os.OpenRoot(dir)
	if e != nil {
		return nil, fmt.Errorf("backup directory unavailable")
	}
	m := &Manager{cfg: cfg, product: product, root: root, hooks: h, sets: map[string]*Set{}}
	if m.load() != nil || m.loadRestore() != nil {
		root.Close()
		return nil, fmt.Errorf("backup catalog unavailable")
	}
	return m, nil
}

func (m *Manager) Close() {
	m.mu.Lock()
	m.stopped = true
	if m.cancel != nil {
		m.cancel()
	}
	m.interruptPruneLocked()
	m.mu.Unlock()
	m.wg.Wait()
	m.root.Close()
}
func (m *Manager) nextLocked() int64 {
	if m.cfg.BackupInterval == 0 {
		return 0
	}
	var recent int64
	for _, s := range m.sets {
		if s.Scheduled {
			recent = max(recent, s.Created)
		}
	}
	if recent == 0 {
		return 1
	}
	return recent + int64(m.cfg.BackupInterval.Duration().Seconds())
}

func (m *Manager) View(now int64) View {
	topo, topoErr := m.hooks.Topology()
	available := m.hooks.Remote != nil
	if d := m.cfg.BackupSourceDirectory; d != "" {
		st, e := os.Stat(d)
		available = e == nil && st.IsDir()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.cfg
	v := View{Enabled: true, Source: "remote", S3: c.BackupS3ConfigFile != "", Active: m.active, Interval: int64(c.BackupInterval.Duration().Seconds()),
		Next: m.nextLocked(), Retention: c.BackupRetentionDays, StaleAfter: int64(c.BackupStaleAfter.Duration().Seconds()), Budget: c.BackupMaxBytes.Int64()}
	d := &Readiness{Sampled: now, Groups: len(topo.Groups), TopologyStable: topoErr == nil && !m.broken && !m.stopped && assigned(topo)}
	v.Readiness = d
	if c.BackupRestoreEnabled {
		d.Drills = slices.Clone(m.history)
		v.RestoreEnabled, v.RestoreProduct, v.TargetProduct = true, c.BackupRestoreSourceProduct, m.product
		if m.restore != nil {
			job := *m.restore
			v.Restore = &job
		}
	}
	v.SnapshotEnabled = c.BackupSnapshotEnabled && m.hooks.Persist != nil
	v.CoordinatedEnabled = v.SnapshotEnabled && c.BackupCoordinatedEnabled && m.hooks.Coordinate != nil && m.hooks.ConfirmFresh != nil
	v.CoordinatedMaxGroups = c.BackupCoordinatedMaxGroups
	v.PauseMS = c.BackupCoordinatedPause.Duration().Milliseconds()
	v.RequireCoordinated = c.BackupRestoreRequireCoordinated
	v.RewriteEnabled = c.BackupRewriteEnabled && m.hooks.Persist != nil
	v.ScheduledSnapshot = c.BackupScheduledSnapshot
	v.Window, v.Parallel = c.BackupMaintenanceWindow, c.BackupMaintenanceParallel
	v.Topology = topo.digest()
	v.InWindow = c.inWindow(time.Unix(now, 0))
	if v.SnapshotEnabled || v.RewriteEnabled {
		v.Targets = topo.Groups
	}
	if c.BackupSourceDirectory != "" {
		v.Source = "directory"
	}
	switch {
	case m.stopped || m.broken:
		v.Issue = "storage"
	case !available:
		v.Issue = "source"
	case !topo.valid():
		v.Issue = "topology"
	case len(m.sets) >= maxSets:
		v.Issue = "catalog_full"
	default:
		v.Available = true
	}
	latest := map[int]File{}
	latestID := map[int]string{}
	for _, s := range m.sets {
		d.consider(s, topo)
		v.Sets = append(v.Sets, s.Summary)
		v.Used += s.Bytes
		for _, f := range s.Files {
			if f.Error == "" && f.SHA256 != "" && (f.Collected > latest[f.Group].Collected || f.Collected == latest[f.Group].Collected && s.ID > latestID[f.Group]) {
				latestID[f.Group] = s.ID
				latest[f.Group] = f
			}
		}
	}
	slices.SortFunc(v.Sets, func(a, b Summary) int { return cmp.Compare(b.ID, a.ID) })
	for _, g := range topo.Groups {
		f := latest[g.ID]
		switch {
		case f.Collected == 0:
			v.Missing = append(v.Missing, g.ID)
		case f.Snapshot <= 0 || f.Snapshot > f.Collected+60 || f.Snapshot > now+60:
			v.Unknown = append(v.Unknown, g.ID)
		case now-f.Snapshot > v.StaleAfter:
			v.Stale = append(v.Stale, g.ID)
		default:
			d.Fresh++
		}
	}
	return v
}

func (m *Manager) Detail(id string) (*Set, error) {
	m.mu.Lock()
	item := m.sets[id]
	m.mu.Unlock()
	if item == nil {
		return nil, fmt.Errorf("backup set not found")
	}
	s := item.clone()
	topo, _ := m.hooks.Topology()
	s.Issues = s.preflight(topo, time.Now().Unix(), int64(m.cfg.BackupStaleAfter.Duration().Seconds()))
	return s, nil
}

// 发布的是不可变副本，网络、解析和校验均在锁外完成。目录落盘失败后停止继续派发。
func (m *Manager) publishLocked(s *Set) bool {
	s.recalc()
	s.Revision++
	s.Updated = time.Now().Unix()
	if m.broken || m.save(s) != nil {
		m.broken = true
		s.State = "review"
		s.Error = "storage"
	}
	m.sets[s.ID] = s.clone()
	return !m.broken
}
func (m *Manager) progress(s *Set) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.publishLocked(s)
}
func (m *Manager) launchLocked(s *Set) (Summary, error) {
	m.interruptPruneLocked()
	s.State = "running"
	s.Error = ""
	if !m.publishLocked(s) {
		return Summary{}, fmt.Errorf("unable to persist backup catalog")
	}
	var used int64
	for _, v := range m.sets {
		used += v.Bytes
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.active = s.ID
	m.cancel = cancel
	initial := s.Summary
	m.wg.Go(func() {
		defer cancel()
		m.execute(ctx, s, m.cfg.BackupMaxBytes.Int64()-used)
		m.mu.Lock()
		m.active = ""
		m.cancel = nil
		m.mu.Unlock()
		if m.hooks.Notify != nil {
			m.hooks.Notify(s.Summary)
		}
	})
	return initial, nil
}
func (m *Manager) readyLocked() error {
	if m.broken || m.stopped {
		return fmt.Errorf("backup storage unavailable")
	}
	if m.active != "" {
		return fmt.Errorf("another backup operation is active")
	}
	return nil
}
func (m *Manager) Collect(scheduled bool) (Summary, error) {
	if scheduled && m.cfg.BackupScheduledSnapshot {
		return m.startCollection("snapshot", 0, "", true)
	}
	return m.startCollection("collect", 0, "", scheduled)
}
func (m *Manager) startCollection(action string, gid int, expected string, scheduled bool) (Summary, error) {
	topo, e := m.hooks.Topology()
	if e != nil || !topo.valid() {
		return Summary{}, fmt.Errorf("no current groups for backup")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if e = m.readyLocked(); e != nil {
		return Summary{}, e
	}
	if len(m.sets) >= maxSets {
		return Summary{}, fmt.Errorf("backup catalog full")
	}
	now := time.Now().Unix()
	if scheduled && (m.nextLocked() == 0 || m.nextLocked() > now) {
		return Summary{}, fmt.Errorf("backup not due")
	}
	if action != "collect" {
		if err := m.validatePersistence(action, gid, expected, scheduled, topo); err != nil {
			return Summary{}, err
		}
	}
	source := "directory"
	if gid > 0 {
		source = "maintenance"
	} else if m.cfg.BackupSourceDirectory == "" {
		if m.hooks.Remote == nil {
			return Summary{}, fmt.Errorf("RDB export source unavailable")
		}
		source = "remote"
	}
	id, e := uuid.NewV7()
	if e != nil {
		return Summary{}, fmt.Errorf("could not generate backup id")
	}
	s := &Set{Summary: Summary{ID: id.String(), Created: now, Scheduled: scheduled, Source: source, Operation: action, Fresh: snapshotOperation(action), Coordinated: action == "coordinated", OnlyGroup: gid, S3: gid == 0 && m.cfg.BackupS3ConfigFile != ""}, Product: m.product, Topology: topo}
	for _, g := range topo.Groups {
		s.Files = append(s.Files, File{Group: g.ID})
	}
	return m.launchLocked(s)
}

func (m *Manager) Run(op, id string, revision int64) (Summary, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	old := m.sets[id]
	if old == nil || old.Revision != revision {
		return Summary{}, fmt.Errorf("backup set changed, refresh first")
	}
	if op == "cancel" {
		if m.active != id || m.cancel == nil {
			return Summary{}, fmt.Errorf("backup is not running")
		}
		m.cancel()
		return old.Summary, nil
	}
	if e := m.readyLocked(); e != nil {
		return Summary{}, e
	}
	if old.OnlyGroup > 0 {
		return Summary{}, fmt.Errorf("no archive for maintenance operation")
	}
	s := old.clone()
	s.Operation = op
	switch op {
	case "upload":
		if m.cfg.BackupS3ConfigFile == "" || s.Bytes == 0 {
			return Summary{}, fmt.Errorf("S3 or local backup unavailable")
		}
		s.S3 = true
	case "verify":
	default:
		return Summary{}, fmt.Errorf("invalid backup operation")
	}
	return m.launchLocked(s)
}

func (m *Manager) Tick(now int64) {
	m.mu.Lock()
	if m.readyLocked() != nil || m.cancelPrune != nil {
		m.mu.Unlock()
		return
	}
	if m.lastCleanup == 0 || now-m.lastCleanup >= 300 {
		m.checkFilesLocked()
		if !m.broken {
			m.pruneLocked(now)
		}
		m.lastCleanup = now
	}
	next := m.nextLocked()
	m.mu.Unlock()
	if next > 0 && now >= next {
		_, _ = m.Collect(true)
	}
}

// 每次保留期清理前先检查本机文件，防止外部移走新副本后删除仅存的旧副本。
func (m *Manager) checkFilesLocked() {
	for _, s := range m.sets {
		var next *Set
		for i, f := range s.Files {
			if f.SHA256 == "" || f.Error != "" {
				continue
			}
			st, e := m.root.Lstat(dataFile(s.ID, f.Group))
			if e != nil && !os.IsNotExist(e) {
				// 目录访问失败时无法判断文件状态，不能据此淘汰所有副本。
				m.broken = true
				return
			}
			if e == nil && st.Mode().IsRegular() && st.Size() == f.Size {
				continue
			}
			if next == nil {
				next = s.clone()
			}
			next.Files[i].Error = "corrupt"
			next.Error = "corrupt"
			next.State = "failed"
		}
		if next != nil && !m.publishLocked(next) {
			return
		}
	}
}

func (s *Set) pendingUpload() bool {
	if !s.S3 || s.Manifest || s.Bytes == 0 {
		return false
	}
	// 完整集还需上传清单。部分集逐组判断，已上传的组可能恰好缺失本地文件。
	return s.Collected == s.Groups || slices.ContainsFunc(s.Files, func(f File) bool {
		return f.SHA256 != "" && f.Error == "" && !f.Uploaded
	})
}

func (m *Manager) interruptPruneLocked() {
	if m.cancelPrune != nil {
		m.cancelPrune()
	}
}

func (s *Set) completeArchive() bool {
	// State 是最近一次操作的结果。取消复核不撤销此前成功的完整归档。
	return s.OnlyGroup == 0 && s.Groups > 0 && s.Collected == s.Groups && (!s.S3 || s.Manifest) &&
		(s.State == "done" || s.State == "canceled" && s.Verified > 0)
}

// 仅用归档自身的证据排除已知无法隔离恢复的备份集，不依赖当前线上拓扑。
// 通过此检查不替代实际恢复前对源文件、环境和目标的预检。
func (s *Set) restoreCandidate() bool {
	if s.State != "done" || s.Changed || s.Skew == nil || !assigned(s.Topology) {
		return false
	}
	if (s.Coordinated || s.SnapshotWindow != nil || s.Operation == "coordinated") && !s.validCoordination() {
		return false
	}
	for _, f := range s.Files {
		if f.OffSlot != 0 || f.Format != "VALKEY081" || !f.CRC || len(f.SHA256) != 64 || f.Size < 18 || f.Keys < 0 {
			return false
		}
	}
	return true
}

// 进入与返回时持有 m.mu。大文件在锁外读，前台任务和关停均可取消清理。
func (m *Manager) verifyReplacementLocked(s *Set) bool {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m.cancelPrune = cancel
	m.wg.Add(1)
	defer m.wg.Done()
	m.mu.Unlock()
	checked := m.checkReplacement(ctx, s)
	m.mu.Lock()
	m.cancelPrune = nil
	return m.acceptReplacementLocked(ctx, s, checked)
}

func (m *Manager) acceptReplacementLocked(ctx context.Context, s *Set, checked replacementCheck) bool {
	if ctx.Err() != nil || m.stopped || m.broken || m.active != "" || m.sets[s.ID] != s {
		return false
	}
	if checked.catalog == nil || !m.unchanged(s.ID+".json", checked.catalog) {
		// 清单已经与内存不符，停止派发，不能用内存旧值覆盖磁盘现场。
		m.broken = true
		m.publishLocked(s.clone())
		return false
	}
	if bad := len(checked.files); bad < len(s.Files) {
		next := s.clone()
		next.Files[bad].Error = "corrupt"
		next.State, next.Error = "failed", "corrupt"
		m.publishLocked(next)
		return false
	}
	// 后一组可能耗时很长。返回后重新核对已读文件仍然对应相同的目录项。
	for i, before := range checked.files {
		if !m.unchanged(dataFile(s.ID, s.Files[i].Group), before) {
			return false
		}
	}
	return true
}

// 保留最近的完整集以及最近通过恢复基本检查的完整集。只有本轮确实
// 要删除旧完整集时才重读替代集，避免每次巡检都对全量归档计算哈希。
func (m *Manager) pruneLocked(now int64) {
	var keep, candidate string
	for id, s := range m.sets {
		if s.completeArchive() {
			keep = max(keep, id)
			if id > candidate && s.restoreCandidate() {
				candidate = id
			}
		}
	}
	if candidate == "" {
		candidate = keep
	}
	var expired []string
	var verify bool
	cutoff := now - int64(m.cfg.BackupRetentionDays)*86400
	for id, s := range m.sets {
		if id == keep || id == candidate || s.Created >= cutoff || s.State == "review" || s.pendingUpload() {
			continue
		}
		expired = append(expired, id)
		verify = verify || s.completeArchive()
	}
	if verify && !m.verifyReplacementLocked(m.sets[candidate]) {
		return
	}
	for _, id := range expired {
		s := m.sets[id]
		for _, f := range s.Files {
			if e := m.root.Remove(dataFile(id, f.Group)); e != nil && !os.IsNotExist(e) {
				m.broken = true
				return
			}
		}
		if e := m.root.Remove(id + ".json"); e != nil {
			m.broken = true
			return
		}
		delete(m.sets, id)
	}
}
