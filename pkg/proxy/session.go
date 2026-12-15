// Copyright 2016 CodisLabs. All Rights Reserved.
// Licensed under the MIT (MIT-LICENSE.txt) license.

package proxy

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
	"github.com/realli07kkk/kibikv/pkg/utils"
	"github.com/realli07kkk/kibikv/pkg/utils/errors"
	"github.com/realli07kkk/kibikv/pkg/utils/log"
	"github.com/realli07kkk/kibikv/pkg/utils/sync2/atomic2"
)

// sessionWriteBatchSize is the maximum number of already-queued requests the
// session writer drains from the SPSC request queue in one go. Responses are
// still ordered one by one; batching only amortizes the queue handoff.
const sessionWriteBatchSize = 128

// Session is one client connection.
//
// The per-request state below is written by a single goroutine (loopReader) and
// read atomically by whoever reports it (Session.String, CLIENT LIST, the stats
// collector), so a request no longer takes the session lock. Keep it that way:
// a plain field would need a mutex again, and a plain read of one of these
// fields would race with loopReader.
type Session struct {
	writes          *sessionWrites
	tracking        *trackingState // 只由有序读循环使用
	trackingFlags   atomic.Uint32
	lastWriteMS     atomic.Int64
	params          *runtimeParameters
	peerIP          netip.Addr
	clientNames     atomic.Pointer[clientNames]
	resp3           atomic.Bool
	tx              *transaction
	multiCount      atomic.Int32   // MULTI 期间为排队命令数加一，零值表示未进入事务。
	subscriptions   *subscriptions // 只由有序读循环持有
	subCounts       atomic.Pointer[subscriptionCounts]
	feed            *pushFeed
	disconnecting   atomic.Bool
	blocked         atomic.Bool
	reactorStopping *atomic.Bool
	reactorClose    func()
	owner           *Router
	Id              int64
	Conn            *redis.Conn

	Ops      atomic.Int64
	flow     connectionFlow
	pipeline pipelineFlow
	// Legacy 的写循环按序处理回复，只需要跟踪最近一次尚未完成缓存失效的写。
	pendingCacheWrite atomic.Pointer[Request]

	CreateUnix int64
	LastOpUnix atomic.Int64
	// lastOp holds a read-only pointer to the last command name (see
	// setLastOpStr); nil means no command has been recorded yet.
	lastOp atomic.Pointer[string]

	clientAddr struct {
		once          sync.Once
		remote, local string
	}
	localReplies struct {
		sync.Mutex
		pending int
		drained *sync.Cond
	}

	database atomic.Int32

	// seedBase is the random per-session offset of the request rotation seed
	// and seedSeq gives every request of the session its own seed.
	seedBase uint64
	seedSeq  atomic.Uint64

	quit bool
	exit sync.Once

	stats struct {
		// table holds the op counters of the commands in opTable, one fixed
		// slot per command. It is created on the first known command, so a
		// session that only sees other names never pays for it. Both
		// goroutines of the session write into it through atomic cells.
		table atomic.Pointer[sessionOpTable]
		// opmap holds the op counters of the command names outside opTable.
		// Such a name can be reached from loopReader and loopWriter, so mu
		// guards it; known commands never take mu on the request path.
		opmap map[string]*opStats
		mu    sync.Mutex

		total atomic2.Int64
		fails atomic2.Int64
		flush struct {
			n    atomic.Uint64
			nano atomic.Int64
		}
	}
	start sync.Once

	broken         atomic2.Bool
	config         *Config
	authBruteforce *AuthBruteforceGuard

	authorized  atomic.Bool
	aclIdentity *SessionACLIdentity
	aclBorrows  aclBorrows

	// frameDecoder decodes an AST out of an already scanned frame. Only
	// loopReader uses it; replyDecoder is the loopWriter counterpart for a
	// non-canonical raw reply. One decoder per goroutine keeps their scratch
	// buffers private.
	frameDecoder *redis.FrameDecoder
	replyDecoder *redis.FrameDecoder
}

func (s *Session) String() string {
	o := &struct {
		Ops        int64  `json:"ops"`
		CreateUnix int64  `json:"create"`
		LastOpUnix int64  `json:"lastop,omitempty"`
		RemoteAddr string `json:"remote"`
	}{
		s.Ops.Load(), s.CreateUnix, s.LastOpUnix.Load(),
		s.Conn.RemoteAddr(),
	}
	b, _ := json.Marshal(o)
	return string(b)
}

func NewSession(sock net.Conn, config *Config) *Session {
	return NewSessionWithAuthBruteforceGuard(sock, config, nil)
}

func NewSessionWithAuthBruteforceGuard(sock net.Conn, config *Config, guard *AuthBruteforceGuard) *Session {
	c := redis.NewConn(sock,
		config.SessionRecvBufsize.AsInt(),
		config.SessionSendBufsize.AsInt(),
	)
	c.ReaderTimeout = config.SessionRecvTimeout.Duration()
	c.WriterTimeout = config.SessionSendTimeout.Duration()
	c.SetKeepAlivePeriod(config.SessionKeepAlivePeriod.Duration())

	s := &Session{
		Id:             clientSessionID.Incr(),
		Conn:           c,
		config:         config,
		authBruteforce: guard,
		CreateUnix:     time.Now().Unix(),
		seedBase:       rand.Uint64(),
	}
	c.ClientBytes = &s.flow.io
	s.stats.opmap = make(map[string]*opStats, 16)
	log.Infof("session [%p] create: %s", s, s)
	return s
}

func (s *Session) CloseReaderWithError(err error) error {
	s.exit.Do(func() {
		if err != nil {
			log.Infof("session [%p] closed: %s, error: %s", s, s, err)
		} else {
			log.Infof("session [%p] closed: %s, quit", s, s)
		}
	})
	if s.feed != nil {
		s.feed.close()
	}
	s.releaseDedicated()
	return s.Conn.CloseReader()
}

func (s *Session) CloseWithError(err error) error {
	s.exit.Do(func() {
		if err != nil {
			log.Infof("session [%p] closed: %s, error: %s", s, s, err)
		} else {
			log.Infof("session [%p] closed: %s, quit", s, s)
		}
	})
	s.clearACLIdentity()
	s.broken.Set(true)
	s.releaseDedicated()
	// writer 退出时会等待 reader 关闭队列，先唤醒因大回复暂停的 reader。
	s.localReplies.Lock()
	if s.localReplies.drained != nil {
		s.localReplies.drained.Signal()
	}
	s.localReplies.Unlock()
	return s.Conn.Close()
}

var (
	ErrRouterNotOnline          = errors.New("router is not online")
	ErrTooManySessions          = errors.New("too many sessions")
	ErrTooManyPipelinedRequests = errors.New("too many pipelined requests")

	// errSessionClosed ends the reader when the SPSC queue is already closed,
	// i.e. the writer left and nobody can consume another request.
	errSessionClosed = errors.New("session closed")
)

var RespOK = redis.NewString([]byte("OK"))

// 在 IP / 连接准入后、解析 RESP 前限时握手，不允许阻塞 accept。
type handshakeGate struct {
	ctx     context.Context
	pending chan struct{}
}

func (g *handshakeGate) handshake(conn net.Conn) error {
	tc, ok := conn.(*tls.Conn)
	if !ok {
		return errors.New("expected encrypted connection")
	}
	select {
	case g.pending <- struct{}{}:
		defer func() { <-g.pending }()
	default:
		return errors.New("TLS handshake capacity reached")
	}
	ctx, cancel := context.WithTimeout(g.ctx, 5*time.Second)
	defer cancel()
	return tc.HandshakeContext(ctx)
}

func (s *Session) Start(d *Router) {
	s.start.Do(func() {
		s.owner = d
		s.params = d.parameters.Load()
		if v := s.params; v != nil {
			s.Conn.ReaderTimeout = v.recv
			s.Conn.WriterTimeout = v.send
		}
		incrSessions()

		if err := d.sessions.registry.register(s, s.maxClients()); err != nil {
			go func() {
				if d.handshakes == nil {
					s.Conn.Encode(redis.NewErrorf("%s", clientRejectMessage(err)), true)
				}
				s.CloseWithError(err)
				s.incrOpFails(nil, nil)
				s.flushOpStats(true)
			}()
			return
		}

		if !d.isOnline() {
			d.sessions.registry.unregister(s)
			go func() {
				if d.handshakes == nil {
					s.Conn.Encode(redis.NewErrorf("ERR router is not online"), true)
				}
				s.CloseWithError(ErrRouterNotOnline)
				s.incrOpFails(nil, nil)
				s.flushOpStats(true)
			}()
			return
		}

		d.sessions.admissions.accepted(s.Conn.RemoteAddr(), s.CreateUnix)
		tasks := NewRequestChanBuffer(1024)
		if s.config.PubSubEnabled || s.config.ClientTrackingEnabled {
			s.feed = &pushFeed{tasks: tasks}
		}

		// Both halves are about to start. Mark them before the goroutines exist
		// so a side that exits early and closes the connection never frees a
		// buffer the other side is still using (see backend.newBackendReader
		// for the same rule). Each goroutine still releases its own buffer when
		// it stops.
		s.Conn.BeginWriter()
		s.Conn.BeginReader()

		go func() {
			defer d.sessions.registry.unregister(s)
			defer utils.Recover("session writer")
			s.loopWriter(tasks, d)
		}()

		go func() {
			defer utils.Recover("session reader")
			defer tasks.Close()
			// If the writer already left, nobody will drain the queue any
			// more: the reader owns the remaining requests and releases the
			// buffers they hold.
			defer func() {
				if tasks.ConsumerGone() {
					tasks.PopFrontAllVoid(func(r *Request) {
						s.abandonRequest(r)
					})
				}
			}()
			s.loopReader(tasks, d)
		}()
	})
}

