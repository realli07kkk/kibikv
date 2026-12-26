// Copyright 2016 CodisLabs. All Rights Reserved.
// Licensed under the MIT (MIT-LICENSE.txt) license.

package proxy

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
	"github.com/realli07kkk/kibikv/pkg/utils"
	"github.com/realli07kkk/kibikv/pkg/utils/errors"
	"github.com/realli07kkk/kibikv/pkg/utils/log"
	"github.com/realli07kkk/kibikv/pkg/utils/sync2/atomic2"
)

const (
	stateConnected = iota + 1
	stateDataStale
)

// backendConnState is the atomic lifecycle of a BackendConn. A connection is
// either open (producers may enqueue) or closed (producers are rejected and
// queued requests are failed with ErrBackendConnReset).
const (
	backendConnOpen int32 = iota
	backendConnClosed
)

const (
	// backendInputQueueSize is the bounded MPSC ring capacity per connection.
	// It matches the previous buffered input channel: when the backend cannot
	// keep up, producers block instead of growing the queue without bound.
	backendInputQueueSize = 1024
	// backendWriteBatchSize is the maximum number of requests loopWriter
	// dequeues and encodes in one pass before a single Flush.
	backendWriteBatchSize = 256
)

// backendQueueNode is one slot of the MPSC ring. sequence is the classic
// Vyukov enqueue/dequeue handshake: a producer may claim a slot when
// sequence == position, and the consumer may take it when sequence == position+1.
type backendQueueNode struct {
	sequence atomic.Uint64
	request  *Request
}

// backendQueue is a bounded multi-producer/single-consumer ring with a single
// atomic CAS on the producer path (lock-free, no mutex, no channel lock). The
// single consumer owns dequeuePos. Wrap dequeue in BackendConn.queueMu so the
// writer and the close/retry drain never run concurrently.
//
// Layout: enqueuePos is written by the producers, dequeuePos by the consumer,
// and each is followed by a full cache-line pad so the two counters never share
// a line (the same pattern as slotStripe in slots.go and requestRing/RequestChan
// in request.go). mask and nodes are placed after dequeuePos's pad: they are
// read by both sides but written only once by newBackendQueue, so keeping them
// out of the counters' lines means neither the producer's CAS nor the
// consumer's store invalidates the line the other side reads them from.
type backendQueue struct {
	enqueuePos atomic.Uint64
	_          [56]byte // pad enqueuePos to its own 64-byte cache line

	dequeuePos atomic.Uint64
	_          [56]byte // pad dequeuePos to its own 64-byte cache line

	// mask and nodes are immutable after newBackendQueue, so the producer's
	// CAS on enqueuePos and the consumer's store to dequeuePos never bounce
	// the line that holds them.
	mask  uint64
	nodes []backendQueueNode
}

func newBackendQueue(capacity int) *backendQueue {
	size := 1
	for size < capacity {
		size <<= 1
	}
	q := &backendQueue{mask: uint64(size - 1), nodes: make([]backendQueueNode, size)}
	for i := range q.nodes {
		q.nodes[i].sequence.Store(uint64(i))
	}
	return q
}

// tryEnqueue returns the reserved position and true on success, or false when
// the ring is full. dif < 0 means the slot has not been recycled by the
// consumer yet; dif > 0 means another producer claimed it and we must retry.
func (q *backendQueue) tryEnqueue(r *Request) (uint64, bool) {
	for {
		pos := q.enqueuePos.Load()
		node := &q.nodes[pos&q.mask]
		dif := int64(node.sequence.Load()) - int64(pos)
		switch {
		case dif == 0:
			if q.enqueuePos.CompareAndSwap(pos, pos+1) {
				r.acceptCost(q)
				node.request = r
				node.sequence.Store(pos + 1)
				return pos, true
			}
		case dif < 0:
			return 0, false
		}
	}
}

func (q *backendQueue) tryDequeue() (*Request, bool) {
	pos := q.dequeuePos.Load()
	node := &q.nodes[pos&q.mask]
	if node.sequence.Load() != pos+1 {
		return nil, false
	}
	r := node.request
	node.request = nil
	// Publish the recycled slot before advancing the consumer index so a
	// producer waiting at pos+cap can claim it immediately.
	node.sequence.Store(pos + q.mask + 1)
	q.dequeuePos.Store(pos + 1)
	return r, true
}

func (q *backendQueue) length() int {
	enq, deq := q.enqueuePos.Load(), q.dequeuePos.Load()
	if enq <= deq {
		return 0
	}
	return int(enq - deq)
}

func (q *backendQueue) full() bool {
	return q.length() >= len(q.nodes)
}

