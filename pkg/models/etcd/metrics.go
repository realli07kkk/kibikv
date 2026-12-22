package etcd

import (
	"context"
	"sync/atomic"
	"time"

	pb "go.etcd.io/etcd/api/v3/etcdserverpb"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/realli07kkk/kibikv/pkg/models"
)

// 统计单次一元 RPC，含 SDK 内部重试。仅记录数值，避免将键、口令或请求体写入指标。
type rpcMetrics struct {
	observer                                                     atomic.Pointer[func(time.Duration, uint32)]
	requests, durationUS, timeouts, rejected, unknown, confirmed atomic.Uint64
}

func (m *rpcMetrics) observe(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoke grpc.UnaryInvoker, opts ...grpc.CallOption) error {
	start := time.Now()
	err := invoke(ctx, method, req, reply, cc, opts...)
	m.requests.Add(1)
	elapsed := time.Since(start)
	m.durationUS.Add(uint64(elapsed.Microseconds()))
	if f := m.observer.Load(); f != nil {
		code := status.Code(err)
		if err != nil && ctx.Err() != nil && code == codes.Unknown {
			code = status.FromContextError(ctx.Err()).Code()
		}
		(*f)(elapsed, uint32(code))
	}
	if err != nil {
		if status.Code(err) == codes.DeadlineExceeded || ctx.Err() == context.DeadlineExceeded {
			m.timeouts.Add(1)
		}
		switch Classify(err) {
		case KindRejected:
			m.rejected.Add(1)
		case KindUnknown:
			switch r := req.(type) {
			case *pb.DeleteRangeRequest, *pb.PutRequest:
				m.unknown.Add(1)
			case *pb.TxnRequest:
				for _, op := range r.Success {
					if op.GetRequestPut() != nil || op.GetRequestDeleteRange() != nil {
						m.unknown.Add(1)
						break
					}
				}
			}
		}
	}
	return err
}

// SetRPCObserver 只交付一元 RPC 的耗时和状态码。nil 解除观察。
func (c *Client) SetRPCObserver(fn func(time.Duration, uint32)) {
	if c.metrics == nil {
		return
	}
	if fn == nil {
		c.metrics.observer.Store(nil)
	} else {
		c.metrics.observer.Store(&fn)
	}
}

func (c *Client) CoordinatorStats() *models.CoordinatorStats {
	m := c.metrics
	if m == nil {
		return nil
	}
	return &models.CoordinatorStats{
		Requests:        m.requests.Load(),
		DurationUS:      m.durationUS.Load(),
		Timeouts:        m.timeouts.Load(),
		Rejected:        m.rejected.Load(),
		UnknownWrites:   m.unknown.Load(),
		ConfirmedWrites: m.confirmed.Load(),
	}
}