// loopReader cuts one command frame at a time out of the client stream.
//
// A frame that is a plain array-form command, whose slot is not locally
// handled and whose reply can be passed through verbatim, is written to the
// backend as raw bytes: no []*redis.Resp AST is built at all. Everything else
// (MGET/MSET/DEL/EXISTS, local commands, migration wrappers, the hot key cache
// and the mirror) decodes the AST from the scanned bytes and takes the old
// path. With proxy_raw_passthrough = false the scanner is not even created and
// the loop decodes the AST straight from the connection, exactly as before P6.
func (s *Session) loopReader(tasks *RequestChan, d *Router) (err error) {
	s.initPipeline(d)
	if s.pipeline.shared != nil {
		s.Conn.AdmitInput = s.pipeline.receive
		defer s.pipeline.discardInput(0)
	}
	defer func() {
		s.CloseReaderWithError(err)
		// This goroutine is the only reader: its buffer can go back now.
		s.Conn.ReleaseReader()
	}()
	if d != nil && d.handshakes != nil {
		if err := d.handshakes.handshake(s.Conn.Sock); err != nil {
			return err
		}
	}
	var (
		breakOnFailure = s.config.SessionBreakOnFailure
		maxPipelineLen = s.pipelineLimit()
		rawEnabled     = s.useRaw()
	)

	var scanner *redis.FrameScanner
	if rawEnabled {
		scanner = redis.NewFrameScanner(s.Conn.Decoder)
		s.frameDecoder = redis.NewFrameDecoder(8192)
	}

	for !s.quit {
		if !s.waitForPipeline() {
			return errSessionClosed
		}
		var (
			frame redis.ScannedFrame
			multi []*redis.Resp
		)
		if rawEnabled {
			var err error
			frame, err = scanner.Scan()
			if err != nil {
				return err
			}
			if frame.NArgs == 0 {
				s.pipeline.discardInput(s.Conn.BufferedInput())
				frame.Raw.Release()
				continue
			}
		} else {
			// The switch is off: decode exactly as before P6, with no frame
			// scanner and no borrowed buffer in the play.
			var err error
			multi, err = s.Conn.DecodeMultiBulk()
			if err != nil {
				return err
			}
			if len(multi) == 0 {
				s.pipeline.discardInput(s.Conn.BufferedInput())
				continue
			}
		}
		// 后端可以在扫描下一条命令期间补齐上一批大回复，分发前再查一次。
		if !s.waitForPipeline() {
			if rawEnabled {
				frame.Raw.Release()
			}
			return errSessionClosed
		}
		s.incrOpTotal()

		if tasks.Buffered() > maxPipelineLen {
			if rawEnabled {
				frame.Raw.Release()
			}
			return s.incrOpFails(nil, ErrTooManyPipelinedRequests)
		}

		// One coarse clock read per request feeds both the session accounting
		// and the request timestamp; the duration is later derived from the
		// same clock in incrOpStats, so no time.Now() remains on this path.
		now := redis.NowUnixNano()
		s.recordOperationStart(now)

		r := newRequest()
		if s.pipeline.shared != nil {
			s.trackInput(r, s.Conn.BufferedInput())
		}
		r.seed = s.nextSeed()
		r.Database = s.getDatabase()
		r.UnixNano = now
		if d != nil {
			r.latency = d.latency.sample()
		}

		var err error
		if rawEnabled {
			if opstr, flag, raw := s.rawFrameInfo(d, frame); raw {
				r.rawRequest = true
				r.RawKey = frame.HashKey
				// Ownership of the scanned frame moves to the request; the
				// backend writer (or setResponse on a drop) releases it.
				r.RawReq.Store(frame.Raw)
				err = s.handleRequestOp(r, d, opstr, flag)
			} else {
				m, derr := s.frameDecoder.DecodeMultiBulk(frame.Raw.Bytes())
				frame.Raw.Release()
				if derr != nil {
					releaseRequest(r)
					return derr
				}
				r.Multi = m
				err = s.handleRequest(r, d)
			}
		} else {
			r.Multi = multi
			err = s.handleRequest(r, d)
		}

		// 临时规则可能在写入途中启用，后续读必须等失效完成才能使用缓存。
		if r.mirrorRouted && !r.IsReadOnly() {
			s.pendingCacheWrite.Store(r)
		}
		if err != nil {
			r.Resp = requestErrorResponse(err)
			// A local reply: the scanned frame was never handed to a backend.
			r.releaseRawReq()
			r.rawRequest = false
			if !s.enqueueTask(tasks, r) {
				s.abandonRequest(r)
				return err
			}
			if breakOnFailure {
				return err
			}
		} else if !s.enqueueResponse(tasks, r) {
			s.abandonRequest(r)
			return errSessionClosed
		}
	}
	return nil
}

func (c *Config) sessionWriteHighWater() int {
	return max(256<<10, c.SessionSendBufsize.AsInt()*2)
}

// 只计入 reader 已经生成的本地大回复。转发请求的 Resp 由后端异步
// 填写，不能在 reader 中读取。CLIENT 按实际保留的缓冲区容量计费。
func (r *Request) localReplyBytes() int {
	if r.mirrorRouted {
		return 0
	}
	if r.push != nil {
		if r.push.unsolicited {
			return 0
		}
		return len(r.push.data)
	}
	if r.dedicatedReply {
		return int(mirrorRespSize(r.Resp))
	}
	if r.slotsMapping != nil {
		return len(r.slotsMapping.rawBytes)
	}
	switch r.OpStr {
	case "BLMOVE", "BLMPOP", "BLPOP", "BRPOP", "BRPOPLPUSH", "BZMPOP", "BZPOPMAX", "BZPOPMIN", "XREAD", "XREADGROUP":
		return int(mirrorRespSize(r.Resp))
	case "FUNCTION", "PUBSUB", "ZINTER", "ZUNION", "ZDIFF", "ZINTERCARD", "LCS", "TOUCH", "SINTER", "SUNION", "SDIFF", "SINTERCARD", "SCRIPT", "SCAN", "INFO", "OBJECT", "TIME", "MEMORY", "RANDOMKEY":
		return int(mirrorRespSize(r.Resp))
	case "CLUSTER", "SENTINEL":
		if r.Resp != nil && r.Resp.IsArray() {
			return int(mirrorRespSize(r.Resp))
		}
		fallthrough
	case "CLIENT", "ACL":
		if r.Resp != nil && r.Resp.IsBulkBytes() {
			return cap(r.Resp.Value)
		}
	}
	return 0
}

func (s *Session) enqueueResponse(tasks *RequestChan, r *Request) bool {
	n := r.localReplyBytes()
	r.accountLocal(n)
	if n == 0 {
		return s.enqueueTask(tasks, r)
	}
	b := &s.localReplies
	b.Lock()
	defer b.Unlock()
	if s.broken.IsTrue() || !s.enqueueTask(tasks, r) {
		return false
	}
	// 先入队再暂停，保证超过高水位的单条回复也能由 writer 消费。
	b.pending += n
	high := s.config.sessionWriteHighWater()
	if b.pending >= high {
		if b.drained == nil {
			b.drained = sync.NewCond(&b.Mutex)
		}
		for b.pending > high/2 && !s.broken.IsTrue() {
			b.drained.Wait()
		}
	}
	return true
}

func (s *Session) loopWriter(tasks *RequestChan, d *Router) (err error) {
	var remaining []*Request
	defer func() {
		s.CloseWithError(err)
		// 先关闭客户端并唤醒读循环，再处理已出队但尚未消费的后端写。
		for _, r := range remaining {
			s.abandonRequest(r)
		}
		tasks.PopFrontAllVoid(func(r *Request) {
			s.abandonRequest(r)
		})
		s.flushOpStats(true)
		// Only now is the write half finished; the buffer belongs to this
		// goroutine and can go back to the allocator.
		s.Conn.ReleaseWriter()
		// Tell the producer it owns any request that is still queued.
		tasks.SetConsumerGone()
	}()

	var (
		breakOnFailure = s.config.SessionBreakOnFailure
		maxPipelineLen = s.pipelineLimit()
	)

	p := s.Conn.FlushEncoder()
	p.MaxInterval = time.Millisecond
	p.MaxBuffered = maxPipelineLen / 2

	var pending latencyPending
	buf := make([]*Request, sessionWriteBatchSize)
	for {
		n := tasks.PopBatch(buf)
		if n == 0 {
			return nil
		}
		for i := 0; i < n; i++ {
			r := buf[i]
			buf[i] = nil
			var e error
			if r.push != nil && r.push.unsolicited {
				e = p.WriteRaw(r.push.data)
				if e == nil {
					e = p.Flush(i == n-1 && tasks.IsEmpty())
				}
				s.feed.sent(len(r.push.data))
			} else {
				e = s.writeResponse(r, d, p, tasks, i == n-1, breakOnFailure)
				if e == nil && (r.resumeFeed || r.push != nil && r.push.resume) {
					s.feed.resume()
				}
				s.flow.finished.Add(1)
			}
			if r.latency != nil || len(pending.traces) > 0 {
				pending.push(r.latency, 0)
				if e != nil || !p.Buffered() {
					pending.flush(0, e != nil)
				}
			}
			if e != nil {
				// 当前请求已经完成回复处理和记账，剩余请求交给退出路径。
				s.releaseAbandoned(r)
				remaining = buf[i+1 : n]
				return e
			}
			size := r.localReplyBytes()
			releaseRequest(r)
			if size > 0 {
				s.localReplyWritten(size)
			}
		}
	}
}

