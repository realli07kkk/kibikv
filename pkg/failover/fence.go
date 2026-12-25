// Package failover 定义独立执行端的隔离协议。请求中不能指定主机、凭据或命令。
package failover

import (
	"context"
	"errors"
	"reflect"
	"sync"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/utils/localstate"
)

const (
	Fencing         = "Fencing"
	RecoveryPending = "RecoveryPending"
	Fenced          = "Fenced"
	Quarantine      = "RecoveryQuarantine"
	ReplicaVerified = "ReplicaVerified"
	Released        = "Released"
)

var ErrDenied = errors.New("fence authority denied")

type Proof struct {
	models.ClusterIdentity
	Operation, Source, Boot, Candidate, State string
	Epoch, FenceGeneration, Revision          int64
	Submitted                                 bool
}

func (p Proof) Matches(f *models.Failover) bool {
	return p.ClusterIdentity == f.ClusterIdentity && p.Operation == f.OperationID && p.Source == f.Source.ID && p.Boot == f.Source.BootID && p.Candidate == f.Candidate.BootID
}
func (p Proof) Held(f *models.Failover) bool {
	return p.Matches(f) && p.State == Fenced && p.FenceGeneration > 0 && p.FenceGeneration == f.FenceGeneration && p.Revision >= f.ProofRevision
}

// 平台必须独立核对安装信息、故障域和进程标识，确认进程已经停止且不会自动重启。发行入口不提供默认断电驱动。
type Host interface {
	Admit(models.ControlPlan, []models.Resource) error
	Check(context.Context, models.Term, *models.Failover) error
	Fence(context.Context, Proof) error
	Held(context.Context, Proof) error
	Promote(context.Context, models.Term, *models.Failover, func() error) error
	Recover(context.Context, Proof, string) error
}
type Platform interface {
	Admit(models.ControlPlan, []models.Resource) error
	PreFenceCheck(context.Context, models.Term, *models.Failover) error
	ExecuteFence(context.Context, models.Term, *models.Failover) (Proof, error)
	Query(context.Context, models.Term, *models.Failover) (Proof, error)
	Reclaim(context.Context, models.Term, *models.Failover) (Proof, error)
	Promote(context.Context, models.Term, *models.Failover) error
	Restore(context.Context, models.Term, *models.Failover, Proof, string) (Proof, error)
}
type Reader interface {
	models.TermReader
	models.PermitReader
}

// 单写执行服务独占持久目录，Core 不拥有主机凭据。每台主机独立串行化，丢回执只查询。
type Authority struct {
	Reader Reader
	Host   Host
	Dir    string
	locks  sync.Map
}

