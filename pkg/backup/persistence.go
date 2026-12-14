package backup

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"
)

// 只记录来自受控命令的计数和时间，不保存原始 INFO 或后端错误文本。
type Persistence struct {
	PauseRemainingMS int64  `json:"pause_remaining_ms,omitempty"`
	PausedOffset     string `json:"paused_offset,omitempty"`

	Generation   string `json:"generation,omitempty"`
	Status       string `json:"status"`
	Accepted     bool   `json:"accepted"`
	Start        int64  `json:"started_at,omitempty"`
	Finished     int64  `json:"finished_at,omitempty"`
	PreviousSave int64  `json:"previous_save,omitempty"`
	LastSave     int64  `json:"last_save,omitempty"`
	Before       int64  `json:"before"`
	After        int64  `json:"after"`
}

var maintenanceZone = time.FixedZone("UTC+8", 8*3600)

func windowBounds(raw string) (int, int, bool) {
	a, b, ok := strings.Cut(raw, "-")
	start, e := time.Parse("15:04", a)
	end, e2 := time.Parse("15:04", b)
	if !ok || len(a) != 5 || len(b) != 5 || e != nil || e2 != nil || start.Equal(end) {
		return 0, 0, false
	}
	return start.Hour()*60 + start.Minute(), end.Hour()*60 + end.Minute(), true
}
func validWindow(raw string) bool {
	_, _, ok := windowBounds(raw)
	return raw == "" || ok
}
func (c Options) inWindow(now time.Time) bool {
	if c.BackupMaintenanceWindow == "" {
		return true
	}
	start, end, ok := windowBounds(c.BackupMaintenanceWindow)
	if !ok {
		return false
	}
	local := now.In(maintenanceZone)
	v := local.Hour()*60 + local.Minute()
	if start < end {
		return v >= start && v < end
	}
	return v >= start || v < end
}

func (m *Manager) StartPersistence(action string, group int, topology, confirm string) (Summary, error) {
	want := strings.ToUpper(action)
	if action == "coordinated" {
		want = "PAUSE-WRITES"
	}
	if topology == "" || confirm != want || (action != "bgsave" && !snapshotOperation(action) && action != "rewrite") {
		return Summary{}, fmt.Errorf("invalid persistence operation or confirmation")
	}
	return m.startCollection(action, group, topology, false)
}
func (m *Manager) validatePersistence(action string, gid int, expected string, scheduled bool, t Topology) error {
	if m.hooks.Persist == nil || action == "rewrite" && !m.cfg.BackupRewriteEnabled || action != "rewrite" && !m.cfg.BackupSnapshotEnabled {
		return fmt.Errorf("persistence operation disabled")
	}
	if t.Unstable || !scheduled && expected != t.digest() {
		return fmt.Errorf("unstable or changed topology")
	}
	if !m.cfg.inWindow(time.Now()) {
		return fmt.Errorf("outside maintenance window")
	}
	if action == "coordinated" {
		if scheduled || !m.cfg.BackupCoordinatedEnabled || m.hooks.Coordinate == nil || m.hooks.ConfirmFresh == nil || len(t.Groups) > m.cfg.BackupCoordinatedMaxGroups || !assigned(t) {
			return fmt.Errorf("coordinated snapshot disabled, group limit exceeded or incomplete slot ownership")
		}
	}
	if snapshotOperation(action) {
		if gid != 0 {
			return fmt.Errorf("snapshot requires all groups")
		}
		if m.cfg.BackupMaxBytes.Int64() <= 0 {
			return fmt.Errorf("invalid storage budget")
		}
		used := int64(0)
		for _, set := range m.sets {
			used += set.Bytes
		}
		if used >= m.cfg.BackupMaxBytes.Int64() {
			return fmt.Errorf("backup storage budget exhausted")
		}
	} else if gid <= 0 {
		return fmt.Errorf("select one group for maintenance")
	}
	found := false
	addresses := map[string]bool{}
	for _, g := range t.Groups {
		if gid != 0 && g.ID != gid {
			continue
		}
		if g.Primary == "" || addresses[g.Primary] {
			return fmt.Errorf("invalid persistence target")
		}
		addresses[g.Primary] = true
		found = true
	}
	if !found {
		return fmt.Errorf("no matching group")
	}
	return nil
}

// 使用有界批次，写盘和状态发布仅在调度协程执行。运行中断后不会重发已接受的命令。
func (m *Manager) persist(ctx context.Context, s *Set) bool {
	digest := s.Topology.digest()
	ready := func() bool {
		if ctx.Err() != nil || !m.cfg.inWindow(time.Now()) {
			return false
		}
		now, e := m.hooks.Topology()
		return e == nil && !now.Unstable && now.digest() == digest
	}
	if s.Operation == "coordinated" {
		return m.persistCoordinated(ctx, s, ready)
	}
	indices := make([]int, 0, len(s.Files))
	for i, g := range s.Topology.Groups {
		if s.OnlyGroup == 0 || g.ID == s.OnlyGroup {
			indices = append(indices, i)
		}
	}
	for len(indices) > 0 && ctx.Err() == nil {
		n := min(len(indices), m.cfg.BackupMaintenanceParallel)
		batch := indices[:n]
		indices = indices[n:]
		for _, i := range batch {
			s.Files[i].Persistence = &Persistence{Status: "checking"}
		}
		if !m.progress(s) {
			return false
		}
		results := make([]Persistence, n)
		var wg sync.WaitGroup
		for j, i := range batch {
			wg.Go(func() {
				if !ready() {
					results[j].Status = "not_started"
					return
				}
				op, cancel := context.WithTimeout(ctx, m.cfg.BackupMaintenanceTimeout.Duration())
				defer cancel()
				results[j] = m.hooks.Persist(op, s.Operation, s.Topology.Groups[i], ready)
			})
		}
		wg.Wait()
		for j, i := range batch {
			s.Files[i].Persistence = &results[j]
			if results[j].Status != "ok" {
				s.Files[i].Error = "persistence"
			}
		}
		if !m.progress(s) {
			return false
		}
	}
	return true
}

func (m *Manager) finishMaintenance(ctx context.Context, s *Set) {
	current, e := m.hooks.Topology()
	s.Changed = e != nil || current.digest() != s.Topology.digest()
	switch {
	case ctx.Err() != nil:
		s.State, s.Error = "canceled", "canceled"
	case s.Changed:
		s.State, s.Error = "failed", "topology"
	case s.Completed != 1:
		s.State, s.Error = "failed", "persistence"
	default:
		s.State = "done"
		s.Verified = time.Now().Unix()
	}
	m.progress(s)
}

func (p *Persistence) matches(snapshot int64) bool {
	return p != nil && p.Status == "ok" && p.Start > 0 && snapshot >= p.Start && snapshot <= p.LastSave && snapshot > p.PreviousSave
}