func (s *Session) localReplyWritten(size int) {
	b := &s.localReplies
	b.Lock()
	b.pending -= size
	if b.drained != nil && b.pending <= s.config.sessionWriteHighWater()/2 {
		b.drained.Signal()
	}
	b.Unlock()
}

// 后端仍可能持有请求。丢弃客户端回复不取消已发出的写，也不提前回收 Request。
func (s *Session) abandonRequest(r *Request) {
	if r.traffic != nil {
		r.traffic.run.dropped.Add(1)
	}
	if r.latency != nil {
		r.latency.trace.drop()
	}
	s.incrOpFails(r, nil)
	s.releaseAbandoned(r)
	if r.mirrorRouted && !r.IsReadOnly() && s.owner.hotKeyCacheEnabled() {
		// 写入期间仍可能回填旧值。等全部分片结束，再沿用正常回复的失效路径。
		r.Batch.Wait()
		if r.Coalesce != nil {
			_ = r.Coalesce()
		}
		s.finishCacheWrite(r, s.owner)
	}
}

// releaseAbandoned is abandonRequest without the fail accounting, for a request
// whose failure was already recorded.
func (s *Session) releaseAbandoned(r *Request) {
	r.abandoned.Store(true)
	r.releasePipeline()
	// 已入队的原始帧仍可能被后端 writer 读取，只有发送完成或后端清队列时
	// 才能归还。会话只负责尚未交给后端的请求帧。
	if !r.rawReplyPending.Load() {
		r.releaseRawReq()
	}
	if rb := r.RawResp.Swap(nil); rb != nil {
		rb.Release()
	}
}

// writeResponse writes one already-ordered backend reply to the client. isLast
// reports whether r is the last request of the current drained batch; the reply
// is flushed eagerly only when nothing else is queued behind it.
func (s *Session) writeResponse(r *Request, d *Router, p *redis.FlushEncoder, tasks *RequestChan, isLast, breakOnFailure bool) error {
	if r.rawReplyPending.Load() {
		// A raw request was handed to a backend: its reply arrives as frame
		// bytes that can go straight to the client.
		return s.writeRawResponse(r, d, p, tasks, isLast, breakOnFailure)
	}
	// A locally answered request never handed its scanned frame to a backend.
	r.releaseRawReq()
	resp, err := s.handleResponse(r)
	s.finishCacheWrite(r, d)
	if err != nil {
		resp = redis.NewErrorf("ERR handle response, %s", err)
		if breakOnFailure {
			s.Conn.Encode(resp, true)
			return s.incrOpFails(r, err)
		}
	}
	r.latency.readyResponse(r, resp.Type, resp, nil)
	r.traffic.finish(r, resp.Type, resp, nil)
	if r.push != nil {
		r.paceOutput(nil, int64(len(r.push.data)))
	} else {
		r.paceOutput(resp, 0)
	}
	// 主端结果已完成合并。镜像提交不依赖客户端 socket 可写或本批次 flush。
	if d != nil {
		d.mirrorResponded(r, resp)
	}
	fflush := isLast && tasks.IsEmpty()
	if raw := r.encodedReply(resp); raw != nil {
		// SLOTSMAPPING 快照和多条订阅确认已经编码。先刷出前序回复，保持顺序。
		if err := p.Flush(true); err != nil {
			return s.incrOpFails(r, err)
		}
		if err := s.writeRawResponseBytes(raw); err != nil {
			return s.incrOpFails(r, err)
		}
	} else {
		if err := p.Encode(resp); err != nil {
			return s.incrOpFails(r, err)
		}
		fflush = isLast && tasks.IsEmpty()
		if err := p.Flush(fflush); err != nil {
			return s.incrOpFails(r, err)
		}
	}
	s.incrOpStats(r, resp.Type)
	if fflush {
		s.flushOpStats(false)
	}
	return nil
}

// writeRawResponse writes one backend reply frame to the client verbatim. Any
// reply the connection framed non-canonically is decoded and re-encoded so the
// client-visible bytes match the AST path exactly.
func (s *Session) writeRawResponse(r *Request, d *Router, p *redis.FlushEncoder, tasks *RequestChan, isLast, breakOnFailure bool) error {
	r.Batch.Wait()
	s.finishCacheWrite(r, d)
	if err := r.Err; err != nil {
		r.latency.readyResponse(r, redis.TypeError, nil, nil)
		r.traffic.finish(r, redis.TypeError, nil, nil)
		resp := redis.NewErrorf("ERR handle response, %s", err)
		r.paceOutput(resp, 0)
		if breakOnFailure {
			s.Conn.Encode(resp, true)
			return s.incrOpFails(r, err)
		}
		if err := p.Encode(resp); err != nil {
			return s.incrOpFails(r, err)
		}
		fflush := isLast && tasks.IsEmpty()
		if err := p.Flush(fflush); err != nil {
			return s.incrOpFails(r, err)
		}
		s.incrOpStats(r, resp.Type)
		if fflush {
			s.flushOpStats(false)
		}
		return nil
	}

	rb := r.RawResp.Swap(nil)
	if rb == nil {
		return s.incrOpFails(r, ErrRespIsRequired)
	}
	r.latency.readyResponse(r, rb.Type, nil, rb.Bytes())
	r.traffic.finish(r, rb.Type, nil, rb.Bytes())
	r.paceOutput(nil, int64(len(rb.Bytes())))
	fflush := isLast && tasks.IsEmpty()
	if !rb.Canonical {
		if s.replyDecoder == nil {
			// Only a non-canonical reply needs it, so the switch-off path and
			// the common canonical case never allocate the scratch buffer.
			s.replyDecoder = redis.NewFrameDecoder(8192)
		}
		resp, err := s.replyDecoder.DecodeResp(rb.Bytes())
		if err != nil {
			rb.Release()
			return s.incrOpFails(r, err)
		}
		if err := p.Encode(resp); err != nil {
			rb.Release()
			return s.incrOpFails(r, err)
		}
		rb.Release()
		if err := p.Flush(fflush); err != nil {
			return s.incrOpFails(r, err)
		}
		s.incrOpStats(r, resp.Type)
		if fflush {
			s.flushOpStats(false)
		}
		return nil
	}
	typ, frame := rb.Type, rb.Bytes()
	// Copy the frame into the client's write buffer. Raw and AST-encoded
	// replies then share one ordered batch and one Flush, so a pipelined burst
	// costs one write instead of one per reply, and request order is preserved
	// by construction (the encoder is FIFO).
	if err := p.WriteRaw(frame); err != nil {
		rb.Release()
		return s.incrOpFails(r, err)
	}
	// The bytes now live in the encoder buffer: the reply frame can go back to
	// the pool before the flush happens.
	rb.Release()
	if err := p.Flush(fflush); err != nil {
		return s.incrOpFails(r, err)
	}
	s.incrOpStats(r, typ)
	if fflush {
		s.flushOpStats(false)
	}
	return nil
}

// writeRawResponseBytes writes pre-encoded RESP bytes straight to the client
// socket. The write goes through redis.Conn.WriteRaw, which keeps the same lazy
// write-deadline handling as the regular encoder path, so a cached reply keeps
// the same slow-client protection.
func (s *Session) writeRawResponseBytes(raw []byte) error {
	return s.Conn.WriteRaw(raw)
}

func (s *Session) handleResponse(r *Request) (*redis.Resp, error) {
	r.Batch.Wait()
	if r.Coalesce != nil {
		if err := r.Coalesce(); err != nil {
			return nil, err
		}
	}
	if err := r.Err; err != nil {
		return nil, err
	} else if r.Resp == nil {
		return nil, ErrRespIsRequired
	}
	if r.resp3 && !r.mirrorRouted && !r.dedicatedReply {
		return r.localReply3(), nil
	}
	return r.Resp, nil
}

func requestErrorResponse(err error) *redis.Resp {
	if err == errSlotLocked || err == errACLPoolFull {
		return redis.NewErrorf("%s", err)
	}
	return redis.NewErrorf("ERR handle request, %s", err)
}

func (s *Session) rejectMalformed() {
	s.rejectTransaction("")
	if s.tracking != nil {
		s.tracking.next = ""
	}
}

func (s *Session) handleRequest(r *Request, d *Router) error {
	opstr, flag, err := getOpInfo(r.Multi)
	if err != nil {
		s.rejectMalformed()
		return err
	}
	return s.handleRequestOp(r, d, opstr, flag)
}

