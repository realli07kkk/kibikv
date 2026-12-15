package proxy

import (
	"fmt"
	"testing"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
)

// 不依赖调度碰巧乱序。先让两个 writer 都不消费队列，逐项记录请求实际使用的队列与次序。
// 主库另一条连接就绪时，仍在原队列上的写不能被后续读或写越过。
func TestPrimaryPipelineOrder(t *testing.T) {
	const key = "{k}a"
	for _, migrating := range []bool{false, true} {
		t.Run(fmt.Sprintf("migrating=%v", migrating), func(t *testing.T) {
			d, conns := parallelMSetRouter(t, key, migrating)
			s := &Session{Id: 1, config: d.config}
			conns[1].state.Set(0)
			var requests []*Request
			for i, command := range [][]string{{"SET", key, "first"}, {"SET", key, "last"}, {"GET", key}, {"INCR", key}, {"GET", key}} {
				r := newRequest()
				r.Multi = redisMultiBulk(command...)
				r.seed = s.nextSeed()
				if err := s.handleRequest(r, d); err != nil {
					t.Fatal(err)
				}
				requests = append(requests, r)
				conns[1].state.Set(stateConnected)
				if i == 2 {
					conns[0].state.Set(0)
				}
			}
			active := 0
			for _, bc := range conns {
				var n int
				for {
					r, ok := bc.queue.tryDequeue()
					if !ok {
						break
					}
					if n >= len(requests) || r != requests[n] {
						t.Errorf("第 %d 条命令不在预期队列位置", n)
					}
					n++
					bc.setResponse(r, redistest.OK(), nil)
				}
				if n != 0 {
					active++
					if n != len(requests) {
						t.Errorf("队列只有 %d/%d 条", n, len(requests))
					}
				}
			}
			if active != 1 {
				t.Errorf("同一 pipeline 使用了 %d 个主库队列", active)
			}
			for _, r := range requests {
				r.Batch.Wait()
				releaseRequest(r)
			}
		})
	}
}

// 不同会话仍能并行。覆盖原始帧与解析后的单键请求，以及拆分和合并两种多键路径。
func TestPrimaryAffinityAcrossCommands(t *testing.T) {
	for _, raw := range []bool{true, false} {
		for _, aggregate := range []bool{true, false} {
			t.Run(fmt.Sprintf("raw=%v/aggregate=%v", raw, aggregate), func(t *testing.T) {
				be := newKVBackend().serve(t)
				d := newTestRouterWith(t, be.Addr(), func(c *Config) {
					c.ProxyRawPassthrough = raw
					c.ProxyMultiKeyAggregate = aggregate
					c.BackendPrimaryParallel = 4
				})
				lanes := d.pool.primary.Get(be.Addr()).dbConns(0)
				waitUntil(t, func() bool {
					for _, bc := range lanes {
						if !bc.IsConnected() {
							return false
						}
					}
					return true
				})
				for range 4 {
					w := newWireSession(t, d, nil)
					var wire []byte
					for _, cmd := range [][]string{
						{"SET", "{x}a", "0"}, {"MSET", "{x}a", "1", "{x}b", "b"},
						{"GET", "{x}a"}, {"SET", "{x}a", "2"}, {"MGET", "{x}a", "{x}b"},
					} {
						wire = append(wire, rawRespCommand(cmd...)...)
					}
					w.send(wire)
					if got, want := string(w.readN(5)), "+OK\r\n+OK\r\n$1\r\n1\r\n+OK\r\n*2\r\n$1\r\n2\r\n$1\r\nb\r\n"; got != want {
						t.Fatalf("回复=%q", got)
					}
				}
				for _, bc := range lanes {
					if bc.flushes.Load() == 0 {
						t.Fatal("不同会话未分散到所有主库连接")
					}
				}
			})
		}
	}
}
