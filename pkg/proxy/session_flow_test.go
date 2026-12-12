package proxy

import (
	"testing"
	"time"
)

func TestSessionRateAndAdmissions(t *testing.T) {
	s := new(Session)
	for _, sec := range []int64{1, 1, 1, 2} {
		s.recordOperationStart(sec * int64(time.Second))
	}
	s.flow.finished.Add(2)
	if m := s.metrics(2, 4); m.QPS != 3 || m.Pending != 2 {
		t.Fatal(m)
	}
	if s.flow.qps(3) != 1 || s.flow.qps(4) != 0 {
		t.Fatal("stale qps")
	}
	var a admissionWindow
	for _, sec := range []int64{11, 12, 12, 16, 22} {
		a.accepted("[::ffff:127.0.0.1]:1", sec)
	}
	a.accepted("10.0.0.1:1", 15)
	if n, r := a.snapshot(22); n != 4 || len(r) != 2 || r[0].IP != "127.0.0.1" || r[0].Count != 3 {
		t.Fatal(n, r)
	}
	if n, r := a.snapshot(33); n != 0 || len(r) != 0 {
		t.Fatal(n, r)
	}
}