// handleRequestOp runs one command whose name and flags are already known. It
// is shared by the AST path (which gets them from getOpInfo) and the raw path
// (which gets them from the frame scanner).
func (s *Session) handleRequestOp(r *Request, d *Router, opstr string, flag OpFlag) error {
	r.resp3 = s.resp3.Load()
	r.OpStr = opstr
	r.OpFlag = flag
	r.Broken = &s.broken
	// Pin the request to this session's routing stripe: every request of a
	// session is accounted on the same per-slot in-flight counter.
	r.SessionID = s.Id
	s.setLastOpStr(opstr)

	if t := s.tracking; t != nil {
		// CACHING 只作用于下一条前端请求，拒绝或本地作答也会消耗它。
		r.cacheNext, t.next = t.next, ""
		if transactionControl(opstr) || subscriptionControl(opstr) || r.mayBlock() || opstr == "AUTH" || opstr == "SELECT" || opstr == "HELLO" {
			r.Resp = redis.NewErrorf("ERR disable CLIENT TRACKING before changing session or blocking")
			return nil
		}
	}

	if s.subscriptions != nil && r.resp3 && (transactionControl(opstr) || opstr == "HELLO" || opstr == "AUTH" || opstr == "SELECT") {
		r.Resp = redis.NewErrorf("ERR cannot change connection state while subscribed")
		return nil
	}
	if s.subscriptions != nil && !r.resp3 && !subscriptionControl(opstr) && opstr != "PING" && opstr != "QUIT" && opstr != "RESET" {
		r.Resp = redis.NewErrorf("ERR only subscription commands, PING and QUIT are allowed in subscribed mode")
		return nil
	}
	if opstr == "CLUSTER" && d.clusterNodesDisabled() {
		s.rejectTransaction(opstr)
		return fmt.Errorf("command '%s' is not allowed", opstr)
	}
	if flag.IsNotAllowed() {
		if !d.optionalCommand(opstr) {
			s.rejectTransaction(opstr)
			return fmt.Errorf("command '%s' is not allowed", opstr)
		}
		r.OpFlag &^= FlagNotAllow
		if opstr == "SCRIPT" && len(r.Multi) > 1 && streamTokenEqual(r.Multi[1].Value, "EXISTS") {
			r.OpFlag = r.OpFlag&^FlagWrite | FlagMasterOnly
		}
	}

	switch opstr {
	case "RESET":
		return s.resetConnection(r, d)
	case "QUIT":
		return s.handleQuit(r)
	case "HELLO":
		if s.tx != nil {
			s.rejectTransaction(opstr)
			r.Resp = redis.NewErrorf("ERR HELLO during WATCH or MULTI")
			return nil
		}
		r.Resp = s.hello(r, d)
		return nil
	case "AUTH":
		if s.tx != nil {
			s.rejectTransaction(opstr)
			r.Resp = redis.NewErrorf("ERR cannot change identity during WATCH or MULTI")
			return nil
		}
		if s.getACLIdentity() != nil && !s.waitForPrevious(time.Now().Add(dedicatedIOTimeout)) {
			r.Resp = redis.NewErrorf("TRYAGAIN earlier commands still pending")
			return nil
		}
		s.releaseDedicated()
		s.writes = nil
		return s.handleAuth(r, d)
	}

	if d.aclAuthEnabled() {
		if !s.isACLAuthorized(d) {
			s.rejectTransaction(opstr)
			r.Resp = redis.NewErrorf("NOAUTH Authentication required")
			return nil
		}
		r.ACLIdentity = s.getACLIdentity()
	} else if !s.isAuthorized() {
		if s.config.SessionAuth != "" {
			r.Resp = redis.NewErrorf("NOAUTH Authentication required")
			return nil
		}
		s.setAuthorized(true)
	}

	if flag&FlagMayWrite != 0 {
		if e := d.checkExtension(r); e != nil {
			s.rejectTransaction(opstr)
			r.Resp = e
			return nil
		}
	}
	if !d.allowRequest(s, r) {
		if opstr == "MULTI" && s.tx == nil {
			s.failedMulti()
		} else if opstr == "WATCH" && s.tx == nil {
			s.tx = &transaction{failed: true}
		}
		s.rejectTransaction(opstr)
		return nil
	}
	if s.tracking != nil && !s.prepareTracked(r) {
		return nil
	}
	if d.config.writeBarriers() {
		if opstr == "WAIT" || opstr == "WAITAOF" {
			if s.tx != nil {
				s.rejectTransaction(opstr)
				r.Resp = redis.NewErrorf("ERR replication barrier not available during WATCH or MULTI")
				return nil
			}
			r.Resp = s.waitForWrites(d, r)
			return nil
		}
		if !r.IsReadOnly() || s.tx != nil || transactionControl(opstr) {
			if s.writes == nil {
				s.writes = &sessionWrites{router: d}
			}
			r.writes = s.writes
			r.writes.rejected = false
			if s.tx == nil && !transactionControl(opstr) && !s.waitForPrevious(time.Now().Add(dedicatedIOTimeout)) {
				r.Resp = redis.NewErrorf("TRYAGAIN earlier commands still pending")
				return nil
			}
		}
	}
	if s.tx != nil || transactionControl(opstr) {
		d.beginCacheWrite(r)
		d.startTraffic(r)
		r.dedicatedReply = true
		r.Resp = s.transactionCommand(d, r)
		return nil
	}
	if opstr == "ACL" {
		return s.handleRequestACL(r, d)
	}

	d.beginCacheWrite(r)
	d.startTraffic(r)
	err := s.handleRequestRoute(r, d)
	if err == nil && r.mirrorRouted && (r.writes == nil || !r.writes.rejected) && (r.tracking == nil || !r.tracking.rejected) {
		// The command passed every local check and was really handed to a
		// backend. Locally answered commands (SELECT, SLOTSMAPPING, hot key
		// cache hits, arity errors, ...) never set mirrorRouted and therefore
		// never reach the mirror.
		d.mirrorForwarded(r)
	}
	return err
}

// handleRequestRoute routes one already authorized command. It is the switch
// that used to live in handleRequest; handleRequest wraps it to hook the
// mirror on the forwarded path only.
func (s *Session) handleRequestRoute(r *Request, d *Router) error {
	if r.ACLIdentity != nil {
		r.borrows = &s.aclBorrows
		defer s.aclBorrows.release()
	}
	err := s.dispatchAuthorized(r, d)
	if err == errNoReplica {
		// 这是可重试的路由拒绝。走普通响应路径等待已发出的读子请求，不中断会话。
		r.Coalesce = nil
		r.Resp = redis.NewErrorf("TRYAGAIN %s", err)
		return nil
	}
	return err
}

