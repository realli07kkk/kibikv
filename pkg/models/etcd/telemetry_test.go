package etcd

import (
	"context"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"testing"
	"time"
)

func TestOTelUnaryOutcome(t *testing.T) {
	c := &Client{metrics: new(rpcMetrics)}
	var got []uint32
	c.SetRPCObserver(func(d time.Duration, code uint32) {
		if d < 0 {
			t.Error(d)
		}
		got = append(got, code)
	})
	for _, code := range []codes.Code{codes.OK, codes.PermissionDenied, codes.Unavailable, codes.DeadlineExceeded} {
		err := status.Error(code, "private")
		invoke := func(context.Context, string, any, any, *grpc.ClientConn, ...grpc.CallOption) error { return err }
		if e := c.metrics.observe(t.Context(), "/private", nil, nil, nil, invoke); e != err {
			t.Fatal("rpc error changed")
		}
		if len(got) == 0 || got[len(got)-1] != uint32(code) {
			t.Fatal(got)
		}
	}
	c.SetRPCObserver(nil)
	if len(got) != 4 || c.CoordinatorStats().Timeouts != 1 || c.metrics.observer.Load() != nil {
		t.Fatal(got)
	}
}
