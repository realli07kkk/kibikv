package proxy

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"runtime"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

type outputRecorder struct {
	net.Conn
	wire bytes.Buffer
}

func (c *outputRecorder) Write(b []byte) (int, error) { return c.wire.Write(b) }

func TestIdleWriterSuffix(t *testing.T) {
	for _, tc := range []struct {
		name  string
		bytes int
		err   error
	}{{"complete", -1, nil}, {"unwritable", 0, nil}, {"partial", 9, nil}, {"error", 3, io.ErrClosedPipe}} {
		t.Run(tc.name, func(t *testing.T) {
			front, back := net.Pipe()
			defer back.Close()
			rec := &outputRecorder{Conn: front}
			if nonblockingTCPWriter(rec) != nil {
				t.Fatal("包装套接字不能直接写")
			}
			c := redis.NewConn(rec, 256, 256)
			defer c.Close()
			bc := &BackendConn{ctx: context.Background()}
			bc.initQueue()
			defer bc.Close()
			w := &backendOutput{conn: c, replies: newBackendReplies(3), write: func(p []byte) (int, error) {
				n := tc.bytes
				if n < 0 {
					n = len(p)
				}
				rec.wire.Write(p[:n])
				return n, tc.err
			}}
			bc.idle.Store(w)
			raw := rawRespCommand("SET", "k", "v")
			a := &Request{legacyTasks: NewRequestChanBuffer(2), rawRequest: true, OpStr: "SET", OpFlag: FlagWrite, Batch: &sync.WaitGroup{}}
			a.RawReq.Store(redis.NewRawBuffer(raw))
			b := &Request{legacyTasks: NewRequestChanBuffer(2), OpStr: "MGET", Multi: queryArgs("MGET", "k", "z"), splitCount: 2, Batch: &sync.WaitGroup{}}
			bc.splitBusy.Store(true)
			if !bc.tryIdleWrite([]*Request{a, b}) {
				t.Fatal("未取得空闲写权")
			}
			if tc.bytes >= 0 {
				if a.RawReq.Load() == nil || len(w.replies.ready) != 0 || bc.tryIdleWrite([]*Request{a}) || w.n != 2 || len(bc.notify) != 1 {
					t.Fatal("部分发送时已释放帧、提交回复或允许后续超车")
				}
				stop, err := bc.parkWriter(w, nil)
				if stop != (tc.err != nil) || (err != nil) != stop {
					t.Fatal("续写状态错误", stop, err)
				}
			} else {
				bc.idle.Store(nil)
			}
			want := append(raw, rawRespCommand("MGET", "k")...)
			want = append(want, rawRespCommand("MGET", "z")...)
			if tc.err != nil {
				want = want[:tc.bytes]
				if len(w.replies.ready) != 0 || !errors.Is(a.Err, ErrBackendConnReset) || !errors.Is(b.Err, ErrBackendConnReset) {
					t.Fatal("错误后复用了连接")
				}
			} else {
				if len(w.replies.ready) != 1 || w.replies.take() != a || w.replies.take() != b || bc.flushes.Load() != 1 {
					t.Fatal("交接顺序错误")
				}
				bc.setResponse(a, RespOK, nil)
				bc.setResponse(b, RespOK, nil)
			}
			a.Batch.Wait()
			b.Batch.Wait()
			if !bytes.Equal(rec.wire.Bytes(), want) || a.RawReq.Load() != nil || bc.splitBusy.Load() {
				t.Fatalf("重发、截断或引用未释放，得到 %q 预期 %q", rec.wire.Bytes(), want)
			}
		})
	}
}