func (s *Session) dispatchAuthorized(r *Request, d *Router) error {
	switch opstr := r.OpStr; opstr {
	case "SELECT":
		// DB-bound session: SELECT must return OK but never change the
		// routing db. ForcedDB is only set on ACL identities, so legacy
		// auth sessions are unaffected (their ACLIdentity is nil).
		if r.ACLIdentity != nil && r.ACLIdentity.ForcedDB != nil {
			r.Resp = RespOK
			return nil
		}
		if err := d.aclDryRunLocal(r); err != nil || r.Resp != nil {
			return err
		}
		return s.handleSelect(r)
	case "COMMAND":
		return d.commandMetadata(r)
	case "PING":
		if s.subscriptions != nil && !r.resp3 {
			if err := d.aclDryRunLocal(r); err != nil || r.Resp != nil {
				return err
			}
			r.Resp = subscriberPong(r.Multi)
			return nil
		}
		return s.handleRequestPing(r, d)
	case "SUBSCRIBE", "UNSUBSCRIBE", "PSUBSCRIBE", "PUNSUBSCRIBE", "SSUBSCRIBE", "SUNSUBSCRIBE":
		return s.subscribe(d, r)
	case "PUBLISH", "SPUBLISH":
		return d.publish(r)
	case "PUBSUB":
		if !d.config.PubSubEnabled {
			return d.dispatch(r)
		}
		r.Resp = s.runGlobalQuery(r, d.queryPubSub)
		return nil
	case "INFO":
		return s.handleRequestInfo(r, d)
	case "CLIENT":
		if err := d.aclDryRunLocal(r); err != nil || r.Resp != nil {
			return err
		}
		if d.config.ClientTrackingEnabled && s.trackingCommand(d, r) {
			return nil
		}
		if d.config.ClientUnblockEnabled && d.config.ClientExtensionsEnabled && len(r.Multi) > 1 && streamTokenEqual(r.Multi[1].Value, "UNBLOCK") {
			r.Resp = d.unblockClient(r)
			return nil
		}
		return d.sessions.registry.handleRequestClient(s, r)
	case "READONLY", "READWRITE", "SENTINEL":
		if err := d.aclDryRunLocal(r); err != nil || r.Resp != nil {
			return err
		}
		if opstr == "SENTINEL" {
			r.Resp = d.clusterNodes.sentinelEndpoint(r.Multi)
		} else if len(r.Multi) != 1 {
			r.Resp = redis.NewErrorf("ERR wrong number of arguments for '%s' command", opstr)
		} else {
			// 逻辑槽只发布等价的 Proxy 主入口，读模式握手无需切换共享连接状态。
			r.Resp = RespOK
		}
		return nil
	case "CLUSTER":
		if err := d.aclDryRunLocal(r); err != nil || r.Resp != nil {
			return err
		}
		return d.handleRequestCluster(r)
	case "GET":
		if r.rawRequest {
			return s.dispatchRaw(r, d)
		}
		if r.tracking != nil || s.pendingCacheWrite.Load() != nil {
			return d.dispatch(r)
		}
		return d.handleRequestGet(r)
	case "BLMOVE", "BLMPOP", "BLPOP", "BRPOP", "BRPOPLPUSH", "BZMPOP", "BZPOPMAX", "BZPOPMIN", "XREAD", "XREADGROUP":
		return s.waitingCommand(r, d)
	case "LOLWUT":
		return d.dispatchSlot(r, 0)
	case "RENAME", "RENAMENX", "MSETNX", "MSETEX", "SLOTSRESTORE", "BITOP", "RESTORE":
		return d.guardedWrite(r)
	case "MGET":
		if r.tracking != nil || s.pendingCacheWrite.Load() != nil {
			return s.handleRequestMGet(r, d)
		}
		return s.handleRequestMGetWithHotKeyCache(r, d)
	case "MSET":
		return d.handleRequestWithHotKeyCacheInvalidation(r, func() error {
			return s.handleRequestMSet(r, d)
		})
	case "DEL", "UNLINK":
		return d.handleRequestWithHotKeyCacheInvalidation(r, func() error {
			return s.handleRequestDel(r, d)
		})
	case "EXISTS":
		return s.handleRequestExists(r, d)
	case "SLOTSINFO":
		return s.handleRequestSlotsInfo(r, d)
	case "TIME":
		if err := d.aclDryRunLocal(r); err != nil || r.Resp != nil {
			return err
		}
		r.Resp = proxyTime(r)
		return nil
	case "FUNCTION":
		r.Resp = s.runGlobalQuery(r, d.functionStatus)
		return nil
	case "SCRIPT":
		r.Resp = s.runGlobalQuery(r, d.scriptCache)
		return nil
	case "RANDOMKEY":
		r.Resp = s.runGlobalQuery(r, d.globalRandomKey)
		return nil
	case "OBJECT", "MEMORY":
		return s.objectOrMemory(r, d)
	case "DBSIZE":
		r.Resp = s.runGlobalQuery(r, d.globalDBSize)
		return nil
	case "SCAN":
		r.Resp = s.runGlobalQuery(r, d.globalScan)
		return nil
	case "SLOTSSCAN":
		return s.handleRequestSlotsScan(r, d)
	case "SLOTSMAPPING":
		if err := d.aclDryRunLocal(r); err != nil || r.Resp != nil {
			return err
		}
		return s.handleRequestSlotsMapping(r, d)
	default:
		if spec, ok := checkedCommands[opstr]; ok {
			return s.handleChecked(r, d, spec)
		}
		if isStreamCommand(opstr) {
			return d.handleRequestStream(r)
		}
		if r.rawRequest {
			return s.dispatchRaw(r, d)
		}
		return d.handleRequestWithHotKeyCacheInvalidation(r, func() error {
			return d.dispatch(r)
		})
	}
}

// rawExcludedOps lists the commands that must keep the AST path even though
// they look like ordinary single-key commands. The first group is handled
// locally by Session; the second reads its hash key from a different argument
// index than argv[1] (see getHashKey), so the scanned HashKey would route it to
// the wrong slot.
var rawExcludedOps = map[string]struct{}{
	"SELECT": {}, "COMMAND": {}, "PING": {}, "INFO": {}, "CLIENT": {}, "CLUSTER": {}, "READONLY": {}, "READWRITE": {}, "SENTINEL": {},
	"HELLO": {}, "RESET": {}, "QUIT": {}, "AUTH": {}, "ACL": {},
	"RENAME": {}, "RENAMENX": {}, "MSETNX": {}, "MSETEX": {}, "SLOTSRESTORE": {}, "LOLWUT": {}, "BITOP": {}, "RESTORE": {},
	"MGET": {}, "MSET": {}, "DEL": {}, "UNLINK": {}, "EXISTS": {},
	"SCRIPT": {}, "TIME": {}, "RANDOMKEY": {}, "DBSIZE": {}, "SCAN": {}, "SLOTSINFO": {}, "SLOTSSCAN": {}, "SLOTSMAPPING": {},
}

// rawFrameInfo decides whether the scanned frame may skip the AST. It returns
// the command identity the AST path would have derived, and whether the raw
// path applies.
//
// The raw path is disabled by proxy_raw_passthrough and whenever a feature that
// needs the argv would change the client-visible result: the hot key cache
// (lookup, backfill and invalidation) and the command mirror. Both keep the
// exact old behavior instead of being partially reimplemented here.
func (s *Session) rawFrameInfo(d *Router, frame redis.ScannedFrame) (string, OpFlag, bool) {
	if d == nil || s.config == nil || !s.useRaw() || s.resp3.Load() || s.tx != nil || s.subscriptions != nil {
		return "", 0, false
	}
	if !frame.Canonical || len(frame.Op) == 0 {
		return "", 0, false
	}
	opstr, flag, ok := lookupRawOpInfo(frame.Op)
	if !ok || d.config.writeBarriers() && !flag.IsReadOnly() {
		return "", 0, false
	}
	if d.cacheNeedsDecode(s.getDatabase(), opstr, flag, frame.HashKey) {
		return "", 0, false
	}
	if d.mirror.Enabled() && d.mirror.acceptsKnown(flag) {
		return "", 0, false
	}
	if rawStats.enabled.Load() {
		rawStats.decided.Add(1)
	}
	return opstr, flag, true
}

// rawStats is the optional instrumentation the P6/P7 tests use to prove the raw
// path was really taken. It is off in production (one predictable atomic load
// per command).
var rawStats struct {
	enabled atomic.Bool
	decided atomic.Int64
}

func enableRawPassthroughStats() {
	rawStats.decided.Store(0)
	rawStats.enabled.Store(true)
}

func disableRawPassthroughStats() { rawStats.enabled.Store(false) }

func rawPassthroughDecisions() int64 { return rawStats.decided.Load() }

// lookupRawOpInfo 只接受已登记的原始帧命令，不保留借用的命令名。
func lookupRawOpInfo(op []byte) (string, OpFlag, bool) {
	var upper [MaxOpStrLen]byte
	if len(op) == 0 || len(op) > len(upper) {
		return "", 0, false
	}
	for i := range op {
		c := charmap[op[i]]
		if c == 0 {
			return "", 0, false
		}
		upper[i] = c
	}
	if info, ok := rawOps[string(upper[:len(op)])]; ok {
		return info.Name, info.Flag, true
	}
	return "", 0, false
}

// dispatchRaw routes a raw request. It takes the routing snapshot itself so the
// decision "raw bytes are safe here" is made against exactly the snapshot the
// request is forwarded under.
//
// Only the synchronous method is safe with r.Multi == nil: the semi-async
// migration wrapper reads r.Multi. The AST is therefore decoded from the
// already scanned frame only when the snapshot says the slot is semi-async,
// which keeps migration fencing and wrapper responses byte-identical.
func (s *Session) dispatchRaw(r *Request, d *Router) error {
	hkey := r.RawKey
	slot := &d.slots[int(Hash(hkey)%MaxSlotNum)]
	st, stripe := slot.acquireRoutingSnapshot(r)
	if st == nil {
		return errSlotLocked
	}
	if st.method.GetId() != models.ForwardSync {
		multi, err := s.rawMulti(r)
		if err != nil {
			stripe.inflight.Add(-1)
			return err
		}
		r.Multi = multi
		hkey = getHashKey(multi, r.OpStr)
	}
	r.SlotStripe = stripe
	queued, err := st.method.forward(slot, st, r, hkey)
	if !queued {
		r.SlotStripe = nil
		stripe.inflight.Add(-1)
	}
	if err == nil {
		r.mirrorRouted = true
		if queued {
			r.rawReplyPending.Store(true)
		}
	}
	return err
}

// rawMulti decodes the AST from the request frame that is still owned by r. It
// is only used on the semi-async fallback; the decoded values are independent
// copies, so releasing the frame afterwards is safe.
func (s *Session) rawMulti(r *Request) ([]*redis.Resp, error) {
	rb := r.RawReq.Load()
	if rb == nil {
		return nil, ErrRespIsRequired
	}
	return s.frameDecoder.DecodeMultiBulk(rb.Bytes())
}

func (s *Session) handleQuit(r *Request) error {
	s.quit = true
	r.Resp = RespOK
	return nil
}

func (s *Session) handleSelect(r *Request) error {
	if len(r.Multi) != 2 {
		r.Resp = redis.NewErrorf("ERR wrong number of arguments for 'SELECT' command")
		return nil
	}
	switch db, err := strconv.Atoi(string(r.Multi[1].Value)); {
	case err != nil:
		r.Resp = redis.NewErrorf("ERR invalid DB index")
	case db < 0 || db >= int(s.config.BackendNumberDatabases):
		r.Resp = redis.NewErrorf("ERR invalid DB index, only accept DB [0,%d)", s.config.BackendNumberDatabases)
	default:
		r.Resp = RespOK
		s.setDatabase(int32(db))
	}
	return nil
}

