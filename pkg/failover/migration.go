package failover

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/google/uuid"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/utils/localstate"
)

// MigrationPermit 绑定单个 slot。同一动作移交时保留 ID，提升 Version。
// 每批携带完整许可，禁止在复用连接上更改隐含的源或目标。
type MigrationPermit struct {
	models.ClusterIdentity
	MigrationID                         string
	Epoch, Version                      int64
	Slot, Method, Databases             int
	SourceGroup, TargetGroup            int
	SourceMaster, TargetMaster          models.MasterEvidence
	SourceBoot, TargetBoot, RouteDigest string
	Entries                             []string
}

type MigrationBatch struct {
	MigrationPermit
	Sequence int64
	DB       int
	Digest   string
}

const (
	MovePrepare    = "Prepare"
	MoveMoving     = "Moving"
	MoveFreezing   = "Freezing"
	MoveDraining   = "Draining"
	MoveVerifying  = "Verifying"
	MoveCommitting = "Committing"
	MoveCommitted  = "Committed"
	MoveReview     = "Review"
)

var ErrMigrationPending = errors.New("migration evidence incomplete")

// MigrationPeers 由独立执行端提供。每个确认都要核对参与方、部署、进程、范围与迁移版本号。
// 在目标串行区核对后落地，在源端串行区核对真实 ACK 和源数据版本后才允许删除。
type MigrationPeers interface {
	models.TermReader
	Confirm(context.Context, MigrationPermit, string, string) error
	Restore(context.Context, MigrationBatch) error
	RemoveAcknowledged(context.Context, MigrationBatch) error
}

// SourceIsolation 由独立隔离执行端回读，只能替代源进程的撤销证据。
// 不证明目标副本继承了最后一批数据，也不授予提升、提交或删除权限。
type SourceIsolation interface {
	VerifySource(context.Context, models.Term, MigrationPermit) (Proof, error)
}

// PrimaryChange 由参与方在重新核验主库身份时返回。只为核对保留变更证据，
// 绝不能把旧进程的批次、ACK 或路由许可传给改址后的新主库。
type PrimaryChange struct {
	Group  int
	Boot   string
	Master models.MasterEvidence
}

func (*PrimaryChange) Error() string { return "migration primary changed" }

func (x *PrimaryChange) supersedes(p MigrationPermit, who string) bool {
	if x == nil || x.Boot == "" || x.Boot == who {
		return false
	}
	switch who {
	case p.SourceBoot:
		return x.Group == p.SourceGroup && x.Master.Supersedes(p.SourceMaster)
	case p.TargetBoot:
		return x.Group == p.TargetGroup && x.Master.Supersedes(p.TargetMaster)
	}
	return false
}

type MigrationRecord struct {
	Change      *PrimaryChange `json:",omitempty"`
	SourceFence *Proof         `json:",omitempty"`
	Reason      string         `json:",omitempty"`
	Permit      MigrationPermit
	Phase       string
	Confirmed   []string
	Cursor      int64
	Pending     *MigrationBatch
	Restored    bool
}

// 单写执行服务的迁移协议。未提供三方适配器的部署没有移动能力。
// 一个 scope 只使用一个实例。批次与撤销共用同一串行区，丢失执行结果不重放。
type Migration struct {
	mu    sync.Mutex
	file  localstate.File
	peers MigrationPeers
	id    models.ClusterIdentity
	slot  int
}

func NewMigration(dir string, id models.ClusterIdentity, slot int, peers MigrationPeers) (*Migration, error) {
	if peers == nil || slot < 0 || slot >= models.MaxSlotNum || id.Validate() != nil {
		return nil, ErrDenied
	}
	file, err := localstate.Open(dir, fmt.Sprintf("%s/%d/%d", id.ID, id.Generation, slot), "migration.json", 1<<20)
	if err != nil {
		return nil, err
	}
	return &Migration{file: file, id: id, slot: slot, peers: peers}, nil
}

func (p MigrationPermit) matches(q MigrationPermit) bool {
	return p.ClusterIdentity == q.ClusterIdentity && p.MigrationID == q.MigrationID && p.Slot == q.Slot && p.Databases == q.Databases && p.Method == q.Method && p.SourceBoot == q.SourceBoot && p.TargetBoot == q.TargetBoot && p.SourceMaster == q.SourceMaster && p.TargetMaster == q.TargetMaster && p.SourceGroup == q.SourceGroup && p.TargetGroup == q.TargetGroup && p.RouteDigest == q.RouteDigest && slices.Equal(p.Entries, q.Entries)
}
func (p MigrationPermit) same(q MigrationPermit) bool {
	return p.matches(q) && p.Version == q.Version && p.Epoch == q.Epoch
}