type BackendConn struct {
	metrics *backendMetrics
	lane    *aclLane
	resp3   bool
	twinMu  sync.Mutex
	twin    atomic.Pointer[BackendConn]
	stop    sync.Once
	ctx     context.Context
	cancel  context.CancelFunc
	addr    string
	mirror  *mirrorSink

	// queue is the MPSC input ring. queueMu serializes the single consumer
	// (loopWriter) with the retry/close drains; notify is a 1-buffered wakeup
	// written only when a request becomes the head of an otherwise idle queue.
	queue    *backendQueue
	queueMu  sync.Mutex
	notify   chan struct{}
	spaceMu  sync.Mutex
	spaceCon *sync.Cond
	spaceWtr atomic.Int32

	// entrants counts producers that passed the open check and may still
	// enqueue. Close waits for it to reach zero before its final drain, so no
	// request can be enqueued after the drain and then lost.
	entrants atomic.Int64
	// lifecycle is backendConnOpen or backendConnClosed.
	lifecycle atomic.Int32
	// flushes counts forced backend writes; exposed for batching benchmarks.
	flushes atomic.Int64
	// 一条连接至多有一个逐键拆分批次，包含排队到读完最后一条回复的时间。
	splitBusy atomic.Bool
	idle      atomic.Pointer[backendOutput]

	retry struct {
		fails int
		delay Delay
	}
	state atomic2.Int64
	probe struct {
		sync.Mutex
		pending *Request
	}

	config *Config
	auth   RedisAuthIdentity

	database int
}

// initQueue wires the lock-free input path. NewBackendConnWithAuth calls it, and
// package tests may too when they need a BackendConn without a run goroutine.
func (bc *BackendConn) initQueue() {
	bc.queue = newBackendQueue(backendInputQueueSize)
	bc.notify = make(chan struct{}, 1)
	bc.spaceCon = sync.NewCond(&bc.spaceMu)
}

func NewBackendConn(addr string, database int, config *Config) *BackendConn {
	return NewBackendConnWithAuth(addr, database, config, config.BackendAuthIdentity())
}

func NewBackendConnWithAuth(addr string, database int, config *Config, auth RedisAuthIdentity) *BackendConn {
	return newProtocolBackend(context.Background(), addr, database, config, auth, nil, false)
}

func newProtocolBackend(parent context.Context, addr string, database int, config *Config, auth RedisAuthIdentity, mirror *mirrorSink, resp3 bool) *BackendConn {
	return newLeasedBackend(parent, addr, database, config, auth, mirror, resp3, nil, nil)
}

func newLeasedBackend(parent context.Context, addr string, database int, config *Config, auth RedisAuthIdentity, mirror *mirrorSink, resp3 bool, lane *aclLane, metrics *backendMetrics) *BackendConn {
	bc := &BackendConn{resp3: resp3, lane: lane, metrics: metrics,
		addr: addr, config: config, auth: auth, database: database, mirror: mirror,
	}
	bc.ctx, bc.cancel = context.WithCancel(parent)
	bc.initQueue()
	bc.retry.delay = &DelayExp2{
		Min: 50, Max: 5000,
		Unit: time.Millisecond,
	}

	go bc.run()

	return bc
}

func (bc *BackendConn) Addr() string {
	return bc.addr
}

func (bc *BackendConn) isClosed() bool {
	return bc.lifecycle.Load() == backendConnClosed
}

func (bc *BackendConn) Close() {
	bc.stop.Do(func() {
		bc.lifecycle.Store(backendConnClosed)
		if bc.cancel != nil {
			bc.cancel()
		}
		bc.twinMu.Lock()
		if child := bc.twin.Load(); child != nil {
			child.Close()
		}
		bc.twinMu.Unlock()
		// Wake producers blocked because the ring was full.
		bc.spaceMu.Lock()
		bc.spaceCon.Broadcast()
		bc.spaceMu.Unlock()
		// Wait for producers that already passed the open check, then drain
		// everything they (or earlier producers) enqueued. After lifecycle is
		// closed no new producer can enqueue, so nothing can be lost here.
		for bc.entrants.Load() != 0 {
			runtime.Gosched()
		}
		bc.drainFailQueue()
	})
}

// drainFailQueue fails every queued request with ErrBackendConnReset. The caller
// must not run it concurrently with another drain unless it holds queueMu only
// inside; the loop here is serialized by queueMu with dequeueBatch.
func (bc *BackendConn) drainFailQueue() {
	drained := false
	bc.queueMu.Lock()
	for {
		r, ok := bc.queue.tryDequeue()
		if !ok {
			break
		}
		bc.setResponse(r, nil, ErrBackendConnReset)
		drained = true
	}
	bc.queueMu.Unlock()
	if drained && bc.spaceWtr.Load() > 0 {
		bc.spaceMu.Lock()
		bc.spaceCon.Broadcast()
		bc.spaceMu.Unlock()
	}
}

// dequeueBatch removes up to len(dst) requests in FIFO order.
func (bc *BackendConn) dequeueBatch(dst []*Request) int {
	n := 0
	bc.queueMu.Lock()
	for n < len(dst) {
		r, ok := bc.queue.tryDequeue()
		if !ok {
			break
		}
		dst[n] = r
		n++
	}
	bc.queueMu.Unlock()
	if n > 0 && bc.spaceWtr.Load() > 0 {
		bc.spaceMu.Lock()
		bc.spaceCon.Broadcast()
		bc.spaceMu.Unlock()
	}
	return n
}