func TestIdleWriterTCP(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("平台没有启用非阻塞写")
	}
	cfg := newProxyConfig()
	conn, bc := newConnPair(t, cfg)
	defer bc.Close()
	defer conn.Close()
	mustNoError(t, conn.Sock.SetDeadline(time.Now().Add(3*time.Second)))
	waitUntil(t, func() bool { return bc.idle.Load() != nil })
	wire := rawRespCommand("GET", "stock")
	r := &Request{legacyTasks: NewRequestChanBuffer(2), rawRequest: true, OpStr: "GET", Batch: &sync.WaitGroup{}}
	r.RawReq.Store(redis.NewRawBuffer(wire))
	bc.PushBack(r)
	if bc.queue.enqueuePos.Load() != 0 {
		t.Fatal("空闲 TCP 仍唤醒额外的发送协程")
	}
	second := &Request{OpStr: "DEL", OpFlag: FlagWrite, Multi: queryArgs("DEL", "stock"), Batch: &sync.WaitGroup{}}
	bc.PushBack(second)
	for _, op := range []string{"GET", "DEL"} {
		m, err := conn.DecodeMultiBulk()
		if err != nil || len(m) != 2 || string(m[0].Value) != op || string(m[1].Value) != "stock" {
			t.Fatal(op, err)
		}
	}
	mustNoError(t, conn.Encode(redis.NewBulkBytes([]byte("1")), false))
	mustNoError(t, conn.Encode(redis.NewInt([]byte("1")), true))
	r.Batch.Wait()
	second.Batch.Wait()
	rb := r.RawResp.Swap(nil)
	if rb == nil {
		t.Fatal(r.Err)
	}
	defer rb.Release()
	if string(rb.Bytes()) != "$1\r\n1\r\n" || second.Err != nil || second.Resp == nil || !second.Resp.IsInt() || bc.queue.enqueuePos.Load() != 1 {
		t.Fatal("直接与排队请求的回复错位")
	}
}

func TestIdleWriterFallback(t *testing.T) {
	for _, reason := range []string{"busy", "earlier", "size", "window", "acl", "resp3", "other_engine", "tracking", "canceled"} {
		t.Run(reason, func(t *testing.T) {
			front, back := net.Pipe()
			defer back.Close()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			bc := &BackendConn{ctx: ctx}
			bc.initQueue()
			defer bc.Close()
			c := redis.NewConn(front, 64, 64)
			defer c.Close()
			w := &backendOutput{conn: c, replies: newBackendReplies(2), write: func([]byte) (int, error) {
				t.Fatal("没有先退回普通路径")
				return 0, nil
			}}
			bc.idle.Store(w)
			r := &Request{legacyTasks: NewRequestChanBuffer(2), rawRequest: true, Batch: &sync.WaitGroup{}}
			key := "key"
			switch reason {
			case "busy":
				w.mu.Lock()
				defer w.mu.Unlock()
			case "earlier":
				bc.queue.tryEnqueue(&Request{})
			case "size":
				key = string(make([]byte, 65))
			case "window":
				w.replies.send([]*Request{{}, {}})
			case "acl":
				r.ACLIdentity = &SessionACLIdentity{}
			case "resp3":
				r.resp3 = true
			case "other_engine":
				r.legacyTasks = nil
			case "tracking":
				r.tracking = &trackingState{}
			case "canceled":
				cancel()
			}
			r.RawReq.Store(redis.NewRawBuffer(rawRespCommand("GET", key)))
			defer r.releaseRawReq()
			if bc.tryIdleWrite([]*Request{r}) || r.RawReq.Load() == nil || bc.entrants.Load() != 0 || w.n != 0 || c.WriteRoom() != 64 {
				t.Fatal("回退前接管了请求或污染了编码器")
			}
		})
	}
}

func TestIdleWriterCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	bc := &BackendConn{ctx: ctx}
	bc.initQueue()
	defer bc.Close()
	front, back := net.Pipe()
	defer back.Close()
	c := redis.NewConn(front, 128, 128)
	defer c.Close()
	inside, gate := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	defer release()
	w := &backendOutput{conn: c, replies: newBackendReplies(2), write: func([]byte) (int, error) {
		close(inside)
		<-gate
		return 0, nil
	}}
	stopped := make(chan bool, 1)
	go func() { stop, _ := bc.parkWriter(w, nil); stopped <- stop }()
	waitUntil(t, func() bool { return bc.idle.Load() != nil })
	r := &Request{legacyTasks: NewRequestChanBuffer(2), rawRequest: true, Batch: &sync.WaitGroup{}}
	r.RawReq.Store(redis.NewRawBuffer(rawRespCommand("INCR", "x")))
	accepted := make(chan bool, 1)
	go func() { accepted <- bc.tryIdleWrite([]*Request{r}) }()
	select {
	case <-inside:
	case <-time.After(time.Second):
		t.Fatal("没有进入写入")
	}
	cancel()
	waitUntil(t, func() bool { return bc.idle.Load() == nil })
	if len(stopped) != 0 || r.RawReq.Load() == nil {
		t.Fatal("提前释放正在写的连接或请求")
	}
	release()
	if !<-accepted || !<-stopped || r.Err != ErrBackendConnReset || r.RawReq.Load() != nil || len(w.replies.ready) != 0 {
		t.Fatal("取消时没有终止未完成的发送")
	}
	r.Batch.Wait()
}

