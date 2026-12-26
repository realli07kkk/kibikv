package main

import (
	"sync/atomic"

	"github.com/realli07kkk/kibikv/pkg/telemetry"
	"go.opentelemetry.io/otel/attribute"
)

// 计数只在实际拒绝时递增。观察页面没有副作用，能力未启用时保留原有 HTTP 行为。
type featureRejections struct {
	candidate, restarted, disabledMove, move, occupied, peer, task, conflict atomic.Int64
}

func (f *featureRejections) collect(s *telemetry.Snapshot, attrs []attribute.KeyValue) {
	for _, v := range []struct {
		reason string
		n      *atomic.Int64
	}{
		{placementUnavailable, &f.candidate}, {"candidate_restarted", &f.restarted}, {"slot_move_disabled", &f.disabledMove},
		{"slot_move_preflight", &f.move}, {"slot_target_not_empty", &f.occupied},
		{"slot_peer_unverified", &f.peer}, {"task_scope_blocked", &f.task}, {"task_conflict", &f.conflict},
	} {
		s.Counter("kibikv_core_feature_rejections_total", v.n.Load(), append(attrs, attribute.String("reason", v.reason))...)
	}
}