func (m *Migration) Record() (MigrationRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var r MigrationRecord
	_, err := m.file.Read(&r)
	return r, err
}

func (m *Migration) authorize(ctx context.Context, t models.Term, p MigrationPermit) error {
	if t.ClusterIdentity != m.id || p.ClusterIdentity != m.id || p.Slot != m.slot || t.Epoch < p.Epoch || p.Epoch <= 0 || p.Version <= 0 || ctx.Err() != nil || t.Phase != models.RecoveryOnly && t.Phase != models.Ready {
		return ErrDenied
	}
	return m.peers.CheckTerm(ctx, t)
}

func participants(p MigrationPermit) []string {
	return append([]string{p.SourceBoot, p.TargetBoot}, p.Entries...)
}

func (m *Migration) confirm(ctx context.Context, t models.Term, r *MigrationRecord, phase string) error {
	peers := participants(r.Permit)
	if phase == MoveFreezing {
		peers = append(slices.Clone(r.Permit.Entries), r.Permit.TargetBoot, r.Permit.SourceBoot)
	}
	var missing error
	for _, who := range peers {
		if err := m.authorize(ctx, t, r.Permit); err != nil {
			return err
		}
		if err := m.peers.Confirm(ctx, r.Permit, who, phase); err != nil {
			if phase != MoveFreezing {
				return err
			}
			// 源端失联不能阻止其余参与方冻结，留存已收到的逐方确认。
			missing = errors.Join(missing, err)
			continue
		}
		if !slices.Contains(r.Confirmed, who) {
			r.Confirmed = append(r.Confirmed, who)
			if err := m.file.Write(r); err != nil {
				return err
			}
		}
	}
	return errors.Join(missing, m.authorize(ctx, t, r.Permit))
}

func (m *Migration) Prepare(ctx context.Context, t models.Term, p MigrationPermit) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.authorize(ctx, t, p); err != nil {
		return err
	}
	u, err := uuid.Parse(p.MigrationID)
	if !p.SourceMaster.Valid() || !p.TargetMaster.Valid() || t.Phase != models.Ready || err != nil || u == uuid.Nil || u.String() != p.MigrationID || p.Epoch != t.Epoch || p.SourceGroup <= 0 || p.TargetGroup <= 0 || p.SourceGroup == p.TargetGroup || p.Databases < 1 || p.RouteDigest == "" || len(p.Entries) == 0 || len(p.Entries) > 96 || p.Method != models.ForwardSync && p.Method != models.ForwardSemiAsync {
		return ErrDenied
	}
	peers := participants(p)
	slices.Sort(peers)
	if peers[0] == "" || len(slices.Compact(peers)) != len(peers) {
		return ErrDenied
	}
	var r MigrationRecord
	exists, err := m.file.Read(&r)
	if err != nil {
		return err
	}
	if exists {
		if r.Pending != nil {
			return ErrMigrationPending
		}
		if p.same(r.Permit) && r.Phase == MoveMoving {
			return nil
		}
		retry := p.same(r.Permit) && r.Phase == MovePrepare
		verified := r.Phase == MoveVerifying && len(r.Confirmed) == len(participants(r.Permit))
		resume := verified && p.matches(r.Permit)
		replace := r.Phase == MoveCommitted && p.MigrationID != r.Permit.MigrationID
		if !retry && (p.Version <= r.Permit.Version || p.Epoch < r.Permit.Epoch || (!resume && !replace)) {
			return ErrDenied
		}
		if replace {
			r.Cursor = 0
		}
	}
	r.Permit, r.Phase, r.Confirmed, r.Reason = p, MovePrepare, nil, ""
	if err = m.file.Write(&r); err != nil {
		return err
	}
	if err = m.confirm(ctx, t, &r, MovePrepare); err != nil {
		return err
	}
	r.Phase = MoveMoving
	return m.file.Write(&r)
}

