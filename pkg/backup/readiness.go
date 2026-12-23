package backup

import (
	"slices"
	"time"
)

// Readiness 区分各组最近文件、同一套可供预检的归档和目标侧已执行的恢复。
// 均为目录证据，不在采样路径上读取 RDB、访问对象存储或执行预检。
type Readiness struct {
	Sampled        int64            `json:"sampled_unix"`
	Groups         int              `json:"groups"`
	Fresh          int              `json:"fresh"`
	TopologyStable bool             `json:"topology_stable"`
	Point          *RecoveryPoint   `json:"point,omitempty"`
	Drills         []RestoreOutcome `json:"drills,omitempty"`
	PITR           string           `json:"pitr,omitempty"`
}

type RecoveryPoint struct {
	ID          string `json:"id"`
	Oldest      int64  `json:"oldest_snapshot"`
	Age         int64  `json:"age_seconds"`
	Skew        int64  `json:"skew_seconds"`
	Coordinated bool   `json:"coordinated"`
	Remote      bool   `json:"remote_manifest"`
	Readback    int64  `json:"readback_at,omitempty"`
}

// 选最旧一组时间尽量新的同一套归档。组号相同但角色、成员或 slot 改变也须重新核对。
func (d *Readiness) consider(s *Set, t Topology) {
	if !d.TopologyStable || !s.completeArchive() || len(s.Files) != len(t.Groups) ||
		len(s.Topology.Groups) != len(t.Groups) || s.Changed || s.Skew == nil || s.State != "done" {
		return
	}
	var oldest int64
	for i, g := range t.Groups {
		f, prev := s.Files[i], s.Topology.Groups[i]
		if g.ID != f.Group || g.ID != prev.ID || g.Primary == "" || g.Primary != prev.Primary || !slices.Equal(g.Replicas, prev.Replicas) ||
			f.Error != "" || f.Snapshot <= 0 || f.Snapshot > d.Sampled+60 || f.Snapshot > f.Collected+60 || s.S3 && !f.Uploaded {
			return
		}
		if oldest == 0 || f.Snapshot < oldest {
			oldest = f.Snapshot
		}
	}
	if q := d.Point; q != nil && (q.Oldest > oldest || q.Oldest == oldest && q.ID >= s.ID) {
		return
	}
	if !slices.Equal(t.Slots, s.Topology.Slots) || !s.restoreCandidate() {
		return
	}
	point := &RecoveryPoint{ID: s.ID, Oldest: oldest, Age: max(0, d.Sampled-oldest), Skew: *s.Skew, Coordinated: s.Coordinated, Remote: s.S3 && s.Manifest}
	// Verified 也会在归档结束时写入，只有完整 verify 才代表独立回读。
	if s.Operation == "verify" && s.Verified > 0 && s.Verified <= d.Sampled {
		point.Readback = s.Verified
	}
	d.Point = point
}

const maxRestoreHistory = 20

// RestoreOutcome 只保存实际恢复任务的结果。预检、查看、清空页面均不能模拟一次演练。
type RestoreOutcome struct {
	ID          string `json:"id"`
	SetID       string `json:"set_id"`
	State       string `json:"state"`
	Finished    int64  `json:"finished_at"`
	Duration    int64  `json:"duration_seconds"`
	Groups      int    `json:"groups"`
	Completed   int    `json:"completed"`
	Verified    int64  `json:"verified"`
	Expired     int64  `json:"expired"`
	Coordinated bool   `json:"coordinated"`
}

func (x RestoreOutcome) valid() bool {
	return validUUID(x.ID) && validUUID(x.SetID) && x.Finished > 0 && x.Duration >= 0 && x.Groups > 0 &&
		x.Completed >= 0 && x.Completed <= x.Groups && x.Verified >= 0 && x.Expired >= 0 &&
		(x.State == "review" || x.State == "failed" || x.State == "done" && x.Completed == x.Groups)
}

// 兼容旧版顶层任务字段，任务和历史使用同一次临时文件替换。
// 来源改变时不借用另一套源产品的恢复结论。
type restoreState struct {
	RestoreJob
	Source  string           `json:"source_product,omitempty"`
	History []RestoreOutcome `json:"history,omitempty"`
}

func (m *Manager) restoreState(j RestoreJob) restoreState {
	state := restoreState{RestoreJob: j, Source: m.cfg.BackupRestoreSourceProduct, History: m.history}
	if j.Operation != "restore" || j.State == "running" {
		return state
	}
	outcome := RestoreOutcome{ID: j.ID, SetID: j.SetID, State: j.State, Finished: j.Updated, Duration: max(0, j.Updated-j.Created),
		Groups: j.Groups, Completed: j.Completed, Verified: j.Verified, Expired: j.Expired, Coordinated: j.Coordinated}
	if !outcome.valid() {
		return state
	}
	state.History = make([]RestoreOutcome, 1, maxRestoreHistory)
	state.History[0] = outcome
	for _, prev := range m.history {
		if prev.ID != j.ID {
			state.History = append(state.History, prev)
		}
		if len(state.History) == maxRestoreHistory {
			break
		}
	}
	return state
}

// LastDrillAge 只在当前来源有已完成的目标端恢复时返回样本。
func (d *Readiness) LastDrillAge() (time.Duration, bool) {
	for _, x := range d.Drills {
		if x.State == "done" && x.Finished <= d.Sampled && x.valid() {
			return time.Duration(d.Sampled-x.Finished) * time.Second, true
		}
	}
	return 0, false
}
