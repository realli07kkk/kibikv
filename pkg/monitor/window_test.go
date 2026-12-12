package monitor

import (
	"context"
	"testing"
	"time"
)

func TestRecentWindow(t *testing.T) {
	now := time.Now()
	s, e := Open(t.TempDir(), "product", 1, 1<<20, now)
	if e != nil {
		t.Fatal(e)
	}
	for i := 10; i >= 0; i-- {
		if e = s.Append(NewFrame(now.Unix() - int64(i)*10)); e != nil {
			t.Fatal(e)
		}
	}
	var points []int64
	e = s.VisitRecent(t.Context(), now.Unix()-100, now.Unix(), 4, func(f *Frame) bool { points = append(points, f.At); return len(points) < 2 })
	if e != nil || len(points) != 2 || points[0] != now.Unix() || points[1] != now.Unix()-30 {
		t.Fatal(points, e)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if s.VisitRecent(ctx, now.Unix()-100, now.Unix(), 4, func(*Frame) bool { return true }) != context.Canceled {
		t.Fatal("ignore cancel")
	}
	if s.VisitRecent(t.Context(), now.Unix()-100, now.Unix(), 97, func(*Frame) bool { return true }) == nil {
		t.Fatal("large window")
	}
}
