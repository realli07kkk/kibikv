// Copyright 2016 CodisLabs. All Rights Reserved.
// Licensed under the MIT (MIT-LICENSE.txt) license.

package redis

import (
	"container/list"
	"context"
	stderrors "errors"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/realli07kkk/kibikv/pkg/utils/errors"

	goredis "github.com/redis/go-redis/v9"
)

type Client struct {
	parent context.Context
	client *goredis.Client
	conn   *goredis.Conn

	pipe     goredis.Pipeliner
	pipeCmds []goredis.Cmder
	pipeRecv int
	flushed  bool
	broken   bool

	Addr string
	Auth string

	AuthIdentity RedisAuthIdentity

	Database int

	LastUse time.Time
	Timeout time.Duration

	Pipeline struct {
		Send, Recv uint64
	}
}

func NewClientNoAuth(addr string, timeout time.Duration) (*Client, error) {
	return NewClient(addr, "", timeout)
}

func NewClient(addr string, auth string, timeout time.Duration) (*Client, error) {
	return NewClientWithAuthIdentity(addr, PasswordAuthIdentity(auth), timeout)
}

func NewClientWithAuthIdentity(addr string, auth RedisAuthIdentity, timeout time.Duration) (*Client, error) {
	return newClientWithContext(nil, addr, auth, timeout)
}

// NewClientWithContext 将单连接的所有请求绑定到调用方的取消和截止时间。
func NewClientWithContext(parent context.Context, addr string, auth RedisAuthIdentity, timeout time.Duration) (*Client, error) {
	return newClientWithContext(parent, addr, auth, timeout)
}

func newClientWithContext(parent context.Context, addr string, auth RedisAuthIdentity, timeout time.Duration) (*Client, error) {
	return dialClient(parent, addr, auth, timeout, false)
}

// NewPinnedClient 只允许建立一条物理连接。事务中途断开时不能把后续排队命令发给另一连接。
func NewPinnedClient(parent context.Context, addr string, auth RedisAuthIdentity, timeout time.Duration) (*Client, error) {
	if parent == nil {
		return nil, context.Canceled
	}
	return dialClient(parent, addr, auth, timeout, true)
}
func dialClient(parent context.Context, addr string, auth RedisAuthIdentity, timeout time.Duration, pinned bool) (*Client, error) {
	if err := auth.Validate(); err != nil {
		return nil, err
	}
	c := &Client{
		Addr: addr, Auth: auth.Password,
		AuthIdentity: auth,
		LastUse:      time.Now(), Timeout: timeout,
	}
	opts := &goredis.Options{
		Addr:            addr,
		Username:        auth.Username,
		Password:        auth.Password,
		Protocol:        2,
		DisableIdentity: true,
		MaxRetries:      -1,
		DialerRetries:   1,
		DialTimeout:     min(time.Second, timeout),
		ReadTimeout:     timeout,
		WriteTimeout:    timeout,
		PoolSize:        1,
		MaxActiveConns:  1,
	}
	if parent != nil || auth.TLS.Enabled() {
		// Sentinel 的监控连接可能阻塞在握手、管线或订阅。取消只关闭
		// net.Conn，客户端包装器仍由执行命令的协程清理。
		c.parent = parent
		dialer := net.Dialer{Timeout: opts.DialTimeout}
		var dialed atomic.Bool
		opts.Dialer = func(ctx context.Context, network, addr string) (net.Conn, error) {
			if pinned && dialed.Swap(true) {
				return nil, net.ErrClosed
			}
			if parent != nil {
				ctx = parent
			}
			conn, err := auth.TLS.Dial(ctx, &dialer, network, addr)
			if err != nil {
				return nil, err
			}
			if parent != nil {
				context.AfterFunc(parent, func() { _ = conn.Close() })
			}
			return conn, nil
		}
	}
	c.client = goredis.NewClient(opts)
	c.conn = c.client.Conn()
	if _, err := c.Do("PING"); err != nil {
		c.Close()
		return nil, errors.Trace(err)
	}
	return c, nil
}