func (a *Authority) Admit(p models.ControlPlan, resources []models.Resource) error {
	if a.Host == nil || a.Reader == nil || a.Dir == "" {
		return ErrDenied
	}
	return a.Host.Admit(p, resources)
}
func (a *Authority) PreFenceCheck(ctx context.Context, t models.Term, f *models.Failover) error {
	if f == nil || a.Host == nil || a.Reader == nil || f.Epoch != t.Epoch || t.Phase != models.RecoveryOnly || t.ClusterIdentity != f.ClusterIdentity || f.Source.ID == f.Candidate.ID || len(f.Entries) == 0 || len(f.Slots) == 0 {
		return ErrDenied
	}
	if err := a.Reader.CheckTerm(ctx, t); err != nil {
		return err
	}
	return a.Host.Check(ctx, t, f)
}
func (a *Authority) authorize(ctx context.Context, t models.Term, f *models.Failover) error {
	if ctx.Err() != nil || f.ClusterIdentity != t.ClusterIdentity || f.Epoch > t.Epoch {
		return ErrDenied
	}
	current, err := a.Reader.ReadFailover(ctx, t, f.Permit("authority"))
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(current, f) {
		return ErrDenied
	}
	return nil
}
func (a *Authority) with(ctx context.Context, t models.Term, f *models.Failover, fn func(localstate.File, *Proof) error) (Proof, error) {
	var p Proof
	if f == nil || a.Host == nil || a.Reader == nil || f.Source.ID == "" || f.OperationID == "" {
		return p, ErrDenied
	}
	v, _ := a.locks.LoadOrStore(f.Source.ID, make(chan struct{}, 1))
	lock := v.(chan struct{})
	select {
	case lock <- struct{}{}:
		defer func() { <-lock }()
	case <-ctx.Done():
		return p, ctx.Err()
	}
	// 先检查当前 Master 身份和选主版本和完整阶段记录，再处理幂等请求。
	if err := a.authorize(ctx, t, f); err != nil {
		return p, err
	}
	file, err := localstate.Open(a.Dir, f.Source.ID, "fence.json", 32768)
	if err != nil {
		return p, err
	}
	exists, err := file.Read(&p)
	if err != nil {
		return p, err
	}
	if exists && (p.Epoch > t.Epoch || p.FenceGeneration <= 0 || p.Revision <= 0 || !p.Matches(f) && p.State != Released) {
		return p, ErrDenied
	}
	err = fn(file, &p)
	return p, err
}
func (a *Authority) ExecuteFence(ctx context.Context, t models.Term, f *models.Failover) (Proof, error) {
	return a.with(ctx, t, f, func(file localstate.File, p *Proof) error {
		if f.Phase != models.EntryFrozen || t.Phase != models.RecoveryOnly || t.Epoch != f.Epoch {
			return ErrDenied
		}
		if p.Matches(f) {
			if p.Epoch != t.Epoch {
				return ErrDenied
			}
			if p.State == Fenced {
				return a.Host.Held(ctx, *p)
			}
			if p.State != Fencing {
				return ErrDenied
			}
		} else {
			if err := a.PreFenceCheck(ctx, t, f); err != nil {
				return err
			}
			*p = Proof{ClusterIdentity: f.ClusterIdentity, Operation: f.OperationID, Source: f.Source.ID, Boot: f.Source.BootID, Candidate: f.Candidate.BootID, Epoch: t.Epoch, FenceGeneration: p.FenceGeneration + 1, Revision: p.Revision + 1, State: Fencing}
			if err := file.Write(p); err != nil {
				return err
			}
			if err := a.authorize(ctx, t, f); err != nil {
				return err
			}
			if err := a.Host.Fence(ctx, *p); err != nil {
				return err
			}
		}
		if err := a.Host.Held(ctx, *p); err != nil {
			return err
		}
		p.State = Fenced
		p.Revision++
		return file.Write(p)
	})
}
func (a *Authority) Query(ctx context.Context, t models.Term, f *models.Failover) (Proof, error) {
	return a.with(ctx, t, f, func(_ localstate.File, p *Proof) error {
		if !p.Matches(f) {
			return ErrDenied
		}
		if p.State == Fenced || p.State == Quarantine || p.State == ReplicaVerified {
			return a.Host.Held(ctx, *p)
		}
		return nil
	})
}
func (a *Authority) Promote(ctx context.Context, t models.Term, f *models.Failover) error {
	_, err := a.with(ctx, t, f, func(file localstate.File, p *Proof) error {
		if f.Hold != "" || f.Phase != models.PromotionPossiblySubmitted || t.Phase != models.RecoveryOnly || p.Epoch != t.Epoch || f.Epoch != t.Epoch || !p.Held(f) || p.Revision != f.ProofRevision || p.Submitted {
			return ErrDenied
		}
		if err := a.Host.Held(ctx, *p); err != nil {
			return err
		}
		p.Submitted = true
		p.Revision++
		if err := file.Write(p); err != nil {
			return err
		}
		return a.Host.Promote(ctx, t, f, func() error {
			if err := a.authorize(ctx, t, f); err != nil {
				return err
			}
			return a.Host.Held(ctx, *p)
		})
	})
	return err
}

// 原主库重新加入时逐步人工授权，隔离版本号与确认版本不得复用。执行者须核验实际的复制和写入限制。
func (a *Authority) Restore(ctx context.Context, t models.Term, f *models.Failover, expected Proof, next string) (Proof, error) {
	return a.with(ctx, t, f, func(file localstate.File, p *Proof) error {
		if f.Hold != "" || t.Epoch != p.Epoch || t.Epoch != f.Epoch || f.Phase != models.Completed || !p.Matches(f) || !p.Submitted || *p != expected || p.FenceGeneration != f.FenceGeneration {
			return ErrDenied
		}
		transitions := map[string]string{Fenced: Quarantine, Quarantine: ReplicaVerified, ReplicaVerified: Released}
		if next == "" || transitions[p.State] != next {
			return ErrDenied
		}
		if err := a.Host.Held(ctx, *p); err != nil {
			return err
		}
		if err := a.authorize(ctx, t, f); err != nil {
			return err
		}
		// 主机可能已复入后丢失回执。先撤销本次恢复许可，失败或中断只允许核对。
		original := *p
		p.State = RecoveryPending
		p.Revision++
		if err := file.Write(p); err != nil {
			return err
		}
		if err := a.authorize(ctx, t, f); err != nil {
			return err
		}
		if err := a.Host.Recover(ctx, original, next); err != nil {
			return err
		}
		p.State = next
		return file.Write(p)
	})
}

// 接管只重新声明已提交的持续隔离，绝不续签升主许可。接管版本号先在独立执行端落盘，
// 再由新 Master 按版本回填原动作。回填前崩溃可复查，旧 Master 的解除权限已失效。
func (a *Authority) Reclaim(ctx context.Context, t models.Term, f *models.Failover) (Proof, error) {
	return a.with(ctx, t, f, func(file localstate.File, p *Proof) error {
		if t.Phase != models.RecoveryOnly || f.Epoch >= t.Epoch || !p.Matches(f) || !p.Submitted || p.FenceGeneration < f.FenceGeneration || p.Revision < f.ProofRevision || p.State == Released || p.State == RecoveryPending {
			return ErrDenied
		}
		if err := a.Host.Held(ctx, *p); err != nil {
			return err
		}
		if p.Epoch == t.Epoch {
			return nil
		}
		p.Epoch = t.Epoch
		p.FenceGeneration++
		p.Revision++
		return file.Write(p)
	})
}