// 兼容原来的按地址探测。只有具有 host:port 结构的参数才作为地址，
// 未登记的地址不回退到随机节点。其余 PING 消息保留原始二进制内容。
func (s *Session) probeBackend(r *Request, d *Router) error {
	if len(r.Multi) > 1 && len(r.Multi[1].Value) <= 512 {
		addr := string(r.Multi[1].Value)
		if host, port, e := net.SplitHostPort(addr); e == nil && host != "" {
			if _, e := strconv.ParseUint(port, 10, 16); e == nil {
				copy(r.Multi[1:], r.Multi[2:])
				r.Multi = r.Multi[:len(r.Multi)-1]
				if !d.dispatchAddr(r, addr) {
					r.Resp = redis.NewErrorf("ERR backend server '%s' not found", errorToken([]byte(addr)))
				}
				return nil
			}
		}
	}
	if r.OpStr == "PING" && len(r.Multi) > 2 {
		r.Resp = redis.NewErrorf("ERR wrong number of arguments for 'ping' command")
		return nil
	}
	return d.dispatchSlot(r, time.Now().Nanosecond()%MaxSlotNum)
}

func (s *Session) handleRequestPing(r *Request, d *Router) error { return s.probeBackend(r, d) }

func (s *Session) handleRequestInfo(r *Request, d *Router) error {
	if len(r.Multi) > 1 && streamTokenEqual(r.Multi[1].Value, "AGGREGATE") {
		if !d.config.GlobalInfoEnabled {
			r.Resp = redis.NewErrorf("ERR backend server 'aggregate' not found")
			return nil
		}
		r.Resp = s.runGlobalQuery(r, d.globalInfo)
		return nil
	}
	return s.probeBackend(r, d)
}

// resolveMultiKey builds the P4 aggregation plan for n units of a multi-key
// command, unitKey returning the routing key of unit i. It returns nil when the
// switch is off or any unit cannot be aggregated, in which case the caller runs
// the ordinary per-key split unchanged: nothing has been queued at that point
// and no routing account is left behind.
//
// No sub-request is needed to plan: the units are resolved against the parent
// request, so a command that takes the zero-split fast path (or that falls back
// to the split path) never allocates the sub-request slice.
func (s *Session) resolveMultiKey(r *Request, d *Router, n int, unitKey func(i int) []byte) *multiKeyPlan {
	if !d.multikeyAggregateEnabled() {
		return nil
	}
	plan := newMultiKeyPlan(d, r.Seed16())
	for i := 0; i < n; i++ {
		plan.add(i, r, unitKey(i))
	}
	if len(plan.failed) != 0 || len(plan.groups) == 0 {
		plan.release()
		return nil
	}
	return plan
}

// forwardParentAsOneShard is the zero-split fast path: every key of the parent
// request resolved to one stable backend, so the parent argv is forwarded as-is
// on that connection (0 sub-requests, no Coalesce). The first routing account
// becomes the request's SlotStripe, exactly what slot.forward would have armed,
// and the remaining keys' accounts travel in aggFences; setResponse releases
// all of them, so the P2 fence still covers every key. The mirror sees the
// original argv once because the parent itself is the request that was routed.
func (s *Session) forwardParentAsOneShard(r *Request, g *multiKeyGroup) {
	r.aggFences = g.fences[1:]
	r.SlotStripe = g.fences[0]
	g.fences = nil
	g.read.commit(r)
	g.bc.PushBack(r)
	r.mirrorRouted = true
}

// dispatchMGetAggregated routes the missed keys of an MGET, assembling the
// reply into values (already holding any hot key cache hit) and backfilling the
// cache through tokens when it is non-nil. allowParentForward permits the
// zero-split fast path; it is off as soon as a key needs a cache backfill.
// sub and values may be nil: the command allocates them only when it really
// splits, so the fast path stays at 0 sub-requests and no Coalesce.
// handled=false means the caller must use the ordinary per-key split.
func (s *Session) dispatchMGetAggregated(r *Request, d *Router, sub []Request, missed []int, values []*redis.Resp, tokens []hotKeyCacheToken, allowParentForward bool) (bool, error) {
	plan := newMultiKeyPlan(d, r.Seed16())
	for _, i := range missed {
		plan.add(i, r, r.Multi[i+1].Value)
	}
	if len(plan.failed) != 0 {
		plan.release()
		return false, nil
	}
	if allowParentForward && len(plan.groups) == 1 {
		s.forwardParentAsOneShard(r, plan.groups[0])
		return true, nil
	}
	// The command really splits: only now are the sub-requests and the reply
	// assembly buffer allocated.
	if sub == nil {
		sub = r.MakeSubRequest(len(r.Multi) - 1)
	}
	if values == nil {
		values = make([]*redis.Resp, len(r.Multi)-1)
	}
	if err := plan.dispatch(sub, func(dst *Request, idx []int) {
		dst.Multi = make([]*redis.Resp, 0, 1+len(idx))
		dst.Multi = append(dst.Multi, r.Multi[0])
		for _, i := range idx {
			dst.Multi = append(dst.Multi, r.Multi[i+1])
		}
	}); err != nil {
		return true, err
	}
	r.mirrorRouted = true
	r.Coalesce = func() error {
		for _, g := range plan.groups {
			res := &sub[g.idx[0]]
			if err := res.Err; err != nil {
				return err
			}
			resp := res.Resp
			switch {
			case resp == nil:
				return ErrRespIsRequired
			case resp.IsError():
				// A merged command keeps the backend's native error, the
				// same shape a single-key MGET already returns.
				r.Resp = resp
				return nil
			case !resp.IsArray() || len(resp.Array) != len(g.idx):
				return fmt.Errorf("bad mget resp: %s array.len = %d", resp.Type, len(resp.Array))
			}
			for j, i := range g.idx {
				values[i] = resp.Array[j]
				if tokens != nil {
					d.hotKeyCacheStore(tokens[i], resp.Array[j])
				}
			}
		}
		r.Resp = redis.NewArray(values)
		return nil
	}
	return true, nil
}

func (s *Session) handleRequestMGet(r *Request, d *Router) error {
	var nkeys = len(r.Multi) - 1
	switch {
	case nkeys == 0:
		r.Resp = redis.NewErrorf("ERR wrong number of arguments for 'MGET' command")
		return nil
	case nkeys == 1:
		return d.dispatch(r)
	}
	// The aggregation decision is made without allocating anything: the fast
	// path forwards the parent argv, and the split path allocates the
	// sub-requests only when it really has to split.
	if d.multikeyAggregateEnabled() {
		missed := make([]int, nkeys)
		for i := range missed {
			missed[i] = i
		}
		if handled, err := s.dispatchMGetAggregated(r, d, nil, missed, nil, nil, true); handled {
			return err
		}
	}
	sub := r.MakeSubRequest(nkeys)
	for i := range sub {
		sub[i].Multi = []*redis.Resp{
			r.Multi[0],
			r.Multi[i+1],
		}
		if err := d.dispatch(&sub[i]); err != nil {
			return err
		}
	}
	// The parent itself never reaches a backend connection, so mark it as
	// routed for the mirror: the original multi-key argv is mirrored once.
	r.mirrorRouted = true
	r.Coalesce = func() error {
		var array = make([]*redis.Resp, len(sub))
		for i := range sub {
			if err := sub[i].Err; err != nil {
				return err
			}
			switch resp := sub[i].Resp; {
			case resp == nil:
				return ErrRespIsRequired
			case resp.IsArray() && len(resp.Array) == 1:
				array[i] = resp.Array[0]
			default:
				return fmt.Errorf("bad mget resp: %s array.len = %d", resp.Type, len(resp.Array))
			}
		}
		r.Resp = redis.NewArray(array)
		return nil
	}
	return nil
}

// dispatchSumPlan queues an aggregated DEL or EXISTS and sums the per-shard
// integer replies with redis.Btoi64, so a merged shard that counts more than
// nine keys is no longer misread as a single digit. The sub-requests are
// allocated here, i.e. only when the command really splits; the zero-split
// fast path forwards the parent argv and allocates nothing.
func (s *Session) dispatchSumPlan(r *Request, plan *multiKeyPlan, name string) error {
	if len(plan.groups) == 1 {
		s.forwardParentAsOneShard(r, plan.groups[0])
		return nil
	}
	sub := r.MakeSubRequest(len(r.Multi) - 1)
	if err := plan.dispatch(sub, func(dst *Request, idx []int) {
		dst.Multi = make([]*redis.Resp, 0, 1+len(idx))
		dst.Multi = append(dst.Multi, r.Multi[0])
		for _, i := range idx {
			dst.Multi = append(dst.Multi, r.Multi[i+1])
		}
	}); err != nil {
		return err
	}
	r.mirrorRouted = true
	r.Coalesce = func() error {
		var n int64
		for _, g := range plan.groups {
			res := &sub[g.idx[0]]
			if err := res.Err; err != nil {
				return err
			}
			resp := res.Resp
			switch {
			case resp == nil:
				return ErrRespIsRequired
			case resp.IsError():
				r.Resp = resp
				return nil
			case !resp.IsInt():
				return fmt.Errorf("bad %s resp: %s value.len = %d", name, resp.Type, len(resp.Value))
			}
			v, err := redis.Btoi64(resp.Value)
			if err != nil {
				return fmt.Errorf("bad %s resp: %s value = %q", name, resp.Type, resp.Value)
			}
			n += v
		}
		r.Resp = redis.NewInt(strconv.AppendInt(nil, n, 10))
		return nil
	}
	return nil
}