func (m *Migration) checkBatch(ctx context.Context, t models.Term, b MigrationBatch) (MigrationRecord, error) {
	var r MigrationRecord
	if err := m.authorize(ctx, t, b.MigrationPermit); err != nil {
		return r, err
	}
	exists, err := m.file.Read(&r)
	if err != nil {
		return r, err
	}
	if !exists || r.Phase != MoveMoving || !b.same(r.Permit) || t.Epoch != b.Epoch || t.Phase != models.Ready || b.DB < 0 || b.DB >= b.Databases || b.Sequence != r.Cursor+1 || b.Digest == "" {
		return r, ErrDenied
	}
	for _, who := range participants(r.Permit) {
		if err = m.authorize(ctx, t, r.Permit); err != nil {
			return r, err
		}
		if err = m.peers.Confirm(ctx, r.Permit, who, MoveMoving); err != nil {
			// 一次失配即持久冻结。后续连通也不能再沿用旧批次的删除许可。
			if check := m.authorize(ctx, t, r.Permit); check != nil {
				return r, errors.Join(err, check)
			}
			r.Phase, r.Reason, r.Confirmed = MoveFreezing, "participant_unconfirmed", nil
			var moved *PrimaryChange
			if errors.As(err, &moved) && moved.supersedes(r.Permit, who) {
				r.Change, r.Reason = moved, "primary_changed"
			}
			if cause := m.file.Write(&r); cause != nil {
				return r, errors.Join(err, cause)
			}
			cause := m.confirm(ctx, t, &r, MoveFreezing)
			return r, errors.Join(ErrMigrationPending, err, cause)
		}
	}
	return r, m.authorize(ctx, t, r.Permit)
}

// 先记录可能已送达。返回错误即使看似超时也不自动再次 RESTORE。
func (m *Migration) Restore(ctx context.Context, t models.Term, b MigrationBatch) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, err := m.checkBatch(ctx, t, b)
	if err != nil {
		return err
	}
	if r.Pending != nil {
		return ErrMigrationPending
	}
	r.Pending = &b
	if err = m.file.Write(&r); err != nil {
		return err
	}
	if err = m.authorize(ctx, t, r.Permit); err != nil {
		return err
	}
	if err = m.peers.Restore(ctx, b); err != nil {
		return err
	}
	if err = m.authorize(ctx, t, r.Permit); err != nil {
		return err
	}
	r.Restored = true
	return m.file.Write(&r)
}

// 将目标执行与源删除拆为两个可交错的执行点。迟到的 ACK 只能用于核对。
func (m *Migration) Acknowledge(ctx context.Context, t models.Term, b MigrationBatch) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, err := m.checkBatch(ctx, t, b)
	if err != nil {
		return err
	}
	if !r.Restored || r.Pending == nil || !r.Pending.same(b.MigrationPermit) || r.Pending.DB != b.DB || r.Pending.Sequence != b.Sequence || r.Pending.Digest != b.Digest {
		return ErrDenied
	}
	r.Restored = false
	if err = m.file.Write(&r); err != nil {
		return err
	}
	if err = m.authorize(ctx, t, r.Permit); err != nil {
		return err
	}
	if err = m.peers.RemoveAcknowledged(ctx, b); err != nil {
		return err
	}
	if err = m.authorize(ctx, t, r.Permit); err != nil {
		return err
	}
	r.Pending = nil
	r.Cursor = b.Sequence
	return m.file.Write(&r)
}

// 源不可达、目标换址或回执不详时保留原记录，绝不把源端空键数当成完成。
func (m *Migration) Freeze(ctx context.Context, t models.Term, p MigrationPermit) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.authorize(ctx, t, p); err != nil {
		return err
	}
	var r MigrationRecord
	if _, err := m.file.Read(&r); err != nil {
		return err
	}
	if !r.Permit.same(p) || r.Phase == MoveCommitted || r.Phase == MoveCommitting || r.Phase == MoveReview {
		return ErrDenied
	}
	for _, phase := range []string{MoveFreezing, MoveDraining, MoveVerifying} {
		if r.Phase != phase {
			if r.Phase == MoveVerifying || r.Phase == MoveDraining && phase == MoveFreezing {
				continue
			}
			r.Phase, r.Confirmed = phase, nil
			if err := m.file.Write(&r); err != nil {
				return err
			}
		}
		if err := m.confirm(ctx, t, &r, phase); err != nil {
			return err
		}
		if phase == MoveDraining && (r.Pending != nil || r.Change != nil) {
			r.Phase = MoveReview
			if r.Change == nil {
				r.Reason = "batch_unconfirmed"
			}
			if err := m.file.Write(&r); err != nil {
				return err
			}
			return ErrMigrationPending
		}
	}
	return nil
}
func (m *Migration) Commit(ctx context.Context, t models.Term, p MigrationPermit) error {
	return m.CommitWith(ctx, t, p, nil)
}