// waitForSpace blocks while the ring is full and the connection is open. It is
// only on the slow path: the common PushBack succeeds with a single CAS.
func (bc *BackendConn) waitForSpace() {
	bc.spaceMu.Lock()
	if bc.isClosed() || !bc.queue.full() {
		bc.spaceMu.Unlock()
		return
	}
	bc.spaceWtr.Add(1)
	for !bc.isClosed() && bc.queue.full() {
		bc.spaceCon.Wait()
	}
	bc.spaceWtr.Add(-1)
	bc.spaceMu.Unlock()
}

func (bc *BackendConn) IsConnected() bool {
	return bc.state.Int64() == stateConnected
}

func (bc *BackendConn) PushBack(r *Request) {
	if r.writes != nil && !r.IsReadOnly() {
		// 已经经过原有键布局、ACL、主库和多键分组选择，保留原请求的 slot 屏障。
		r.writes.forward(bc, r)
		return
	}
	if r.tracking != nil {
		r.tracking.forward(bc, r)
		return
	}
	if r.resp3 != bc.resp3 {
		if child := bc.forProtocol(r.resp3); child != nil {
			child.PushBack(r)
			return
		}
		if r.Batch != nil {
			r.Batch.Add(1)
		}
		if bc.isClosed() {
			bc.setResponse(r, nil, ErrBackendConnReset)
		} else {
			bc.setResponse(r, redis.NewErrorf("%s", errACLPoolFull), nil)
		}
		return
	}
	if r.legacyTasks != nil && (r.rawRequest || r.splitCount != 0) && bc.tryIdleWrite([]*Request{r}) {
		return
	}
	bc.prepareEnqueue(r)
	bc.entrants.Add(1)
	defer bc.entrants.Add(-1)
	for {
		if bc.isClosed() {
			bc.setResponse(r, nil, ErrBackendConnReset)
			return
		}
		pos, ok := bc.queue.tryEnqueue(r)
		if ok {
			bc.wakeWriter(pos)
			return
		}
		bc.waitForSpace()
	}
}

func (bc *BackendConn) prepareEnqueue(r *Request) {
	if bc.lane != nil {
		bc.lane.refs.Add(1)
		r.aclQueued = true
	}
	r.backendQueued = r.account == nil || r.account.enqueue()
	r.latency.enqueue()
	if r.Batch != nil {
		r.Batch.Add(1)
	}
}

// 只有成为队头的生产者需要唤醒空闲 writer。
func (bc *BackendConn) wakeWriter(pos uint64) {
	if pos == bc.queue.dequeuePos.Load() {
		select {
		case bc.notify <- struct{}{}:
		default:
		}
	}
}

// 只取恢复判断需要的字段，重复字段沿用最后一个值。role 直接引用当前回复。
func parseKeepAliveInfo(value []byte) (linkStatus, loading string, role []byte) {
	for len(value) != 0 {
		var line []byte
		if i := bytes.IndexByte(value, '\n'); i >= 0 {
			line, value = value[:i], value[i+1:]
		} else {
			line, value = value, nil
		}
		field, raw, ok := bytes.Cut(line, []byte(":"))
		if !ok {
			continue
		}
		switch string(bytes.TrimSpace(field)) {
		case "master_link_status":
			linkStatus = string(bytes.TrimSpace(raw))
		case "loading":
			loading = string(bytes.TrimSpace(raw))
		case "role":
			role = bytes.TrimSpace(raw)
		}
	}
	return linkStatus, loading, role
}

func (bc *BackendConn) KeepAlive() bool {
	if child := bc.twin.Load(); child != nil {
		child.KeepAlive()
	}
	if bc.queue.length() != 0 {
		return false
	}
	switch bc.state.Int64() {
	default:
		// PING needs no join, so Batch stays nil and PushBack does not track it.
		m := &Request{resp3: bc.resp3}
		m.Multi = []*redis.Resp{
			redis.NewBulkBytes([]byte("PING")),
		}
		bc.PushBack(m)

	case stateDataStale:
		bc.probe.Lock()
		if bc.probe.pending != nil || bc.state.Int64() != stateDataStale || bc.isClosed() {
			bc.probe.Unlock()
			return false
		}
		m := &Request{resp3: bc.resp3, keepAliveInfo: true, Multi: queryArgs("INFO")}
		bc.probe.pending = m
		bc.probe.Unlock()
		bc.PushBack(m)
	}
	return true
}