func (s *Session) handleRequestMSet(r *Request, d *Router) error {
	var nblks = len(r.Multi) - 1
	switch {
	case nblks == 0 || nblks%2 != 0:
		r.Resp = redis.NewErrorf("ERR wrong number of arguments for 'MSET' command")
		return nil
	case nblks == 2:
		return d.dispatch(r)
	}
	var npairs = nblks / 2
	if d.multikeyAggregateEnabled() {
		plan := s.resolveMultiKey(r, d, npairs, func(i int) []byte {
			return r.Multi[i*2+1].Value
		})
		if plan != nil {
			if len(plan.groups) == 1 {
				s.forwardParentAsOneShard(r, plan.groups[0])
				return nil
			}
			sub := r.MakeSubRequest(npairs)
			if err := plan.dispatch(sub, func(dst *Request, idx []int) {
				dst.Multi = make([]*redis.Resp, 0, 1+2*len(idx))
				dst.Multi = append(dst.Multi, r.Multi[0])
				for _, i := range idx {
					dst.Multi = append(dst.Multi, r.Multi[i*2+1], r.Multi[i*2+2])
				}
			}); err != nil {
				return err
			}
			r.mirrorRouted = true
			r.Coalesce = func() error {
				var last *redis.Resp
				for _, g := range plan.groups {
					res := &sub[g.idx[0]]
					if err := res.Err; err != nil {
						return err
					}
					resp := res.Resp
					switch {
					case resp == nil:
						return ErrRespIsRequired
					case resp.IsError():
						r.Resp = resp
						return nil
					case resp.IsString():
						last = resp
					default:
						return fmt.Errorf("bad mset resp: %s value.len = %d", resp.Type, len(resp.Value))
					}
				}
				r.Resp = last
				return nil
			}
			return nil
		}
	}
	sub := r.MakeSubRequest(npairs)
	for i := range sub {
		sub[i].Multi = []*redis.Resp{
			r.Multi[0],
			r.Multi[i*2+1],
			r.Multi[i*2+2],
		}
		if err := d.dispatchByHashKey(&sub[i], sub[i].Multi[1].Value); err != nil {
			return err
		}
	}
	// See handleRequestMGet: mirror the original argv once.
	r.mirrorRouted = true
	r.Coalesce = func() error {
		// 全部分片确认后才发布整条命令的结果，避免缓存广播误用前一片的 OK。
		var last *redis.Resp
		for i := range sub {
			if err := sub[i].Err; err != nil {
				return err
			}
			switch resp := sub[i].Resp; {
			case resp == nil:
				return ErrRespIsRequired
			case resp.IsString():
				last = resp
			default:
				return fmt.Errorf("bad mset resp: %s value.len = %d", resp.Type, len(resp.Value))
			}
		}
		r.Resp = last
		return nil
	}
	return nil
}

func (s *Session) handleRequestDel(r *Request, d *Router) error {
	var nkeys = len(r.Multi) - 1
	switch {
	case nkeys == 0:
		r.Resp = redis.NewErrorf("ERR wrong number of arguments for '%s' command", r.OpStr)
		return nil
	case nkeys == 1:
		return d.dispatch(r)
	}
	if d.multikeyAggregateEnabled() {
		if plan := s.resolveMultiKey(r, d, nkeys, func(i int) []byte {
			return r.Multi[i+1].Value
		}); plan != nil {
			return s.dispatchSumPlan(r, plan, r.OpStr)
		}
	}
	sub := r.MakeSubRequest(nkeys)
	for i := range sub {
		sub[i].Multi = []*redis.Resp{
			r.Multi[0],
			r.Multi[i+1],
		}
		if err := d.dispatch(&sub[i]); err != nil {
			return err
		}
	}
	// See handleRequestMGet: mirror the original argv once.
	r.mirrorRouted = true
	r.Coalesce = func() error {
		var n int64
		for i := range sub {
			if err := sub[i].Err; err != nil {
				return err
			}
			switch resp := sub[i].Resp; {
			case resp == nil:
				return ErrRespIsRequired
			case resp.IsInt():
				v, err := redis.Btoi64(resp.Value)
				if err != nil {
					return fmt.Errorf("bad del resp: %s value = %q", resp.Type, resp.Value)
				}
				n += v
			default:
				return fmt.Errorf("bad del resp: %s value.len = %d", resp.Type, len(resp.Value))
			}
		}
		r.Resp = redis.NewInt(strconv.AppendInt(nil, n, 10))
		return nil
	}
	return nil
}

func (s *Session) handleRequestExists(r *Request, d *Router) error {
	var nkeys = len(r.Multi) - 1
	switch {
	case nkeys == 0:
		r.Resp = redis.NewErrorf("ERR wrong number of arguments for 'EXISTS' command")
		return nil
	case nkeys == 1:
		return d.dispatch(r)
	}
	if d.multikeyAggregateEnabled() {
		if plan := s.resolveMultiKey(r, d, nkeys, func(i int) []byte {
			return r.Multi[i+1].Value
		}); plan != nil {
			return s.dispatchSumPlan(r, plan, "exists")
		}
	}
	sub := r.MakeSubRequest(nkeys)
	for i := range sub {
		sub[i].Multi = []*redis.Resp{
			r.Multi[0],
			r.Multi[i+1],
		}
		if err := d.dispatch(&sub[i]); err != nil {
			return err
		}
	}
	// See handleRequestMGet: mirror the original argv once.
	r.mirrorRouted = true
	r.Coalesce = func() error {
		var n int64
		for i := range sub {
			if err := sub[i].Err; err != nil {
				return err
			}
			switch resp := sub[i].Resp; {
			case resp == nil:
				return ErrRespIsRequired
			case resp.IsInt():
				v, err := redis.Btoi64(resp.Value)
				if err != nil {
					return fmt.Errorf("bad exists resp: %s value = %q", resp.Type, resp.Value)
				}
				n += v
			default:
				return fmt.Errorf("bad exists resp: %s value.len = %d", resp.Type, len(resp.Value))
			}
		}
		r.Resp = redis.NewInt(strconv.AppendInt(nil, n, 10))
		return nil
	}
	return nil
}

func (s *Session) handleRequestSlotsInfo(r *Request, d *Router) error {
	var addr string
	var nblks = len(r.Multi) - 1
	switch {
	case nblks != 1:
		r.Resp = redis.NewErrorf("ERR wrong number of arguments for 'SLOTSINFO' command")
		return nil
	default:
		addr = string(r.Multi[1].Value)
		copy(r.Multi[1:], r.Multi[2:])
		r.Multi = r.Multi[:nblks]
	}
	if !d.dispatchAddr(r, addr) {
		r.Resp = redis.NewErrorf("ERR backend server '%s' not found", addr)
		return nil
	}
	return nil
}

func (s *Session) handleRequestSlotsScan(r *Request, d *Router) error {
	var nblks = len(r.Multi) - 1
	switch {
	case nblks <= 1:
		r.Resp = redis.NewErrorf("ERR wrong number of arguments for 'SLOTSSCAN' command")
		return nil
	}
	switch slot, err := redis.Btoi64(r.Multi[1].Value); {
	case err != nil:
		r.Resp = redis.NewErrorf("ERR parse slotnum '%s' failed, %s", r.Multi[1].Value, err)
		return nil
	case slot < 0 || slot >= MaxSlotNum:
		r.Resp = redis.NewErrorf("ERR parse slotnum '%s' failed, out of range", r.Multi[1].Value)
		return nil
	default:
		return d.dispatchSlot(r, int(slot))
	}
}

func (s *Session) handleRequestSlotsMapping(r *Request, d *Router) error {
	var nblks = len(r.Multi) - 1
	switch {
	case nblks >= 2:
		r.Resp = redis.NewErrorf("ERR wrong number of arguments for 'SLOTSMAPPING' command")
		return nil
	}
	if nblks == 0 {
		r.slotsMapping = d.slotsMappingResponse()
		if r.resp3 {
			r.slotsMapping = r.slotsMapping.forRESP3()
		}
		r.Resp = r.slotsMapping.resp
		return nil
	}
	switch slot, err := redis.Btoi64(r.Multi[1].Value); {
	case err != nil:
		r.Resp = redis.NewErrorf("ERR parse slotnum '%s' failed, %s", r.Multi[1].Value, err)
		return nil
	case slot < 0 || slot >= MaxSlotNum:
		r.Resp = redis.NewErrorf("ERR parse slotnum '%s' failed, out of range", r.Multi[1].Value)
		return nil
	default:
		r.Resp = marshalSlotToResp(d.GetSlot(int(slot)))
		if r.resp3 {
			r.Resp = typedNulls(r.Resp)
		}
		return nil
	}
}

