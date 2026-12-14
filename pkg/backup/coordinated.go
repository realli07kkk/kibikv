package backup

import (
	"context"
	"strconv"
)

// SnapshotWindow 只标记全部主库在共同暂停写入期间完成 fork 确认的批次。
// 时间来自编排者，耗时用单调时钟计算，不能用不同主机的 LASTSAVE 相减代替。
type SnapshotWindow struct {
	StartMS   int64  `json:"start_ms"`
	PauseMS   int64  `json:"pause_ms"`
	ElapsedMS int64  `json:"elapsed_ms"`
	Topology  string `json:"topology_digest"`
}

func snapshotOperation(action string) bool {
	return action == "snapshot" || action == "coordinated"
}

func assigned(t Topology) bool {
	if !t.valid() || t.Unstable {
		return false
	}
	ids := make(map[int]bool, len(t.Groups))
	for _, g := range t.Groups {
		ids[g.ID] = g.Primary != ""
	}
	for _, id := range t.Slots {
		if !ids[id] {
			return false
		}
	}
	return true
}

func (s *Set) validCoordination() bool {
	w := s.SnapshotWindow
	if !s.Coordinated || !s.Fresh || s.Changed || s.Scheduled || s.OnlyGroup != 0 || w == nil || w.Topology != s.Topology.digest() ||
		!assigned(s.Topology) || len(s.Files) != len(s.Topology.Groups) || len(s.Files) > 64 ||
		w.StartMS <= 0 || w.StartMS/1000 < s.Created || w.PauseMS < 1000 || w.PauseMS > 30000 || w.ElapsedMS < 0 || w.ElapsedMS >= w.PauseMS {
		return false
	}
	seen := map[string]bool{}
	for i, f := range s.Files {
		p := f.Persistence
		if f.Group != s.Topology.Groups[i].ID || f.Error != "" || f.OffSlot != 0 || !f.CRC || f.Format != "VALKEY081" || len(f.SHA256) != 64 ||
			!p.matches(f.Snapshot) || !p.Accepted || p.Before < 0 || p.After != p.Before+1 || p.PauseRemainingMS <= 0 ||
			p.PauseRemainingMS > w.PauseMS || p.Generation == "" || seen[p.Generation] {
			return false
		}
		if _, e := strconv.ParseUint(p.PausedOffset, 10, 63); e != nil {
			return false
		}
		seen[p.Generation] = true
	}
	return true
}

func (m *Manager) persistCoordinated(ctx context.Context, s *Set, ready func() bool) bool {
	for i := range s.Files {
		s.Files[i].Persistence = &Persistence{Status: "checking"}
	}
	if !m.progress(s) {
		return false
	}
	op, cancel := context.WithTimeout(ctx, m.cfg.BackupMaintenanceTimeout.Duration())
	defer cancel()
	pause := m.cfg.BackupCoordinatedPause.Duration()
	receipts, window, status := m.hooks.Coordinate(op, s.Topology, pause, ready)
	if len(receipts) != len(s.Files) || window == nil || window.PauseMS != pause.Milliseconds() {
		if status == "" {
			status = "coordination"
		}
	}
	for i := range s.Files {
		if i < len(receipts) {
			s.Files[i].Persistence = &receipts[i]
		}
		if s.Files[i].Persistence.Status != "ok" {
			s.Files[i].Error = "persistence"
			if status == "" {
				status = "coordination"
			}
		}
	}
	if status != "" || op.Err() != nil {
		s.State, s.Error = "failed", status
		if op.Err() != nil {
			s.Error = "timeout"
		}
		if ctx.Err() != nil {
			s.State, s.Error = "canceled", "canceled"
		}
		m.progress(s)
		return false
	}
	window.Topology = s.Topology.digest()
	s.SnapshotWindow = window
	return m.progress(s)
}