func (c *Client) Close() error {
	c.broken = true
	c.resetPipeline()
	var err error
	if c.conn != nil {
		err = c.conn.Close()
		c.conn = nil
	}
	if c.client != nil {
		if e := c.client.Close(); err == nil {
			err = e
		}
		c.client = nil
	}
	return err
}

func (c *Client) isRecyclable() bool {
	switch {
	case c.broken || c.conn == nil || c.client == nil:
		return false
	case c.Pipeline.Send != c.Pipeline.Recv:
		return false
	case c.Timeout != 0 && c.Timeout <= time.Since(c.LastUse):
		return false
	}
	return true
}

func (c *Client) context() (context.Context, context.CancelFunc) {
	parent := c.parent
	if parent == nil {
		parent = context.Background()
	}
	if c.Timeout == 0 {
		return parent, func() {}
	}
	return context.WithTimeout(parent, c.Timeout)
}

// IsRedisCommandError 区分服务端明确回错和传输故障。
func IsRedisCommandError(err error) bool {
	var redisErr goredis.Error
	return stderrors.As(err, &redisErr)
}

func isRedisNil(err error) bool {
	return err == goredis.Nil || stderrors.Is(err, goredis.Nil)
}

func (c *Client) handleCommandError(err error) error {
	c.LastUse = time.Now()
	if IsRedisCommandError(err) {
		return errors.Trace(err)
	}
	c.Close()
	return errors.Trace(err)
}

func (c *Client) Do(cmd string, args ...any) (any, error) {
	if c.conn == nil {
		return nil, net.ErrClosed
	}
	if c.pipe != nil {
		if c.flushed && c.pipeRecv != len(c.pipeCmds) {
			return nil, errors.Errorf("redis pipeline has pending replies")
		}
		if err := c.Send(cmd, args...); err != nil {
			return nil, err
		}
		if err := c.Flush(); err != nil {
			return nil, err
		}
		var reply any
		for c.pipe != nil {
			r, err := c.Receive()
			if err != nil {
				return nil, err
			}
			reply = r
		}
		return reply, nil
	}

	ctx, cancel := c.context()
	defer cancel()

	r, err := c.conn.Do(ctx, append([]any{cmd}, args...)...).Result()
	if err != nil {
		if isRedisNil(err) {
			c.LastUse = time.Now()
			return nil, nil
		}
		return nil, c.handleCommandError(err)
	}
	c.LastUse = time.Now()
	return r, nil
}

func (c *Client) Send(cmd string, args ...any) error {
	if c.conn == nil {
		return net.ErrClosed
	}
	if c.pipe != nil && c.flushed && c.pipeRecv != len(c.pipeCmds) {
		return errors.Errorf("redis pipeline has pending replies")
	}
	if c.pipe == nil {
		c.pipe = c.conn.Pipeline()
		c.pipeCmds = nil
		c.pipeRecv = 0
		c.flushed = false
	}
	ctx, cancel := c.context()
	defer cancel()
	c.pipeCmds = append(c.pipeCmds, c.pipe.Do(ctx, append([]any{cmd}, args...)...))
	c.Pipeline.Send++
	return nil
}

func (c *Client) Flush() error {
	if c.conn == nil {
		return net.ErrClosed
	}
	if c.pipe == nil || c.flushed {
		return nil
	}
	ctx, cancel := c.context()
	defer cancel()
	if _, err := c.pipe.Exec(ctx); err != nil && !IsRedisCommandError(err) {
		return c.handleCommandError(err)
	}
	c.flushed = true
	return nil
}

