package topom

import (
	"fmt"

	"github.com/realli07kkk/kibikv/pkg/ops"
	"github.com/realli07kkk/kibikv/pkg/utils/log"
)

// jobs.json 仍是本机详细记录。协调器只接收脱敏后的目标指纹、进程和有限的进度证据。
// worker 的终止只证明进程已退出，不能证明所有数据已经写到目标或允许切流。
func (m *DataMigrationManager) recordWorker(j *DataMigrationJob, reason string) error {
	if m.topom == nil {
		return nil
	}
	return m.topom.updateOperation(j.ID, ops.Migration, func(r *ops.Operation) error {
		if r.Version == 0 {
			if j.State != DataMigrationStatePending {
				return fmt.Errorf("migration intent missing")
			}
			r.Digest = rolloutHash(j.Mode, j.Source, j.Target, j.RestoreBehavior, j.EmptyDBBeforeSync)
		} else if r.Epoch != m.topom.lockRevision.Load() || j.State == DataMigrationStatePending {
			return fmt.Errorf("migration ownership changed")
		}
		r.Stage, r.State, r.Outcome = j.State, ops.Running, ops.Unknown
		if j.PID > 0 {
			r.WorkerPID = j.PID
		}
		r.Reads, r.Writes = j.Stats.ReadCount, j.Stats.WriteCount
		r.StopReason = reason
		switch {
		case reason == "not_started":
			r.State, r.Outcome = ops.Failed, ops.NotSent
		case j.State == DataMigrationStateSucceeded:
			r.State, r.Outcome = ops.Succeeded, ops.Confirmed
		case j.State == DataMigrationStateStopped:
			r.State, r.Outcome = ops.Canceled, ops.Confirmed
		case j.State == DataMigrationStateFailed:
			r.State, r.Outcome = ops.Failed, ops.Confirmed
		}
		return nil
	})
}

func (m *DataMigrationManager) saveWorker(j *DataMigrationJob, reason string) {
	if err := m.recordWorker(j, reason); err != nil {
		log.WarnErrorf(err, "migration %s checkpoint unconfirmed", j.ID)
	}
}

// PITR 保留本机执行和既有组维护 ID。只跟踪进入有副作用步骤后的作业，不允许接管后续跑截断。
func (s *Topom) recordPitr(j *PitrJob, stage string, terminal bool) error {
	return s.updateOperation(j.ID, ops.PITR, func(r *ops.Operation) error {
		if r.Version == 0 {
			if stage != "shutdown" {
				return fmt.Errorf("PITR intent missing")
			}
			r.Group = j.GroupID
			r.Digest = rolloutHash(j.ServerAddr, j.TruncateTs)
		} else if r.Epoch != s.lockRevision.Load() || r.Group != j.GroupID || r.State != ops.Running {
			return fmt.Errorf("PITR operation changed")
		}
		if !terminal {
			r.State, r.Stage, r.Outcome = ops.Running, stage, ops.Unknown
		} else {
			r.StopReason = j.State
			if j.State == PitrStateSucceeded {
				r.State, r.Outcome = ops.Succeeded, ops.Confirmed
			} else if j.maintenanceAttempted || r.Stage != "shutdown" {
				r.State, r.Outcome = ops.Review, ops.Unknown
			} else {
				r.State, r.Outcome = ops.Failed, ops.NotSent
			}
		}
		return nil
	})
}