func keepAliveReady(resp *redis.Resp) (bool, error) {
	switch {
	case resp == nil:
		return false, ErrRespIsRequired
	case resp.IsError():
		return false, fmt.Errorf("bad info resp: %s", resp.Value)
	case resp.IsBulkBytes() || resp.Type == redis.TypeVerbatim:
		body := resp.Value
		if resp.Type == redis.TypeVerbatim {
			body = bytes.TrimPrefix(body, []byte("txt:"))
		}
		link, loading, role := parseKeepAliveInfo(body)
		if loading != "0" {
			return false, nil
		}
		switch string(role) {
		case "master", "primary":
			return link == "" || link == "up", nil
		case "slave", "replica", "":
			// 兼容只包含链路和加载状态的精简 INFO。
			return link == "up", nil
		}
		return false, nil
	default:
		return false, fmt.Errorf("bad info resp: should be string, but got %s", resp.Type)
	}
}

func (bc *BackendConn) finishKeepAlive(m *Request) {
	ready, err := false, m.Err
	if err == nil {
		ready, err = keepAliveReady(m.Resp)
	}
	bc.probe.Lock()
	if bc.probe.pending != m {
		bc.probe.Unlock()
		return
	}
	bc.probe.pending = nil
	recovered := ready && !bc.isClosed() && bc.state.CompareAndSwap(stateDataStale, stateConnected)
	bc.probe.Unlock()
	if recovered {
		log.Warnf("backend conn [%p] to %s, db-%d state = Connected (keepalive)", bc, bc.addr, bc.database)
	} else if err != nil && !bc.isClosed() {
		log.WarnErrorf(err, "backend conn [%p] to %s, db-%d recover from DataStale failed", bc, bc.addr, bc.database)
	}
}

// keepAliveDispatcher runs the INFO callbacks that move a stale backend
// connection back to Connected. Keeping them on a dispatcher loop means a slow
// INFO round trip never blocks the proxy keepalive ticker, and giving the loop
// an explicit Start/Close means it is owned by the proxy lifecycle instead of
// an init() goroutine that outlives every user of this package.
type keepAliveDispatcher struct {
	queue chan func()

	// dead is set when the loop died from a panic. dispatch then runs callbacks
	// on the caller instead of filling a queue that nobody drains.
	dead atomic2.Bool

	mu   sync.Mutex
	stop chan struct{}
	wg   sync.WaitGroup
}

func newKeepAliveDispatcher() *keepAliveDispatcher {
	return &keepAliveDispatcher{}
}

// Start runs the dispatcher loop. It is a no-op while the loop is running.
func (d *keepAliveDispatcher) Start() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.stop != nil {
		return
	}
	stop := make(chan struct{})
	d.stop = stop
	d.queue = make(chan func(), 128)
	d.dead.Set(false)

	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		var err error
		defer func() {
			if err != nil {
				d.dead.Set(true)
			}
		}()
		defer utils.RecoverAsError("backend keepalive callback", &err)
		for {
			select {
			case <-stop:
				return
			case fn := <-d.queue:
				fn()
			}
		}
	}()
}

// Close stops the dispatcher loop and waits for it. Callbacks that are still
// queued are dropped: the requests they refer to are completed by the backend
// reader or by BackendConn.Close, so nothing waits for them. The mutex is held
// across stop and wait so a concurrent Start cannot attach a new loop to the
// WaitGroup this Close is waiting on.
func (d *keepAliveDispatcher) Close() {
	d.mu.Lock()
	if d.stop != nil {
		close(d.stop)
		d.stop = nil
		d.wg.Wait()
		d.queue = nil
	}
	d.mu.Unlock()
}

// dispatch hands fn to the dispatcher loop. When no proxy owns the dispatcher
// (a BackendConn built directly by a test, or a connection outliving its proxy)
// or when the loop died from a panic, fn runs on the caller: the INFO state
// transition keeps working and no producer is left blocking on a queue that
// nobody drains.
func (d *keepAliveDispatcher) dispatch(fn func()) {
	d.mu.Lock()
	if d.stop != nil && !d.dead.IsTrue() {
		select {
		case d.queue <- fn:
			d.mu.Unlock()
			return
		default:
		}
	}
	d.mu.Unlock()
	// 回复已经就绪。队列满或调度器停止时就地处理，不阻塞后端读协程等空位。
	fn()
}

var keepAliveCallbacks = newSharedWorker(newKeepAliveDispatcher(),
	(*keepAliveDispatcher).Start, (*keepAliveDispatcher).Close)

// startKeepAliveCallbacks starts the shared dispatcher if needed and returns the
// release hook for the owner lifecycle.
func startKeepAliveCallbacks() func() {
	return keepAliveCallbacks.acquire()
}

func (bc *BackendConn) prepareBackend(c *redis.Conn, config *Config) error {
	c.ReaderTimeout = config.BackendRecvTimeout.Duration()
	c.WriterTimeout = config.BackendSendTimeout.Duration()
	c.SetKeepAlivePeriod(config.BackendKeepAlivePeriod.Duration())

	if err := bc.verifyAuthIdentity(c, bc.auth); err != nil {
		return err
	}
	if err := bc.selectDatabase(c, bc.database); err != nil {
		return err
	}
	if bc.resp3 {
		return negotiateRESP3(c.Encoder, c.Decoder)
	}
	return nil
}