func (c *Client) Receive() (any, error) {
	if c.conn == nil {
		return nil, net.ErrClosed
	}
	if c.pipe == nil || c.pipeRecv == len(c.pipeCmds) {
		return nil, errors.New("redis pipeline has no pending replies")
	}
	if !c.flushed {
		if err := c.Flush(); err != nil {
			return nil, err
		}
	}
	cmd := c.pipeCmds[c.pipeRecv]
	c.pipeRecv++
	c.Pipeline.Recv++
	c.LastUse = time.Now()

	if err := cmd.Err(); err != nil {
		if c.pipeRecv == len(c.pipeCmds) {
			c.resetPipeline()
		}
		if isRedisNil(err) {
			return nil, nil
		}
		return nil, c.handleCommandError(err)
	}
	if c.pipeRecv == len(c.pipeCmds) {
		c.resetPipeline()
	}
	if cmd, ok := cmd.(*goredis.Cmd); ok {
		return cmd.Val(), nil
	}
	return nil, errors.Errorf("invalid response = %v", cmd)
}

func (c *Client) resetPipeline() {
	c.pipe = nil
	c.pipeCmds = nil
	c.pipeRecv = 0
	c.flushed = false
}

func (c *Client) Select(database int) error {
	if c.conn == nil {
		return net.ErrClosed
	}
	if c.Database == database {
		return nil
	}
	reply, err := replyString(c.Do("SELECT", database))
	if err != nil || reply != "OK" {
		c.Close()
		if err == nil {
			return errors.New("SELECT did not confirm the database")
		}
		return errors.Trace(err)
	}
	c.Database = database
	return nil
}

func (c *Client) Shutdown() error {
	_, err := c.Do("SHUTDOWN")
	if err != nil {
		c.Close()
		return errors.Trace(err)
	}
	return nil
}

// InfoSection 只请求指定的统计分区，避免诊断接口反复获取 INFO ALL。
func (c *Client) InfoSection(section string) (map[string]string, error) {
	reply, err := c.Do("INFO", section)
	if err != nil {
		return nil, errors.Trace(err)
	}
	return parseInfoReply(reply)
}

func (c *Client) Info() (map[string]string, error) {
	reply, err := c.Do("INFO")
	if err != nil {
		return nil, errors.Trace(err)
	}
	return parseInfoReply(reply)
}

// InfoOnly returns the parsed INFO reply without the extra CONFIG GET
// maxmemory round trip. Use InfoFull when the maxmemory setting is needed.
func (c *Client) InfoOnly() (map[string]string, error) {
	return c.Info()
}

func parseInfoReply(reply any) (map[string]string, error) {
	text, err := replyString(reply)
	if err != nil {
		return nil, errors.Trace(err)
	}
	info := make(map[string]string)
	for line := range strings.SplitSeq(text, "\n") {
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		if key = strings.TrimSpace(key); key != "" {
			info[key] = strings.TrimSpace(value)
		}
	}
	return info, nil
}

func (c *Client) InfoKeySpace() (map[int]string, error) {
	text, err := replyString(c.Do("INFO", "keyspace"))
	if err != nil {
		return nil, errors.Trace(err)
	}
	info := make(map[int]string)
	// Core 用这份列表决定 slot 迁移是否结束。只有明确的空 Keyspace 才能
	// 表示没有后续 DB；keys=0 仍可能包含待确认的异步 slot 迁移记录。
	header := false
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(line)
		if strings.EqualFold(line, "# Keyspace") {
			header = true
			continue
		}
		if !strings.HasPrefix(line, "db") {
			continue
		}
		key, value, ok := strings.Cut(line, ":")
		n, err := strconv.Atoi(strings.TrimSpace(key[2:]))
		if !ok || err != nil || n < 0 {
			return nil, errors.New("invalid database index in INFO keyspace")
		}
		if _, duplicate := info[n]; duplicate {
			return nil, errors.Errorf("duplicate database %d in INFO keyspace", n)
		}
		value = strings.TrimSpace(value)
		keys, _, _ := strings.Cut(value, ",")
		count, ok := strings.CutPrefix(keys, "keys=")
		if _, err := strconv.ParseUint(count, 10, 63); !ok || err != nil {
			return nil, errors.Errorf("invalid key count for database %d in INFO keyspace", n)
		}
		info[n] = value
	}
	if !header {
		return nil, errors.New("missing Keyspace section in INFO keyspace")
	}
	return info, nil
}

