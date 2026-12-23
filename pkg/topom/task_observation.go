package topom

import (
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/ops"
)

type slotObservation struct {
	id    string
	since int64
	goals map[int]int
}

func (s *Topom) recordRebalance(n int) {
	if q := s.tasks.Load(); q != nil {
		now := time.Now().Unix()
		q.Record(ops.Observation{Kind: "rebalance", ID: uuid.NewString(), State: "submitted", Created: now, Updated: now, Progress: 100, Terminal: true, Detail: fmt.Sprintf("已提交 %d 个 slot，迁移结果另行核对", n)})
	}
}

// 由单个周期任务调用。按当前连续迁移窗口跟踪，只有目标归属匹配才计为完成。
func (s *slotObservation) observe(snap *topoSnapshot, now int64) (ops.Observation, bool) {
	pending, blocked := 0, 0
	for _, m := range snap.slots {
		if m == nil || m.Action.State == models.ActionNothing {
			continue
		}
		if s.goals == nil {
			s.id = uuid.NewString()
			s.since = now
			s.goals = map[int]int{}
		}
		s.goals[m.Id] = m.Action.TargetId
		pending++
		if m.Action.Blocked != "" {
			blocked++
		}
	}
	if s.goals == nil {
		return ops.Observation{}, false
	}
	done := 0
	for id, gid := range s.goals {
		if id >= 0 && id < len(snap.slots) {
			if m := snap.slots[id]; m != nil && m.Action.State == models.ActionNothing && m.GroupId == gid {
				done++
			}
		}
	}
	o := ops.Observation{Kind: "slots", ID: s.id, Created: s.since, Updated: now, State: ops.Running, Progress: 100 * done / len(s.goals), Detail: fmt.Sprintf("已确认 %d / %d，处理中 %d，阻塞 %d", done, len(s.goals), pending, blocked)}
	if pending == 0 {
		o.Terminal = true
		o.State = ops.Succeeded
		if done != len(s.goals) {
			o.State = ops.Review
		}
		*s = slotObservation{}
	}
	return o, true
}
func (s *Topom) taskObservations(now int64) []ops.Observation {
	var rows []ops.Observation
	if snap := s.topo.Load(); snap != nil {
		if row, ok := s.taskSlots.observe(snap, now); ok {
			rows = append(rows, row)
		}
	}
	if m := s.backups.Load(); m != nil {
		for _, v := range m.View(now).Sets {
			n := v.Collected
			count := v.Groups
			if v.S3 {
				n += v.Uploaded
				count *= 2
			}
			detail := fmt.Sprintf("已采集 %d / %d 组，上传 %d 组", v.Collected, v.Groups, v.Uploaded)
			if v.Fresh {
				n += v.Completed
				count += v.Groups
				detail = fmt.Sprintf("已生成快照 %d / %d 组，", v.Completed, v.Groups) + detail
			}
			if v.OnlyGroup > 0 {
				n, count = v.Completed, 1
				detail = fmt.Sprintf("Group %d · %s", v.OnlyGroup, v.Operation)
			}
			rows = append(rows, ops.Observation{Kind: "backup", ID: v.ID, State: v.State, Created: v.Created, Updated: v.Updated, Progress: 100 * n / max(1, count), Terminal: v.State != "running", Detail: detail})
		}
	}
	if m := s.rdbAnalysis; m != nil {
		m.mu.Lock()
		jobs := slices.Collect(maps.Values(m.jobs))
		m.mu.Unlock()
		for _, j := range jobs {
			j.mu.Lock()
			v := ops.Observation{Kind: "rdb", ID: j.ID, State: j.Status, Created: j.CreatedAt.Unix(), Updated: j.UpdatedAt.Unix(), Detail: fmt.Sprintf("已读取 %d 个对象", j.ObjectsRead), Terminal: j.Status != RDBAnalysisStatusQueued && j.Status != RDBAnalysisStatusRunning}
			if j.FileSize > 0 {
				v.Progress = int(100 * float64(j.BytesRead) / float64(j.FileSize))
			}
			if v.State == RDBAnalysisStatusDone {
				v.Progress = 100
			}
			j.mu.Unlock()
			rows = append(rows, v)
		}
	}
	if m := s.dataMigration; m != nil {
		for _, j := range m.List() {
			v := ops.Observation{Kind: "migration", ID: j.ID, State: j.State, Created: j.CreatedAt.Unix(), Updated: j.UpdatedAt.Unix(), Detail: fmt.Sprintf("读取 %d，写入 %d", j.Stats.ReadCount, j.Stats.WriteCount), Terminal: dataMigrationStateIsTerminal(j.State)}
			if j.Stats.RdbTotalBytes > 0 {
				v.Progress = min(99, int(100*float64(j.Stats.RdbReceivedBytes)/float64(j.Stats.RdbTotalBytes)))
				v.Detail += "，百分比按 RDB 传输量估算"
			}
			if j.State == DataMigrationStateSucceeded {
				v.Progress = 100
			}
			if j.Error == dataMigrationInterrupted {
				v.State = ops.Review
			}
			rows = append(rows, v)
		}
	}
	if m := s.pitr; m != nil {
		for _, j := range m.List() {
			n := 0
			for _, step := range j.Steps {
				if step.Status == pitrStepStatusDone || step.Status == pitrStepStatusSkipped {
					n++
				}
			}
			rows = append(rows, ops.Observation{Kind: "pitr", ID: j.ID, State: j.State, Created: j.CreatedAt.Unix(), Updated: j.UpdatedAt.Unix(), Detail: fmt.Sprintf("Group %d，步骤 %d / %d", j.GroupID, n, len(j.Steps)), Progress: n * 100 / max(1, len(j.Steps)), Terminal: pitrStateIsTerminal(j.State)})
		}
	}
	return rows
}