func (bc *BackendConn) verifyAuth(c *redis.Conn, auth string) error {
	return bc.verifyAuthIdentity(c, RedisAuthIdentity{Password: auth})
}

func (bc *BackendConn) verifyAuthIdentity(c *redis.Conn, auth RedisAuthIdentity) error {
	if err := auth.Validate(); err != nil {
		return err
	}
	if !auth.HasAuth() {
		return nil
	}

	multi := []*redis.Resp{
		redis.NewBulkBytes([]byte("AUTH")),
	}
	for _, arg := range auth.AuthArgs() {
		multi = append(multi, redis.NewBulkBytes([]byte(arg.(string))))
	}

	if err := c.EncodeMultiBulk(multi, true); err != nil {
		return err
	}

	return checkBackendOK(c, "AUTH")
}

func (bc *BackendConn) selectDatabase(c *redis.Conn, database int) error {
	if database == 0 {
		return nil
	}

	multi := []*redis.Resp{
		redis.NewBulkBytes([]byte("SELECT")),
		redis.NewBulkBytes([]byte(strconv.Itoa(database))),
	}

	if err := c.EncodeMultiBulk(multi, true); err != nil {
		return err
	}

	return checkBackendOK(c, "SELECT")
}

func checkBackendOK(c *redis.Conn, command string) error {
	resp, err := c.Decode()
	switch {
	case err != nil:
		return err
	case resp == nil:
		return ErrRespIsRequired
	case resp.IsError():
		return fmt.Errorf("error resp: %s", resp.Value)
	case resp.IsString() && string(resp.Value) == "OK":
		return nil
	default:
		return fmt.Errorf("backend %s did not return OK", command)
	}
}

func (bc *BackendConn) setResponse(r *Request, resp *redis.Resp, err error) error {
	// A request that never reached the socket still owns its scanned frame.
	// The backend writer wins the swap when it did write it; this releases the
	// buffer exactly once for every other path (queue drain, close, encode or
	// flush failure).
	r.releaseRawReq()
	if r.readHealth != nil {
		r.observeReplica(resp, nil, err)
	}
	if r.splitCount != 0 {
		// 拆分后的原始回复已经逐条计费。关闭、拒绝和中途失败也从这里释放名额。
		if r.writes == nil && r.tracking == nil {
			bc.splitBusy.Store(false)
		}
	} else if !r.accountResponse(resp) {
		resp, err = nil, errPipelineBytes
	}
	r.Resp, r.Err = resp, err
	if r.keepAliveInfo {
		// 回调只处理已经收齐的回复，不占用共享调度器等待网络 I/O。
		keepAliveCallbacks.value.dispatch(func() { bc.finishKeepAlive(r) })
	}
	r.latency.reply(bc.addr, err)
	r.markDone()
	if stripe := r.SlotStripe; stripe != nil {
		// Release the slot routing snapshot this request held while it was
		// queued. Exactly one setResponse runs per queued request, and the
		// routing path only arms SlotStripe when it hands the request off.
		r.SlotStripe = nil
		stripe.inflight.Add(-1)
	}
	r.releaseAggFences()
	r.finishScript()
	if r.aclQueued {
		bc.lane.release()
	}
	r.finishBackend()
	return err
}

// setRawResponse completes a raw request with the scanned reply frame. The
// buffer ownership transfers to the request; if the session already abandoned
// it, the reply is released here instead of leaking.
func (bc *BackendConn) setRawResponse(r *Request, raw *redis.RawBuffer, err error) error {
	if r.readHealth != nil {
		r.observeReplica(nil, raw, err)
	}
	if raw != nil {
		if r.account != nil && !r.account.reply(int64(raw.Len())) {
			raw.Release()
			raw, err = nil, errPipelineBytes
		} else {
			r.RawResp.Store(raw)
		}
	}
	r.releaseRawReq()
	r.Err = err
	r.latency.reply(bc.addr, err)
	r.markDone()
	if raw != nil && r.abandoned.Load() {
		if rb := r.RawResp.Swap(nil); rb != nil {
			rb.Release()
		}
	}
	if stripe := r.SlotStripe; stripe != nil {
		r.SlotStripe = nil
		stripe.inflight.Add(-1)
	}
	r.releaseAggFences()
	if r.aclQueued {
		bc.lane.release()
	}
	r.finishBackend()
	return err
}

var (
	ErrBackendConnReset = errors.New("backend conn reset")
	ErrRequestIsBroken  = errors.New("request is broken")
)

