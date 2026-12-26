package main

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/models/etcd"
	"github.com/realli07kkk/kibikv/pkg/telemetry"
	"go.opentelemetry.io/otel/attribute"
)

// 一个选举实例只对应一个 etcd、控制范围和部署身份。已确认提交和已应用视图分开推进。
type revisionBarrier struct {
	confirmed             atomic.Int64
	repaired, unavailable atomic.Int64
	elapsed               telemetry.Durations
}

func advanceRevision(value *atomic.Int64, rev int64) {
	for old := value.Load(); rev > old; old = value.Load() {
		if value.CompareAndSwap(old, rev) {
			return
		}
	}
}
func (b *revisionBarrier) note(rev int64) { advanceRevision(&b.confirmed, rev) }

// 当前读本身已走线性一致事务。仅在版本不足时立即补读一次，共用原截止，不持锁等待通知。
func (b *revisionBarrier) read(ctx context.Context, requested int64, load func(int64) error) error {
	err := load(max(requested, b.confirmed.Load()))
	if !errors.Is(err, etcd.ErrStaleRead) {
		return err
	}
	start := time.Now()
	if ctx.Err() == nil {
		err = load(max(requested, b.confirmed.Load()))
	}
	b.elapsed.Observe(time.Since(start))
	if err != nil {
		b.unavailable.Add(1)
		if errors.Is(err, context.DeadlineExceeded) {
			return etcd.ErrStaleRead
		}
	} else {
		b.repaired.Add(1)
	}
	return err
}
func (c *clusterElection) currentSnapshot(ctx context.Context, term models.Term, minRevision int64) (*etcd.Snapshot, error) {
	var snap *etcd.Snapshot
	err := c.revisions.read(ctx, minRevision, func(lower int64) error {
		s, err := c.data.Snapshot(ctx, term, lower)
		if err != nil {
			return err
		}
		if s.Revision() < c.revisions.confirmed.Load() {
			return etcd.ErrStaleRead
		}
		snap = s
		return nil
	})
	if err != nil {
		return nil, err
	}
	return snap, nil
}
func (t *tenure) appliedRevision(rev int64) {
	if t.valid() {
		advanceRevision(&t.applied, rev)
		t.controller.revisions.note(rev)
	}
}
func (b *revisionBarrier) collect(s *telemetry.Snapshot, attrs []attribute.KeyValue) {
	s.Counter("kibikv_core_revision_rereads_total", b.repaired.Load(), append(attrs, attribute.String("result", "recovered"))...)
	s.Counter("kibikv_core_revision_rereads_total", b.unavailable.Load(), append(attrs, attribute.String("result", "unavailable"))...)
	s.Durations("kibikv_core_revision_reread_duration_seconds", &b.elapsed, attrs...)
}