// 用确定的停泊状态检查通知，不用计时推断协程是否被提前唤醒。
func TestPendingReplyNotification(t *testing.T) {
	for _, mode := range []string{"raw", "split", "reset", "early", "cache", "group", "local", "close"} {
		t.Run(mode, func(t *testing.T) {
			q := NewRequestChanBuffer(2)
			defer q.Close()
			q.parked.Store(true)
			bc := &BackendConn{}
			r := newRequest()
			defer releaseRequest(r)
			r.legacyTasks = q
			r.rawRequest = mode != "split" && mode != "local" && mode != "cache"
			r.rawReplyPending.Store(r.rawRequest || mode == "cache")
			if mode == "split" {
				r.splitCount = 2
				bc.splitBusy.Store(true)
			}
			if mode != "cache" && mode != "local" {
				bc.prepareEnqueue(r)
			}
			finish := func() {
				if mode == "reset" {
					bc.setResponse(r, nil, ErrBackendConnReset)
				} else if r.rawRequest {
					bc.setRawResponse(r, nil, ErrBackendConnReset)
				} else {
					bc.setResponse(r, RespOK, nil)
				}
			}
			if mode == "early" {
				finish()
			}
			second := &Request{}
			if mode == "group" {
				if !q.pushGroup([]*Request{r, second}) {
					t.Fatal("整组未入队")
				}
			} else if !q.PushBackTracked(r) {
				t.Fatal("未入队")
			}
			if mode != "early" && mode != "local" && mode != "cache" {
				if len(q.notify) != 0 || q.Buffered() == 0 {
					t.Error("在首条后端回复就绪前唤醒了写协程，或未登记队列占用")
				}
				if mode == "close" {
					q.Close()
					select {
					case <-q.closedCh:
					default:
						t.Fatal("关闭时未唤醒写协程")
					}
				}
				finish()
			}
			r.Batch.Wait()
			if len(q.notify) != 1 {
				t.Fatal("回复、拒绝或本地结果没有通知写协程")
			}
			q.parked.Store(false)
			var buf [2]*Request
			n := q.popBatchNonBlocking(buf[:])
			if n == 0 || buf[0] != r || (mode == "group") != (n == 2 && buf[1] == second) {
				t.Fatal("交付顺序发生变化")
			}
		})
	}
}

func TestPendingReplyArrival(t *testing.T) {
	for _, mode := range []string{"ready", "later", "second", "close"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				q := NewRequestChanBuffer(2)
				defer q.Close()
				bc := &BackendConn{}
				r := newRequest()
				r.legacyTasks = q
				bc.prepareEnqueue(r)
				local := &Request{}
				got := make(chan *Request, 2)
				go func() {
					var batch [2]*Request
					n := q.PopBatch(batch[:])
					for _, v := range batch[:n] {
						got <- v
					}
				}()
				synctest.Wait()
				if !q.parked.Load() {
					t.Fatal("消费者尚未停泊")
				}
				if mode == "ready" {
					bc.setResponse(r, RespOK, nil)
				}
				q.PushBack(r)
				synctest.Wait()
				if mode != "ready" && (!q.parked.Load() || q.awaiting.Load() != r || q.Buffered() != 1 || len(got) != 0) {
					t.Fatal("未等回复就取走了队首")
				}
				switch mode {
				case "second":
					q.PushBack(local)
				case "close":
					q.Close()
				}
				if mode != "ready" {
					bc.setResponse(r, nil, ErrBackendConnReset)
				}
				synctest.Wait()
				if len(got) == 0 || <-got != r || q.awaiting.Load() != nil || q.Buffered() != 0 {
					t.Fatal("队首请求丢失或没有归还通知")
				}
				if mode == "second" && (len(got) != 1 || <-got != local) {
					t.Fatal("第二条回复未顺序交付")
				}
				r.Batch.Wait()
				releaseRequest(r)
			})
		})
	}
}