func (bc *BackendConn) run() {
	if bc.lane != nil {
		defer bc.lane.quota.release(bc.auth.Username, bc.addr)
	}
	defer bc.Close()
	defer utils.Recover("backend conn")
	log.Warnf("backend conn [%p] to %s, db-%d start service",
		bc, bc.addr, bc.database)
	for round := 0; bc.ctx.Err() == nil; round++ {
		if round > 0 && bc.lane != nil {
			bc.lane.quota.reconnects.Add(1)
		}
		log.Warnf("backend conn [%p] to %s, db-%d round-[%d]",
			bc, bc.addr, bc.database, round)
		func() {
			// Recover per round so a panic in the writer reconnects instead of
			// permanently retiring this BackendConn.
			defer utils.Recover("backend conn")
			if err := bc.loopWriter(round); err != nil {
				bc.delayBeforeRetry()
			}
		}()
	}
	log.Warnf("backend conn [%p] to %s, db-%d stop and exit",
		bc, bc.addr, bc.database)
}

var (
	errRespMasterDown = []byte("MASTERDOWN")
	errRespLoading    = []byte("LOADING")
)

// observeErrorFrame keeps the P1/MASTERDOWN state machine identical for the AST
// and the raw reply paths.
func (bc *BackendConn) observeErrorFrame(value []byte) {
	var reason string
	switch {
	case bytes.HasPrefix(value, errRespMasterDown):
		reason = "MASTERDOWN"
	case bytes.HasPrefix(value, errRespLoading):
		reason = "LOADING"
	default:
		return
	}
	// 即使已经处于 DataStale，新的失败也要作废先前的成功探测。
	bc.probe.Lock()
	bc.probe.pending = nil
	changed := bc.state.CompareAndSwap(stateConnected, stateDataStale)
	bc.probe.Unlock()
	if changed {
		log.Warnf("backend conn [%p] to %s, db-%d state = DataStale, caused by '%s'", bc, bc.addr, bc.database, reason)
	}
}

// 主动关闭时，在途请求与尚未出队的请求使用同一错误，不暴露平台相关的套接字错误。
func (bc *BackendConn) ioError(err error) error {
	if bc.ctx.Err() != nil {
		return ErrBackendConnReset
	}
	bc.metrics.checkIO(err)
	return fmt.Errorf("backend conn failure, %s", err)
}

func (bc *BackendConn) loopReader(tasks *backendReplies, c *redis.Conn, round int, releasePeer func(), readerDone chan<- struct{}) (err error) {
	var lost *Request
	var replyErr error
	if releasePeer != nil {
		defer releasePeer()
	}
	defer func() {
		c.Close()
		c.ReleaseReader()
		// 先唤醒空闲的 writer，再接收它已经写出、尚未交接的请求。
		// 反过来会互等到下一条业务命令，且该命令仍会发往已关闭的连接。
		close(readerDone)
		// 旧 writer 可能还持有空闲写权，或正阻塞在回复窗口。先接完它交出的请求，
		// 等它清理完旧输入并关闭 ready，再交付错误，避免误清客户端随即发来的 GET。
		var rest []*Request
		for r := tasks.take(); r != nil; r = tasks.take() {
			rest = append(rest, r)
		}
		if lost != nil {
			if lost.rawRequest {
				bc.setRawResponse(lost, nil, replyErr)
			} else {
				bc.setResponse(lost, nil, replyErr)
			}
		}
		for _, r := range rest {
			bc.setResponse(r, nil, ErrBackendConnReset)
		}
		log.WarnErrorf(err, "backend conn [%p] to %s, db-%d reader-[%d] exit",
			bc, bc.addr, bc.database, round)
	}()
	defer utils.Recover("backend conn reader")

	// The raw scanner copies replies into refcounted buffers instead of
	// decoding them into a RESP AST when the request itself was raw.
	scanner := redis.NewRespFrameScanner(c.Decoder)

	for r := tasks.take(); r != nil; r = tasks.take() {
		if r.splitCount != 0 {
			if err, replyErr = bc.consumeSplit(r, c.Decoder, nil); err != nil {
				lost = r
				return err
			}
			continue
		}
		if r.rawRequest {
			reply, e := scanner.Scan()
			if e != nil {
				lost, replyErr = r, bc.ioError(e)
				return replyErr
			}
			if reply.Type == redis.TypeError {
				raw := reply.Raw.Bytes()
				if len(raw) >= 2 {
					bc.observeErrorFrame(raw[1:])
				}
			}
			bc.setRawResponse(r, reply.Raw, nil)
			continue
		}
		var resp *redis.Resp
		if bc.resp3 {
			budget := dedicatedReplyBudget
			resp, err = decodeRESP3Reply(c.Decoder, &budget)
		} else {
			resp, err = c.Decode()
		}
		if err != nil {
			lost, replyErr = r, bc.ioError(err)
			return replyErr
		}
		if resp != nil && resp.IsError() {
			bc.observeErrorFrame(resp.Value)
		}
		bc.setResponse(r, resp, nil)
	}
	return nil
}

func (bc *BackendConn) delayBeforeRetry() {
	bc.retry.fails += 1
	if bc.retry.fails <= 10 {
		return
	}
	timeout := bc.retry.delay.After()
	for !bc.isClosed() {
		bc.drainFailQueue()
		select {
		case <-bc.ctx.Done():
			return
		case <-timeout:
			return
		case <-bc.notify:
		}
	}
}