func (c *Client) InfoFull() (map[string]string, error) {
	// INFO and CONFIG GET are independent, so send them in a single pipeline
	// and read both replies after one round trip.
	if err := c.Send("INFO"); err != nil {
		return nil, errors.Trace(err)
	}
	if err := c.Send("CONFIG", "GET", "maxmemory"); err != nil {
		return nil, errors.Trace(err)
	}
	if err := c.Flush(); err != nil {
		return nil, errors.Trace(err)
	}
	infoReply, err := c.Receive()
	if err != nil {
		return nil, errors.Trace(err)
	}
	configReply, err := c.Receive()
	if err != nil {
		return nil, errors.Trace(err)
	}

	info, err := parseInfoReply(infoReply)
	if err != nil {
		return nil, errors.Trace(err)
	}
	host := info["master_host"]
	port := info["master_port"]
	if host != "" || port != "" {
		info["master_addr"] = net.JoinHostPort(host, port)
	}
	p, err := replyValues(configReply)
	if err != nil || len(p) != 2 {
		return nil, errors.Errorf("invalid response = %v", configReply)
	}
	v, err := replyInt(p[1])
	if err != nil {
		return nil, errors.Errorf("invalid response = %v", configReply)
	}
	info["maxmemory"] = strconv.Itoa(v)
	return info, nil
}

func (c *Client) SetMaster(master string) (err error) {
	host, port, err := net.SplitHostPort(master)
	if err != nil {
		return errors.Trace(err)
	}
	if !strings.EqualFold(master, "NO:ONE") {
		if p, e := strconv.ParseUint(port, 10, 16); host == "" || e != nil || p == 0 {
			return errors.New("invalid replication upstream")
		}
	}
	if c.pipe != nil {
		return errors.New("replication change requires an idle connection")
	}
	// MULTI 被拒时，同一管线里后续命令会在事务外执行。先确认事务，
	// 再批量入队，确认每条 QUEUED 后才发 EXEC。异常连接一律丢弃。
	defer func() {
		if err != nil {
			c.Close()
		}
	}()
	status, err := replyString(c.Do("MULTI"))
	if err != nil {
		return errors.Trace(err)
	}
	if status != "OK" {
		return errors.New("MULTI did not confirm replication transaction")
	}
	commands := [...]struct {
		name string
		args []any
	}{
		{"CONFIG", []any{"SET", "masteruser", c.AuthIdentity.Username}},
		{"CONFIG", []any{"SET", "masterauth", c.AuthIdentity.Password}},
		{"SLAVEOF", []any{host, port}},
		{"CONFIG", []any{"REWRITE"}},
		{"CLIENT", []any{"KILL", "TYPE", "normal"}},
	}
	for _, cmd := range commands {
		if err := c.Send(cmd.name, cmd.args...); err != nil {
			return errors.Trace(err)
		}
	}
	for _, cmd := range commands {
		status, err := replyString(c.Receive())
		if err != nil {
			return errors.Trace(err)
		}
		if status != "QUEUED" {
			return errors.Errorf("%s was not queued in replication transaction", cmd.name)
		}
	}
	values, err := replyValues(c.Do("EXEC"))
	if err != nil {
		return errors.Trace(err)
	}
	if len(values) != len(commands) {
		return errors.Errorf("replication EXEC returned %d replies, expected %d", len(values), len(commands))
	}
	for i, r := range values {
		if err := replyError(r); err != nil {
			// 旧后端在执行 CONFIG SET 时才检查参数名。仅兼容清空不存在的 masteruser。
			if i == 0 && c.AuthIdentity.Username == "" && isUnsupportedMasterUserConfigError(err.Error()) {
				continue
			}
			return errors.Trace(err)
		}
		switch commands[i].name {
		case "CLIENT":
			if killed, ok := r.(int64); !ok || killed < 0 {
				return errors.New("invalid CLIENT KILL reply in replication EXEC")
			}
		case "SLAVEOF":
			if r != "OK" && r != "OK Already connected to specified master" {
				return errors.New("SLAVEOF unconfirmed in replication EXEC")
			}
		default:
			if r != "OK" {
				return errors.New("CONFIG unconfirmed in replication EXEC")
			}
		}
	}
	return nil
}

