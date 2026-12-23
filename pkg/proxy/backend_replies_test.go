package proxy

import (
	"context"
	"io"
	"net"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

func TestBackendReplyWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := newBackendReplies(4)
		// 第一批有三个请求和四个实际回复，第二批需要两个空位。
		batch := []*Request{{}, {splitCount: 2}, {}, {splitCount: 2}}
		q.send(batch[:3])
		if len(q.ready) != 1 || q.room() != 0 {
			t.Fatal("一组只交接一次，仍须保留四个位置", len(q.ready), q.room())
		}
		done := make(chan struct{})
		go func() {
			q.send(batch[3:])
			close(q.ready)
			close(done)
		}()
		synctest.Wait()
		for i, want := range batch {
			r := q.take()
			if r != want || r.nextReply != nil {
				t.Fatalf("请求 %d 出队错序或仍有后继引用", i)
			}
			synctest.Wait()
			select {
			case <-done:
				if i < 2 {
					t.Fatal("拆分帧尚未收齐就提前释放位置")
				}
			default:
				if i >= 2 {
					t.Fatal("可用位置没有唤醒发送者")
				}
			}
		}
		if q.take() != nil || q.room() != 4 || q.waiting.Load() {
			t.Fatal("关闭时位置没有完整归还")
		}
	})
}

// 写端仍持有旧连接的空闲写权并负责清理输入队列时，不能让客户端开始下一轮请求。
func TestBackendFailureWaitsForWriterRetirement(t *testing.T) {
	for _, tc := range []string{"raw", "resp", "split"} {
		t.Run(tc, func(t *testing.T) {
			front, back := net.Pipe()
			defer front.Close()
			conn := redis.NewConn(front, 256, 256)
			conn.BeginReader()
			bc := &BackendConn{ctx: context.Background()}
			q := newBackendReplies(4)
			req := &Request{rawRequest: tc == "raw"}
			if tc == "split" {
				req.OpStr, req.splitCount = "MGET", 2
			}
			q.send([]*Request{req})
			readerDone, exited := make(chan struct{}), make(chan struct{})
			go func() {
				bc.loopReader(q, conn, 0, nil, readerDone)
				close(exited)
			}()
			back.Close()
			select {
			case <-readerDone:
			case <-time.After(2 * time.Second):
				close(q.ready)
				t.Fatal("未通知旧写端退出")
			}
			early := req.IsDone()
			close(q.ready)
			<-exited
			if early || !req.IsDone() || req.Err == nil {
				t.Fatalf("错误回执时序异常 early=%v err=%v", early, req.Err)
			}
		})
	}
}

func TestBackendReplyDisconnect(t *testing.T) {
	front, back := net.Pipe()
	defer back.Close()
	defer front.Close()
	mustNoError(t, back.SetDeadline(time.Now().Add(time.Second)))
	conn := redis.NewConn(front, 256, 256)
	conn.BeginReader()
	bc := &BackendConn{ctx: context.Background()}
	bc.splitBusy.Store(true)
	q := newBackendReplies(4)
	// 第一组中途断开。第三项已经在读端的链上，最后一项还在等可用位置。
	req := []*Request{{}, {OpStr: "MSET", splitCount: 2}, {}, {OpStr: "MGET", splitCount: 2}}
	var wg sync.WaitGroup
	for _, r := range req {
		r.Batch = &wg
		bc.prepareEnqueue(r)
	}
	q.send(req[:3])
	go func() {
		q.send(req[3:])
		close(q.ready)
	}()
	done := make(chan error, 1)
	go func() { done <- bc.loopReader(q, conn, 0, nil, make(chan struct{})) }()
	if _, err := io.WriteString(back, "+OK\r\n+OK\r\n+O"); err != nil {
		t.Fatal(err)
	}
	back.Close()
	select {
	case e := <-done:
		if e == nil {
			t.Fatal("截断响应没有关闭读取")
		}
	case <-time.After(time.Second):
		t.Fatal("断流后读写协程互等")
	}
	if req[0].Err != nil || req[0].Resp == nil || string(req[0].Resp.Value) != "OK" || req[1].Err == nil ||
		req[2].Err != ErrBackendConnReset || req[3].Err != ErrBackendConnReset || q.room() != 4 || bc.splitBusy.Load() {
		t.Fatal("失去的回复被挪用或未归还窗口")
	}
	for _, r := range req {
		if !r.IsDone() || r.nextReply != nil {
			t.Fatal("没有完成交接")
		}
	}
	wg.Wait()
}

func TestBackendReplyDrain(t *testing.T) {
	for _, limit := range []int{0, 1, 2, 3, 8} {
		synctest.Test(t, func(t *testing.T) {
			q := newBackendReplies(limit)
			group := []*Request{{}, {}, {}, {}, {}}
			go func() {
				q.send(group[:1])
				q.send(group[1:])
				close(q.ready)
			}()
			synctest.Wait()
			// 与断流排空走相同的 take 路径，覆盖尚未发完及已经关闭两种情况。
			for i, want := range group {
				if got := q.take(); got != want || got.nextReply != nil {
					t.Fatalf("窗口 %d 在 %d 处丢失或错序", limit, i)
				}
			}
			if q.take() != nil || q.room() != limit {
				t.Fatal("残留", limit)
			}
		})
	}
}
