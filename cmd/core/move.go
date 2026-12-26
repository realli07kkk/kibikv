package main

import (
	"context"
	"time"

	"github.com/realli07kkk/kibikv/pkg/failover"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/models/etcd"
	"github.com/realli07kkk/kibikv/pkg/proxy"
)

// 仅用于受控接入。当前没有面向普通客户端的启动入口。执行者既要检查独立的 etcd
// 许可，又要受本机租约、管理进展和总截止约束。未提交的动作不自动恢复。
type supervisedMove struct {
	*etcd.MoveLease
	owner *tenure
	ctx   context.Context
}

func (x supervisedMove) active() bool { return x.ctx.Err() == nil && x.owner.valid() }
func (x supervisedMove) CheckTerm(ctx context.Context, t models.Term) error {
	if !x.active() {
		return etcd.ErrNotLeader
	}
	return x.MoveLease.CheckTerm(ctx, t)
}
func (x supervisedMove) CheckMove(ctx context.Context, t models.Term, p failover.MigrationPermit) error {
	if !x.active() {
		return etcd.ErrNotLeader
	}
	if err := x.MoveLease.CheckMove(ctx, t, p); err != nil {
		return err
	}
	if !x.active() {
		return etcd.ErrNotLeader
	}
	return nil
}
func (x supervisedMove) PublishMove(ctx context.Context, t models.Term, r failover.MigrationRecord) error {
	if !x.active() {
		return etcd.ErrNotLeader
	}
	return x.MoveLease.PublishMove(ctx, t, r)
}

// 持有管理串行许可期间，续租和锁核对仍独立运行。只有已落盘且已确认的批次
// 游标前移才算新进展，读取同一条记录不能延长 Master 的有效期或突破总截止。
func (t *tenure) runMove(parent context.Context, entry *proxy.Proxy, dir string, p failover.MigrationPermit, src, dst models.Resource, execute func(context.Context, *proxy.GuardedMove, func() error) error) error {
	if entry == nil || execute == nil {
		return etcd.ErrUnsafe
	}
	ctx, cancel := context.WithTimeout(parent, max(15*time.Second, 3*t.controller.plan.Limit()))
	defer cancel()
	stop := context.AfterFunc(t.ctx, cancel)
	defer stop()
	if !t.enter(ctx) {
		return etcd.ErrNotLeader
	}
	defer t.leave()
	if !t.ready() || t.draining.Load() {
		return etcd.ErrNotLeader
	}
	term := t.view.Load().Term
	store := t.controller.data
	snap, err := t.controller.currentSnapshot(ctx, term, 0)
	if err != nil {
		return err
	}
	if !t.valid() {
		return etcd.ErrNotLeader
	}
	lease, err := store.ReserveMove(ctx, term, snap, p, src, dst)
	if err != nil {
		return err
	}
	t.blocker.Store("migration_review_required")
	authority := supervisedMove{lease, t, ctx}
	move, err := entry.BeginGuardedMove(ctx, dir, term, p, src, dst, authority)
	if err != nil {
		return err
	}
	// 回调中断、届次失效或总时限到达均先关入口。已提交的新版路由不再绑定该动作。
	stopMove := context.AfterFunc(ctx, move.Suspend)
	defer stopMove()
	defer move.Suspend()
	t.progress()
	var cursor int64
	advance := func() error {
		r, err := move.Record()
		if err != nil {
			return err
		}
		if r.Pending != nil || r.Phase != failover.MoveMoving || r.Cursor < cursor || r.Permit.MigrationID != p.MigrationID || r.Permit.Version != p.Version {
			return failover.ErrMigrationPending
		}
		if err := authority.CheckMove(ctx, term, p); err != nil {
			return err
		}
		if r.Cursor > cursor {
			cursor = r.Cursor
			t.progress()
		}
		return nil
	}
	if err = execute(ctx, move, advance); err != nil {
		return err
	}
	r, err := move.Record()
	if err != nil || r.Phase != failover.MoveCommitted {
		return failover.ErrMigrationPending
	}
	return nil
}