func isUnsupportedMasterUserConfigError(msg string) bool {
	msg = strings.ToLower(msg)
	return strings.Contains(msg, "masteruser") &&
		(strings.Contains(msg, "unsupported config") || strings.Contains(msg, "unknown config"))
}

func (c *Client) MigrateSlot(slot int, target string) (int, error) {
	host, port, err := net.SplitHostPort(target)
	if err != nil {
		return 0, errors.Trace(err)
	}
	mseconds := int(c.Timeout / time.Millisecond)
	return migrationRemaining(c.Do("SLOTSMGRTTAGSLOT", host, port, mseconds, slot))
}

func migrationRemaining(reply any, err error) (int, error) {
	if err != nil {
		return 0, errors.Trace(err)
	}
	counts, err := replyInts(reply)
	if err != nil || len(counts) != 2 || counts[0] < 0 || counts[1] < 0 {
		return 0, errors.New("invalid slot migration counts")
	}
	return counts[1], nil
}

type MigrateSlotAsyncOption struct {
	MaxBulks int
	MaxBytes int
	NumKeys  int
	Timeout  time.Duration
}

func (c *Client) MigrateSlotAsync(slot int, target string, option *MigrateSlotAsyncOption) (int, error) {
	host, port, err := net.SplitHostPort(target)
	if err != nil {
		return 0, errors.Trace(err)
	}
	return migrationRemaining(c.Do("SLOTSMGRTTAGSLOT-ASYNC", host, port, int(option.Timeout/time.Millisecond),
		option.MaxBulks, option.MaxBytes, slot, option.NumKeys))
}

func (c *Client) SlotsInfo() (map[int]int, error) {
	if reply, err := c.Do("SLOTSINFO"); err != nil {
		return nil, errors.Trace(err)
	} else {
		infos, err := replyValues(reply)
		if err != nil {
			return nil, errors.Trace(err)
		}
		slots := make(map[int]int)
		for i, info := range infos {
			p, err := replyInts(info)
			if err != nil || len(p) != 2 {
				return nil, errors.Errorf("invalid response[%d] = %v", i, info)
			}
			if _, seen := slots[p[0]]; seen || p[0] < 0 || p[1] < 0 {
				return nil, errors.New("invalid or duplicate slot count")
			}
			slots[p[0]] = p[1]
		}
		return slots, nil
	}
}

func (c *Client) Role() (string, error) {
	if reply, err := c.Do("ROLE"); err != nil {
		return "", err
	} else {
		values, err := replyValues(reply)
		if err != nil {
			return "", errors.Trace(err)
		}
		if len(values) == 0 {
			return "", errors.Errorf("invalid response = %v", reply)
		}
		role, err := replyString(values[0])
		if err != nil {
			return "", errors.Errorf("invalid response[0] = %v", values[0])
		}
		return strings.ToUpper(role), nil
	}
}

var ErrClosedPool = errors.New("use of closed redis pool")

// defaultMaxIdlePerAddr bounds the idle clients the pool keeps for a single
// address. Connections beyond it are closed instead of pooled, so a burst of
// concurrent control-plane calls cannot leave an unbounded number of idle TCP
// connections (and server-side client slots) behind.
const defaultMaxIdlePerAddr = 16

type Pool struct {
	mu sync.Mutex

	auth RedisAuthIdentity
	pool map[string]*list.List

	timeout        time.Duration
	maxIdlePerAddr int

	exit struct {
		C chan struct{}
	}

	closed bool
}

func NewPool(auth string, timeout time.Duration) *Pool {
	return NewPoolWithAuthIdentity(PasswordAuthIdentity(auth), timeout)
}