// CommitWith 在最后一次参与方检查后条件发布归属，拒绝或未知均保留 Committing，禁止重放。
func (m *Migration) CommitWith(ctx context.Context, t models.Term, p MigrationPermit, publish func(MigrationRecord) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.authorize(ctx, t, p); err != nil {
		return err
	}
	var r MigrationRecord
	if _, err := m.file.Read(&r); err != nil {
		return err
	}
	if t.Epoch != p.Epoch || t.Phase != models.Ready || !p.same(r.Permit) || r.Phase != MoveVerifying || len(r.Confirmed) != len(participants(p)) || r.Pending != nil {
		return ErrDenied
	}
	r.Phase, r.Confirmed = MoveCommitting, nil
	if err := m.file.Write(&r); err != nil {
		return err
	}
	if err := m.confirm(ctx, t, &r, MoveCommitted); err != nil {
		return err
	}
	if publish != nil {
		if err := publish(r); err != nil {
			return err
		}
	}
	r.Phase = MoveCommitted
	return m.file.Write(&r)
}

// ReviewIsolatedSource 只在冻结请求已经持久化之后调用。重启后仍须实时回读同一隔离代次。
func (m *Migration) ReviewIsolatedSource(ctx context.Context, t models.Term, p MigrationPermit, authority SourceIsolation) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if authority == nil || t.Phase != models.RecoveryOnly || m.authorize(ctx, t, p) != nil {
		return ErrDenied
	}
	var r MigrationRecord
	exists, err := m.file.Read(&r)
	if err != nil {
		return err
	}
	if !exists || !p.same(r.Permit) || (r.Phase != MoveFreezing && r.Phase != MoveDraining && r.Phase != MoveReview) {
		return ErrDenied
	}
	read := func() (Proof, error) {
		if err := m.authorize(ctx, t, p); err != nil {
			return Proof{}, err
		}
		f, err := authority.VerifySource(ctx, t, p)
		if err != nil || f.ClusterIdentity != p.ClusterIdentity || f.Operation != p.MigrationID || f.Boot != p.SourceBoot || f.State != Fenced ||
			f.Epoch != t.Epoch || f.FenceGeneration <= 0 || f.Revision <= 0 || f.Source == "" || f.Submitted {
			return Proof{}, ErrDenied
		}
		return f, nil
	}
	proof, err := read()
	if err != nil {
		return err
	}
	if old := r.SourceFence; old != nil && (old.Source != proof.Source || old.FenceGeneration > proof.FenceGeneration || old.Revision > proof.Revision || old.Epoch > t.Epoch || old.Epoch < t.Epoch && old.FenceGeneration >= proof.FenceGeneration) {
		return ErrDenied
	}
	r.Phase, r.Reason = MoveReview, "source_unconfirmed"
	r.SourceFence = &proof
	r.Confirmed = nil
	if err := m.file.Write(&r); err != nil {
		return err
	}
	for _, who := range append(slices.Clone(p.Entries), p.TargetBoot) {
		if m.authorize(ctx, t, p) != nil {
			return ErrDenied
		}
		if err := m.peers.Confirm(ctx, p, who, MoveDraining); err != nil {
			return err
		}
		r.Confirmed = append(r.Confirmed, who)
	}
	final, err := read()
	if err != nil || final != proof || m.authorize(ctx, t, p) != nil {
		return ErrDenied
	}
	r.Reason = "source_isolated"
	return m.file.Write(&r)
}

// HoldPrimary 将改址冲突保存在原批次旁。未核实的地址只说明必须停止，不能作为新主证据。
func (m *Migration) HoldPrimary(ctx context.Context, t models.Term, p MigrationPermit, x *PrimaryChange) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.authorize(ctx, t, p); err != nil {
		return err
	}
	var r MigrationRecord
	exists, err := m.file.Read(&r)
	if err != nil {
		return err
	}
	if !exists || !p.same(r.Permit) || r.Phase == MoveCommitted || r.Phase == MoveCommitting {
		return ErrDenied
	}
	r.Phase = MoveReview
	if r.Change == nil {
		r.Reason = "participant_unconfirmed"
		if x != nil && (x.supersedes(p, p.SourceBoot) || x.supersedes(p, p.TargetBoot)) {
			copy := *x
			r.Change = &copy
			r.Reason = "primary_changed"
		}
	}
	return m.file.Write(&r)
}