// marshalSlotToResp builds the single-slot SLOTSMAPPING representation. It is
// used both by the argument-taking form and, via marshalSlotsToResp, by the
// cached no-argument form, so all forms stay byte-identical.
func marshalSlotToResp(m *models.Slot) *redis.Resp {
	if m == nil {
		return redis.NewArray(nil)
	}
	var replicaGroups []*redis.Resp
	for i := range m.ReplicaGroups {
		var group []*redis.Resp
		for _, addr := range m.ReplicaGroups[i] {
			group = append(group, redis.NewString([]byte(addr)))
		}
		replicaGroups = append(replicaGroups, redis.NewArray(group))
	}
	return redis.NewArray([]*redis.Resp{
		redis.NewString([]byte(strconv.Itoa(m.Id))),
		redis.NewString([]byte(m.BackendAddr)),
		redis.NewString([]byte(m.MigrateFrom)),
		redis.NewArray(replicaGroups),
	})
}

func marshalSlotsToResp(slots []*models.Slot) *redis.Resp {
	array := make([]*redis.Resp, len(slots))
	for i, m := range slots {
		array[i] = marshalSlotToResp(m)
	}
	return redis.NewArray(array)
}

func (s *Session) incrOpTotal() {
	s.stats.total.Incr()
}

// recordOperationStart accounts one request: the operation counter and the
// second of its last operation. Only loopReader calls it.
func (s *Session) recordOperationStart(unixNano int64) {
	s.Ops.Add(1)
	sec := unixNano / int64(time.Second)
	s.flow.start(sec)
	s.LastOpUnix.Store(sec)
}

// nextSeed returns the rotation seed for the next request of this session. The
// random per-session base decorrelates concurrent sessions, while the atomic
// sequence keeps every request on its own seed: consecutive requests, and
// requests that happen to share one UnixNano, still get different seeds.
func (s *Session) nextSeed() uint32 {
	return uint32(s.seedBase) + uint32(s.seedSeq.Add(1))
}

// opStrIntern interns one read-only command name pointer per known command, so
// a session can publish its last command with an atomic pointer store (no lock,
// no per-request string header allocation). It is built once after opTable is
// complete and is only read afterwards.
var opStrIntern struct {
	once sync.Once
	m    map[string]*string
}

func internOpStr(opstr string) *string {
	opStrIntern.once.Do(func() {
		m := make(map[string]*string, len(opTable))
		for name := range opTable {
			m[name] = &name
		}
		opStrIntern.m = m
	})
	if p, ok := opStrIntern.m[opstr]; ok {
		return p
	}
	return unknownOpStr(opstr)
}

// unknownOpStr gives an unknown command its own stable pointer. getOpInfo
// already allocated the name itself, so this adds one string header. It lives
// in its own function so the common path in internOpStr does not make its
// parameter escape.
func unknownOpStr(opstr string) *string {
	return &opstr
}

// setLastOpStr publishes the command name reported by CLIENT LIST. Only
// loopReader calls it; readers load the pointer atomically.
func (s *Session) setLastOpStr(opstr string) {
	if p := s.lastOp.Load(); p != nil && *p == opstr {
		// The command did not change: the published pointer already points at
		// this exact name.
		return
	}
	s.lastOp.Store(internOpStr(opstr))
}

// lastOpStr returns the last command name, or "" if no command was recorded.
func (s *Session) lastOpStr() string {
	if p := s.lastOp.Load(); p != nil {
		return *p
	}
	return ""
}

func (s *Session) getDatabase() int32 {
	return s.database.Load()
}

func (s *Session) setDatabase(database int32) {
	if s.database.Swap(database) != database {
		s.writes = nil
		s.releaseDedicated()
	}
}

func (s *Session) isAuthorized() bool {
	return s.authorized.Load()
}

func (s *Session) setAuthorized(authorized bool) {
	s.authorized.Store(authorized)
}

// getOpStats returns the counter cell of opstr for this session, creating it on
// first use.
//
// A command known to opTable has a fixed slot, so the request path is an array
// index plus two atomic loads: loopReader (failures) and loopWriter (replies)
// bump the same cell without a lock, which is what keeps the accounting of one
// session race-free. A name outside opTable takes the session's stats lock,
// exactly like the mirror's unknown-command counters.
func (s *Session) getOpStats(opstr string) *opStats {
	if id, ok := opCommandTable()[opstr]; ok {
		return s.knownOpStats(id)
	}
	return s.otherOpStats(opstr)
}

// knownOpStats returns the cell of the command with the given opTable id.
func (s *Session) knownOpStats(id int) *opStats {
	tbl := s.stats.table.Load()
	if tbl == nil {
		tbl = s.initOpStatsTable()
	}
	if e := tbl.slots[id].Load(); e != nil {
		return e
	}
	return s.createOpStats(tbl, id)
}

// initOpStatsTable allocates the session's fixed op-stats table. It runs once,
// on the first known command.
func (s *Session) initOpStatsTable() *sessionOpTable {
	// Publish the command names the table is sized and labelled from.
	opCommandTable()
	s.stats.mu.Lock()
	defer s.stats.mu.Unlock()
	if tbl := s.stats.table.Load(); tbl != nil {
		return tbl
	}
	tbl := newSessionOpTable()
	s.stats.table.Store(tbl)
	return tbl
}

// createOpStats publishes the cell of the command with the given id. Both
// goroutines of a session can reach this on the first use of a command; the
// lock lets one of them create the cell and makes the other observe it, so a
// cell is never replaced and no increment goes to a discarded counter.
func (s *Session) createOpStats(tbl *sessionOpTable, id int) *opStats {
	s.stats.mu.Lock()
	defer s.stats.mu.Unlock()
	if e := tbl.slots[id].Load(); e != nil {
		return e
	}
	// opCommandNames is published by the opCommandTable call in getOpStats,
	// which happens before this on the same goroutine.
	e := &opStats{opstr: opCommandNames[id]}
	tbl.slots[id].Store(e)
	tbl.used = append(tbl.used, e)
	return e
}

// otherOpStats returns the cell of a command name outside opTable.
func (s *Session) otherOpStats(opstr string) *opStats {
	s.stats.mu.Lock()
	defer s.stats.mu.Unlock()
	if e := s.stats.opmap[opstr]; e != nil {
		return e
	}
	if s.stats.opmap == nil {
		s.stats.opmap = make(map[string]*opStats, 16)
	}
	e := &opStats{opstr: opstr}
	s.stats.opmap[opstr] = e
	return e
}

func (s *Session) incrOpStats(r *Request, t redis.RespType) {
	e := s.getOpStats(r.OpStr)
	e.calls.Incr()
	// Both ends of the duration come from the coarse clock, so the difference
	// is quantised to 1ms but unbiased: the tick phase is uniformly distributed
	// over the requests, which keeps the reported average exact over many
	// calls while removing a time.Now() from every response. A non-positive
	// difference (same tick, or a wall-clock step between the two reads) is
	// not credited, so the accumulated total never goes backwards.
	if d := redis.NowUnixNano() - r.UnixNano; d > 0 {
		e.nsecs.Add(d)
	}
	switch t {
	case redis.TypeError, redis.TypeBlobError:
		if !r.SkipRedisErrorStats {
			e.redis.errors.Incr()
		}
	}
}

func (s *Session) incrOpFails(r *Request, err error) error {
	if r != nil {
		e := s.getOpStats(r.OpStr)
		e.fails.Incr()
	} else {
		s.stats.fails.Incr()
	}
	return err
}

func (s *Session) flushOpStats(force bool) {
	var nano = redis.NowUnixNano()
	if !force {
		const period = int64(time.Millisecond) * 100
		if d := nano - s.stats.flush.nano.Load(); d < period {
			return
		}
	}
	s.stats.flush.nano.Store(nano)

	incrOpTotal(s.stats.total.Swap(0))
	incrOpFails(s.stats.fails.Swap(0))

	// mu keeps the traversal stable while the other goroutine adds a command
	// to the unknown-name map. The cells themselves are atomic, so a request
	// increment that lands during the pass is either counted here or by the
	// next flush, never both and never lost.
	s.stats.mu.Lock()
	var tracked = len(s.stats.opmap)
	if tbl := s.stats.table.Load(); tbl != nil {
		tracked += len(tbl.used)
		for _, e := range tbl.used {
			flushOpStatsCell(e)
		}
	}
	for _, e := range s.stats.opmap {
		flushOpStatsCell(e)
	}
	var n = s.stats.flush.n.Add(1)
	if tracked > 32 && (n%16384) == 0 {
		// Legacy recycle point. The fixed table is bounded by opTable, so only
		// the growable part is dropped, and only cells that are idle after the
		// flush above: recycling is a memory heuristic, it never discards a
		// counter.
		for opstr, e := range s.stats.opmap {
			if e.idle() {
				delete(s.stats.opmap, opstr)
			}
		}
	}
	s.stats.mu.Unlock()
}

// flushOpStatsCell adds one session cell to the process-wide counters when it
// recorded anything since the previous flush.
func flushOpStatsCell(e *opStats) {
	if e.calls.Int64() != 0 || e.fails.Int64() != 0 {
		incrOpStats(e)
	}
}
