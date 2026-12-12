package reader

import (
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"time"

	"github.com/realli07kkk/kibikv/pkg/shake/client"
	"github.com/realli07kkk/kibikv/pkg/shake/log"
)

// ACK 和读取只共享本次连接。故障后必须先退出旧的 ACK 协程，不能把旧偏移写进新连接。
func (r *syncStandaloneReader) streamACK(c *client.Redis, stop <-chan struct{}) {
	defer c.Close()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-stop:
			return
		case <-r.ctx.Done():
			return
		case <-tick.C:
			if c.SetWriteDeadline(time.Now().Add(2*time.Second)) != nil ||
				c.TrySend("REPLCONF", "ACK", strconv.FormatInt(r.snapshotStat().AofAppliedOffset, 10)) != nil {
				return
			}
		}
	}
}

func (s syncStandaloneReaderStat) resumable() bool {
	return s.Status == kSyncAof && s.RDBApplied && s.ReplID != "" && s.CutoverOffset == nil &&
		s.AofReceivedOffset >= 0 && s.AofReceivedOffset == s.AofSentOffset && s.AofSentOffset == s.AofAppliedOffset
}

func (r *syncStandaloneReader) resume() (*client.Redis, error) {
	unconfirmed := errors.New("no fully acknowledged command boundary")
	// 仅等待已进入本地流水线的完整命令。半条命令、未提交事务、切流中或缺失全量确认均不能重放。
	s := r.snapshotStat()
	if s.Status != kSyncAof || !s.RDBApplied {
		return nil, unconfirmed
	}
	deadline := time.Now().Add(2 * time.Second)
	for !s.resumable() {
		if time.Now().After(deadline) || s.CutoverOffset != nil {
			return nil, unconfirmed
		}
		select {
		case <-r.ctx.Done():
			return nil, r.ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
		s = r.snapshotStat()
	}
	for i := s.ReconnectAttempts; i < r.opts.MaxReconnects; i++ {
		select {
		case <-r.ctx.Done():
			return nil, r.ctx.Err()
		case <-time.After((250 * time.Millisecond) << i):
		}
		if !r.snapshotStat().resumable() {
			return nil, unconfirmed
		}
		r.updateStat(func(t *syncStandaloneReaderStat) { t.ReconnectAttempts++ })
		log.Warnf("[%s] resuming at confirmed offset %d (attempt %d)", s.Name, s.AofAppliedOffset, i+1)
		next, end, err := r.opts.Reconnect(r.ctx, s.Address, s.ReplID, s.AofAppliedOffset)
		if err != nil {
			var network net.Error
			if errors.As(err, &network) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				continue
			}
			return nil, err
		}
		if end < s.AofAppliedOffset || !r.snapshotStat().resumable() || r.ctx.Err() != nil {
			next.Close()
			return nil, unconfirmed
		}
		r.updateStat(func(t *syncStandaloneReaderStat) {
			t.Reconnects++
			t.resumeEnd = end
			t.Recovering = t.AofAppliedOffset < end
		})
		return next, nil
	}
	return nil, fmt.Errorf("source reconnect budget exhausted (%d)", r.opts.MaxReconnects)
}
