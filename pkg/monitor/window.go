package monitor

import (
	"context"
	"fmt"
	"slices"
)

// VisitRecent 从近到远读取时间桶中最后一帧。回调可在快照不再可比时提前结束，
// 锁只保护索引副本。并发和压缩文件预算与普通历史查询共用。
func (s *Store) VisitRecent(ctx context.Context, from, to int64, points int, visit func(*Frame) bool) error {
	if from < 0 || to <= from || to-from > 30*86400 || points < 1 || points > 96 || visit == nil {
		return fmt.Errorf("invalid history window")
	}
	select {
	case s.readers <- struct{}{}:
		defer func() { <-s.readers }()
	default:
		return fmt.Errorf("history query busy")
	}
	s.mu.RLock()
	files := slices.Clone(s.files)
	s.mu.RUnlock()
	step := (to-from)/int64(points) + 1
	var size int64
	last := int64(-1)
	for i := len(files) - 1; i >= 0; i-- {
		x := files[i]
		if x.at < from {
			break
		}
		if x.at > to {
			continue
		}
		bucket := (to - x.at) / step
		if bucket == last {
			continue
		}
		last = bucket
		if e := ctx.Err(); e != nil {
			return e
		}
		size += x.size
		if size > 96<<20 {
			return fmt.Errorf("history window too large")
		}
		f, e := read(x)
		if e != nil {
			return e
		}
		if !visit(f) {
			break
		}
	}
	return ctx.Err()
}