func (bc *BackendConn) loopWriter(round int) (err error) {
	var started bool
	defer func() {
		if !started {
			bc.drainFailQueue()
		}
		log.WarnErrorf(err, "backend conn [%p] to %s, db-%d writer-[%d] exit",
			bc, bc.addr, bc.database, round)
	}()
	config := bc.config
	start := bc.metrics.begin(round > 0)
	sock, err := config.BackendTLS().Dial(bc.ctx, &net.Dialer{Timeout: 5 * time.Second}, "tcp", bc.addr)
	if err != nil {
		bc.metrics.connected(start, err)
		return err
	}
	// 握手阶段也可能无限等待读写。取消时只关套接字，缓冲区始终由使用者释放。
	stop := context.AfterFunc(bc.ctx, func() { sock.Close() })
	defer stop()
	c := redis.NewConn(sock, config.BackendRecvBufsize.AsInt(), config.BackendSendBufsize.AsInt())
	if err := bc.prepareBackend(c, config); err != nil {
		bc.metrics.connected(start, err)
		c.Close()
		return err
	}
	bc.metrics.connected(start, nil)
	tasks := newBackendReplies(config.BackendMaxPipeline)
	readerDone := make(chan struct{})
	releasePeer := bc.mirror.protectBackendPeer(sock.RemoteAddr())
	c.BeginReader()
	c.BeginWriter()
	go bc.loopReader(tasks, c, round, releasePeer, readerDone)
	started = true
	defer func() {
		c.Close()
		bc.drainFailQueue()
		close(tasks.ready)
		<-readerDone
	}()
	defer c.ReleaseWriter()

	defer bc.state.Set(0)

	bc.state.Set(stateConnected)
	bc.retry.fails = 0
	bc.retry.delay.Reset()

	output := &backendOutput{conn: c, replies: tasks}
	if bc.lane == nil && !bc.resp3 && config.BackendMaxPipeline > 0 {
		output.write = nonblockingTCPWriter(sock)
	}

	batch := make([]*Request, backendWriteBatchSize)
	encoded := make([]*Request, 0, backendWriteBatchSize)
	done := bc.ctx.Done()

	for {
		select {
		case <-done:
			return nil
		case <-readerDone:
			return ErrBackendConnReset
		default:
		}

		n := bc.dequeueBatch(batch)
		if n == 0 {
			if stop, e := bc.parkWriter(output, readerDone); stop {
				return e
			}
			continue
		}

		encoded = encoded[:0]
		for i := 0; i < n; i++ {
			r := batch[i]
			r.latency.send()
			batch[i] = nil
			if r.IsReadOnly() && r.IsBroken() {
				bc.setResponse(r, nil, ErrRequestIsBroken)
				continue
			}
			if e := r.encodeBackend(c.Encoder); e != nil {
				err = bc.ioError(e)
				bc.setResponse(r, nil, err)
				for j := i + 1; j < n; j++ {
					bc.setResponse(batch[j], nil, ErrBackendConnReset)
					batch[j] = nil
				}
				for _, pr := range encoded {
					bc.setResponse(pr, nil, ErrBackendConnReset)
				}
				return err
			}
			encoded = append(encoded, r)
		}

		if e := c.Flush(); e != nil {
			err = bc.ioError(e)
			for _, pr := range encoded {
				bc.setResponse(pr, nil, ErrBackendConnReset)
			}
			return err
		}
		bc.written(tasks, encoded)
	}
}

type sharedBackendConn struct {
	addr string
	host []byte
	port []byte

	owner *sharedBackendConnPool
	auth  RedisAuthIdentity

	// conns[database] is published lazily by initDB under initMu. A nil pointer
	// means that database has never been used, so no connection and no
	// goroutine exists for it yet.
	initMu sync.Mutex
	conns  []atomic.Pointer[[]*BackendConn]
	closed atomic2.Bool

	refcnt int
}

func newSharedBackendConn(addr string, pool *sharedBackendConnPool) *sharedBackendConn {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		log.ErrorErrorf(err, "split host-port failed, address = %s", addr)
	}
	s := &sharedBackendConn{
		addr: addr, auth: pool.auth,
		host: []byte(host), port: []byte(port),
	}
	s.owner = pool
	s.conns = make([]atomic.Pointer[[]*BackendConn], pool.config.BackendNumberDatabases)
	s.refcnt = 1
	return s
}

// dbConns returns the parallel connections for database, creating them on first
// access. The fast path is a single atomic load.
func (s *sharedBackendConn) dbConns(database int32) []*BackendConn {
	if p := s.conns[database].Load(); p != nil {
		return *p
	}
	return s.initDB(database)
}