func NewPoolWithAuthIdentity(auth RedisAuthIdentity, timeout time.Duration) *Pool {
	p := &Pool{
		auth: auth, timeout: timeout,
		maxIdlePerAddr: defaultMaxIdlePerAddr,
		pool:           make(map[string]*list.List),
	}
	p.exit.C = make(chan struct{})

	if timeout != 0 {
		go func() {
			var ticker = time.NewTicker(time.Minute)
			defer ticker.Stop()
			for {
				select {
				case <-p.exit.C:
					return
				case <-ticker.C:
					p.Cleanup()
				}
			}
		}()
	}

	return p
}

func (p *Pool) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil
	}
	p.closed = true
	close(p.exit.C)

	for addr, list := range p.pool {
		for i := list.Len(); i != 0; i-- {
			c := list.Remove(list.Front()).(*Client)
			c.Close()
		}
		delete(p.pool, addr)
	}
	return nil
}

func (p *Pool) Cleanup() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return ErrClosedPool
	}

	for addr, list := range p.pool {
		for i := list.Len(); i != 0; i-- {
			c := list.Remove(list.Front()).(*Client)
			if !c.isRecyclable() {
				c.Close()
			} else {
				list.PushBack(c)
			}
		}
		if list.Len() == 0 {
			delete(p.pool, addr)
		}
	}
	return nil
}

func (p *Pool) GetClient(addr string) (*Client, error) {
	c, err := p.getClientFromCache(addr)
	if err != nil || c != nil {
		return c, err
	}
	return NewClientWithAuthIdentity(addr, p.auth, p.timeout)
}

func (p *Pool) getClientFromCache(addr string) (*Client, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, ErrClosedPool
	}
	if list := p.pool[addr]; list != nil {
		for i := list.Len(); i != 0; i-- {
			c := list.Remove(list.Front()).(*Client)
			if !c.isRecyclable() {
				c.Close()
			} else {
				return c, nil
			}
		}
	}
	return nil, nil
}

func (p *Pool) PutClient(c *Client) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !c.isRecyclable() || p.closed {
		c.Close()
		return
	}
	cache := p.pool[c.Addr]
	if cache == nil {
		cache = list.New()
		p.pool[c.Addr] = cache
	}
	if p.maxIdlePerAddr > 0 && cache.Len() >= p.maxIdlePerAddr {
		c.Close()
		return
	}
	cache.PushFront(c)
}

func (p *Pool) Info(addr string) (_ map[string]string, err error) {
	c, err := p.GetClient(addr)
	if err != nil {
		return nil, err
	}
	defer p.PutClient(c)
	return c.Info()
}

func (p *Pool) InfoFull(addr string) (_ map[string]string, err error) {
	c, err := p.GetClient(addr)
	if err != nil {
		return nil, err
	}
	defer p.PutClient(c)
	return c.InfoFull()
}

type InfoCache struct {
	mu sync.Mutex

	Auth         string
	AuthIdentity RedisAuthIdentity
	data         map[string]map[string]string

	Timeout time.Duration
}

func (s *InfoCache) load(addr string) map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.data != nil {
		return s.data[addr]
	}
	return nil
}

func (s *InfoCache) store(addr string, info map[string]string) map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.data == nil {
		s.data = make(map[string]map[string]string)
	}
	if info != nil {
		s.data[addr] = info
	} else if s.data[addr] == nil {
		s.data[addr] = make(map[string]string)
	}
	return s.data[addr]
}

func (s *InfoCache) Get(addr string) map[string]string {
	info := s.load(addr)
	if info != nil {
		return info
	}
	info, _ = s.getSlow(addr)
	return s.store(addr, info)
}

func (s *InfoCache) GetRunId(addr string) string {
	return s.Get(addr)["run_id"]
}

func (s *InfoCache) getSlow(addr string) (map[string]string, error) {
	auth := s.AuthIdentity
	if !auth.HasAuth() && s.Auth != "" {
		auth = PasswordAuthIdentity(s.Auth)
	}
	c, err := NewClientWithAuthIdentity(addr, auth, s.Timeout)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	return c.Info()
}
