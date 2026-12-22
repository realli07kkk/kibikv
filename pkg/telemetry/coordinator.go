package telemetry

import (
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"google.golang.org/grpc/codes"
)

// RPCObserver 是可选接口，协调器无需依赖应用的 SDK Provider。
type RPCObserver interface {
	SetRPCObserver(func(time.Duration, uint32))
}

// 单个进程汇总，不带请求键、远端地址或错误文本。
type Coordinator struct {
	elapsed  Durations
	failures [codes.Unauthenticated + 1]atomic.Int64
}

func (c *Coordinator) Observe(d time.Duration, code uint32) {
	c.elapsed.Observe(d)
	if code >= uint32(len(c.failures)) {
		code = uint32(codes.Unknown)
	}
	if code != 0 {
		c.failures[code].Add(1)
	}
}
func (c *Coordinator) Collect(m *Snapshot) {
	m.Durations("kibikv_coordinator_rpc_duration_seconds", &c.elapsed)
	for i := 1; i < len(c.failures); i++ {
		m.Counter("kibikv_coordinator_rpc_failures_total", c.failures[i].Load(), attribute.String("code", codes.Code(i).String()))
	}
}