func (s *sharedBackendConn) initDB(database int32) []*BackendConn {
	s.initMu.Lock()
	defer s.initMu.Unlock()
	if p := s.conns[database].Load(); p != nil {
		return *p
	}
	if s.closed.IsTrue() {
		return nil
	}
	parallel := make([]*BackendConn, s.owner.parallel)
	for i := range parallel {
		parallel[i] = newLeasedBackend(s.owner.ctx, s.addr, int(database), s.owner.config, s.auth, s.owner.mirror, false, nil, s.owner.metrics)
	}
	s.conns[database].Store(&parallel)
	return parallel
}

func (s *sharedBackendConn) Addr() string {
	if s == nil {
		return ""
	}
	return s.addr
}

// closeAll closes every connection that was actually created and marks the
// holder closed so a concurrent lazy init cannot create new ones afterwards.
func (s *sharedBackendConn) closeAll() {
	s.initMu.Lock()
	s.closed.Set(true)
	for i := range s.conns {
		if p := s.conns[i].Load(); p != nil {
			for _, bc := range *p {
				if bc == nil {
					continue
				}
				bc.Close()
			}
		}
	}
	s.initMu.Unlock()
}

func (s *sharedBackendConn) Release() {
	if s == nil {
		return
	}
	s.owner.mu.Lock()
	defer s.owner.mu.Unlock()
	if s.refcnt <= 0 {
		log.Errorf("shared backend conn has been closed, ignore extra release")
		return
	}
	s.refcnt--
	if s.refcnt != 0 {
		return
	}
	s.closeAll()
	delete(s.owner.pool, s.addr)
}

func (s *sharedBackendConn) Retain() *sharedBackendConn {
	if s == nil {
		return nil
	}
	if s.refcnt <= 0 {
		log.Errorf("shared backend conn has been closed, ignore retain")
		return nil
	}
	s.refcnt++
	return s
}

func (s *sharedBackendConn) KeepAlive() {
	if s == nil {
		return
	}
	// Only inspect databases that were actually created.
	for i := range s.conns {
		if parallel := s.conns[i].Load(); parallel != nil {
			for _, bc := range *parallel {
				if bc == nil {
					continue
				}
				bc.KeepAlive()
			}
		}
	}
}

// 主库的同一会话在同一 DB 固定使用一个 FIFO。连接正在握手或重连时，
// 仍然向该队列提交，由原连接负责完成或明确失败，不能改走另一队列抢先执行。
func (s *sharedBackendConn) primaryConn(database int32, session uint) *BackendConn {
	if s == nil {
		return nil
	}
	lanes := s.dbConns(database)
	switch len(lanes) {
	case 0:
		return nil
	case 1:
		return lanes[0]
	default:
		return lanes[session%uint(len(lanes))]
	}
}

func (s *sharedBackendConn) BackendConn(database int32, seed uint, must bool) *BackendConn {
	if s == nil {
		return nil
	}

	parallel := s.dbConns(database)
	switch len(parallel) {
	case 0:
		return nil
	case 1:
		bc := parallel[0]
		if must || bc.IsConnected() {
			return bc
		}
		return nil
	}

	var i = seed
	for range parallel {
		i = (i + 1) % uint(len(parallel))
		if bc := parallel[i]; bc.IsConnected() {
			return bc
		}
	}
	if !must {
		return nil
	}
	return parallel[0]
}

type sharedBackendConnPool struct {
	metrics  *backendMetrics
	quota    *aclPoolQuota
	retired  atomic.Bool
	ctx      context.Context
	mu       sync.Mutex
	config   *Config
	mirror   *mirrorSink
	parallel int
	auth     RedisAuthIdentity

	closed bool
	pool   map[string]*sharedBackendConn
}

func newSharedBackendConnPool(ctx context.Context, config *Config, parallel int, auth RedisAuthIdentity) *sharedBackendConnPool {
	p := &sharedBackendConnPool{
		ctx: ctx, config: config, parallel: max(1, parallel), auth: auth,
	}
	p.pool = make(map[string]*sharedBackendConn)
	return p
}

func (p *sharedBackendConnPool) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	p.closed = true
	for addr, bc := range p.pool {
		bc.closeAll()
		delete(p.pool, addr)
	}
}

func (p *sharedBackendConnPool) KeepAlive() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	conns := make([]*sharedBackendConn, 0, len(p.pool))
	for _, bc := range p.pool {
		conns = append(conns, bc)
	}
	p.mu.Unlock()

	for _, bc := range conns {
		bc.KeepAlive()
	}
}

func (p *sharedBackendConnPool) Get(addr string) *sharedBackendConn {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil
	}
	return p.pool[addr]
}

func (p *sharedBackendConnPool) Retain(addr string) *sharedBackendConn {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil
	}
	if bc := p.pool[addr]; bc != nil {
		return bc.Retain()
	} else {
		bc = newSharedBackendConn(addr, p)
		p.pool[addr] = bc
		return bc
	}
}

func (p *sharedBackendConnPool) GetOrCreate(addr string) *sharedBackendConn {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil
	}
	if bc := p.pool[addr]; bc != nil {
		return bc
	}
	bc := newSharedBackendConn(addr, p)
	p.pool[addr] = bc
	return bc
}
