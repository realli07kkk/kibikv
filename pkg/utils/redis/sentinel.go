// Copyright 2016 CodisLabs. All Rights Reserved.
// Licensed under the MIT (MIT-LICENSE.txt) license.

package redis

import (
	"context"
	stderrors "errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/utils/errors"
	"github.com/realli07kkk/kibikv/pkg/utils/sync2/atomic2"
	"github.com/realli07kkk/kibikv/pkg/utils/tlsconfig"

	goredis "github.com/redis/go-redis/v9"
)

type Sentinel struct {
	context.Context
	Cancel context.CancelFunc

	Product, Auth, Username string
	tls                     tlsconfig.Peer

	LogFunc func(format string, args ...any)
	ErrFunc func(err error, format string, args ...any)

	// 只在本次监控内比较配置版本，重新创建监控时重新建立基线。
	observedMu sync.Mutex
	observed   map[int]masterObservation
}

type masterObservation struct {
	epoch int64
	addr  string
}

// WithTLS 只设置 Sentinel 本身的连接，监控主库使用的 ACL 身份仍独立。
func (s *Sentinel) WithTLS(p tlsconfig.Peer) *Sentinel { s.tls = p; return s }

func NewSentinel(product, auth string) *Sentinel {
	return NewSentinelWithAuthIdentity(product, PasswordAuthIdentity(auth))
}

func NewSentinelWithAuthIdentity(product string, auth RedisAuthIdentity) *Sentinel {
	s := &Sentinel{Product: product, Auth: auth.Password, Username: auth.Username}
	s.Context, s.Cancel = context.WithCancel(context.Background())
	return s
}

func (s *Sentinel) IsCanceled() bool {
	select {
	case <-s.Context.Done():
		return true
	default:
		return false
	}
}

func (s *Sentinel) NodeName(gid int) string {
	return fmt.Sprintf("%s-%d", s.Product, gid)
}

func (s *Sentinel) isSameProduct(name string) (gid int, _ bool) {
	if !strings.HasPrefix(name, s.Product) {
		return 0, false
	}
	var suffix = name[len(s.Product):]
	if len(suffix) <= 1 || suffix[0] != '-' {
		return 0, false
	}
	n, err := strconv.Atoi(suffix[1:])
	if err != nil || n <= 0 || n > models.MaxGroupId || strconv.Itoa(n) != suffix[1:] {
		return 0, false
	}
	return n, true
}

func (s *Sentinel) printf(format string, args ...any) {
	if s.LogFunc != nil {
		s.LogFunc(format, args...)
	}
}

func (s *Sentinel) errorf(err error, format string, args ...any) {
	if s.ErrFunc != nil {
		s.ErrFunc(err, format, args...)
	}
}

// isContextCanceled and isContextDone classify errors via errors.Is so that
// %w wrapping around context sentinels (for example inside go-redis) keeps the
// original cancellation semantics.
func isContextCanceled(err error) bool {
	return stderrors.Is(err, context.Canceled)
}

func isContextDone(err error) bool {
	return isContextCanceled(err) || stderrors.Is(err, context.DeadlineExceeded)
}

func (s *Sentinel) do(sentinel string, timeout time.Duration,
	fn func(client *Client) error) error {
	c, err := NewClientWithAuthIdentity(sentinel, RedisAuthIdentity{TLS: s.tls}, timeout)
	if err != nil {
		return err
	}
	defer c.Close()
	return fn(c)
}

func (s *Sentinel) dispatch(ctx context.Context, sentinel string, timeout time.Duration,
	fn func(client *Client) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	c, err := newClientWithContext(ctx, sentinel, RedisAuthIdentity{TLS: s.tls}, timeout)
	if err != nil {
		return err
	}
	defer c.Close()

	if err := ctx.Err(); err != nil {
		return errors.Trace(err)
	}
	err = fn(c)
	if ctx.Err() != nil {
		return errors.Trace(ctx.Err())
	}
	return err
}

func (s *Sentinel) subscribeCommand(client *Client, sentinel string,
	onSubscribed func()) error {
	ctx, cancel := client.context()
	defer cancel()

	const channel = "+switch-master"
	pubsub := client.client.Subscribe(ctx, channel)
	closed := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		_ = pubsub.Close()
		close(closed)
	})
	defer func() {
		if stop() {
			_ = pubsub.Close()
		} else {
			<-closed
		}
	}()

	reply, err := pubsub.Receive(ctx)
	if err != nil {
		return errors.Trace(err)
	}
	sub, ok := reply.(*goredis.Subscription)
	if !ok || sub.Kind != "subscribe" || sub.Channel != channel {
		return errors.Errorf("invalid response = %v", reply)
	}
	onSubscribed()
	for {
		message, err := pubsub.ReceiveMessage(ctx)
		if err != nil {
			return errors.Trace(err)
		}
		values := []string{"message", message.Channel, message.Payload}
		s.printf("sentinel-[%s] subscribe event %v", sentinel, values)

		switch message.Channel {
		case "+switch-master":
			var params = strings.SplitN(message.Payload, " ", 2)
			if len(params) != 2 {
				return errors.Errorf("invalid response = %v", values)
			}
			_, yes := s.isSameProduct(params[0])
			if yes {
				return nil
			}
		}
	}
}

func (s *Sentinel) subscribeDispatch(ctx context.Context, sentinel string, timeout time.Duration,
	onSubscribed func()) (bool, error) {
	var err = s.dispatch(ctx, sentinel, timeout, func(c *Client) error {
		return s.subscribeCommand(c, sentinel, onSubscribed)
	})
	if err != nil {
		if isContextDone(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func (s *Sentinel) Subscribe(sentinels []string, timeout time.Duration, onMajoritySubscribed func()) bool {
	cntx, cancel := context.WithTimeout(s.Context, timeout)
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()

	timeout += time.Second * 5
	results := make(chan bool, len(sentinels))

	var majority = 1 + len(sentinels)/2

	var subscribed atomic2.Int64
	for i := range sentinels {
		wg.Add(1)
		go func(sentinel string) {
			defer wg.Done()
			notified, err := s.subscribeDispatch(cntx, sentinel, timeout, func() {
				if subscribed.Incr() == int64(majority) {
					onMajoritySubscribed()
				}
			})
			if err != nil {
				s.errorf(err, "sentinel-[%s] subscribe failed", sentinel)
			}
			results <- notified
		}(sentinels[i])
	}

	for alive := len(sentinels); ; alive-- {
		if alive < majority {
			if cntx.Err() == nil {
				s.printf("sentinel subscribe lost majority (%d/%d)", alive, len(sentinels))
			}
			return false
		}
		select {
		case <-cntx.Done():
			if cntx.Err() != context.DeadlineExceeded {
				s.printf("sentinel subscribe canceled (%v)", cntx.Err())
			}
			return false
		case notified := <-results:
			if notified {
				s.printf("sentinel subscribe notified +switch-master")
				return true
			}
		}
	}
}

func (s *Sentinel) existsCommand(client *Client, names []string) (map[string]bool, error) {
	defer func() {
		if !client.isRecyclable() {
			client.Close()
		}
	}()
	for _, name := range names {
		if err := client.Send("SENTINEL", "get-master-addr-by-name", name); err != nil {
			return nil, errors.Trace(err)
		}
	}
	if len(names) != 0 {
		if err := client.Flush(); err != nil {
			return nil, errors.Trace(err)
		}
	}
	exists := make(map[string]bool, len(names))
	for _, name := range names {
		r, err := client.Receive()
		if err != nil {
			return nil, errors.Trace(err)
		}
		exists[name] = (r != nil)
	}
	return exists, nil
}

func (s *Sentinel) slavesCommand(client *Client, names []string) (map[string][]map[string]string, error) {
	defer func() {
		if !client.isRecyclable() {
			client.Close()
		}
	}()
	exists, err := s.existsCommand(client, names)
	if err != nil {
		return nil, err
	}
	var pending int
	for _, name := range names {
		if !exists[name] {
			continue
		}
		pending++
		if err := client.Send("SENTINEL", "slaves", name); err != nil {
			return nil, errors.Trace(err)
		}
	}
	if pending != 0 {
		if err := client.Flush(); err != nil {
			return nil, errors.Trace(err)
		}
	}
	results := make(map[string][]map[string]string, len(names))
	for _, name := range names {
		if !exists[name] {
			continue
		}
		values, err := replyValues(client.Receive())
		if err != nil {
			return nil, errors.Trace(err)
		}
		var slaves []map[string]string
		for i := range values {
			m, err := replyStringMap(values[i])
			if err != nil {
				return nil, errors.Trace(err)
			}
			slaves = append(slaves, m)
		}
		results[name] = slaves
	}
	return results, nil
}

func (s *Sentinel) mastersCommand(client *Client) (map[int]map[string]string, error) {
	defer func() {
		if !client.isRecyclable() {
			client.Close()
		}
	}()
	values, err := replyValues(client.Do("SENTINEL", "masters"))
	if err != nil {
		return nil, errors.Trace(err)
	}
	var masters = make(map[int]map[string]string)
	for i := range values {
		p, err := replyStringMap(values[i])
		if err != nil {
			return nil, errors.Trace(err)
		}
		gid, yes := s.isSameProduct(p["name"])
		if yes {
			if masters[gid] != nil {
				return nil, errors.Errorf("duplicate sentinel master for group-[%d]", gid)
			}
			masters[gid] = p
		}
	}
	return masters, nil
}

func (s *Sentinel) mastersDispatch(ctx context.Context, sentinel string, timeout time.Duration) (map[int]*SentinelMaster, error) {
	var masters = make(map[int]*SentinelMaster)
	var err = s.dispatch(ctx, sentinel, timeout, func(c *Client) error {
		p, err := s.mastersCommand(c)
		if err != nil {
			return err
		}
		for gid, master := range p {
			epoch, err := strconv.ParseInt(master["config-epoch"], 10, 64)
			if err != nil || epoch < 0 {
				s.printf("sentinel-[%s] masters parse %s failed, config-epoch = '%s'",
					sentinel, master["name"], master["config-epoch"])
				continue
			}
			var ip, port = master["ip"], master["port"]
			num, err := strconv.ParseUint(port, 10, 16)
			if ip == "" || strings.ContainsAny(ip, " \t\r\n") || err != nil || num == 0 {
				s.printf("sentinel-[%s] masters parse %s failed, ip:port = '%s:%s'",
					sentinel, master["name"], ip, port)
				continue
			}
			masters[gid] = &SentinelMaster{
				Addr: net.JoinHostPort(ip, port),
				Info: master, Epoch: epoch,
			}
		}
		return nil
	})
	if err != nil {
		if isContextCanceled(err) {
			return nil, nil
		}
		return nil, err
	}
	return masters, nil
}

type SentinelMaster struct {
	Addr  string
	Info  map[string]string
	Epoch int64
}

func (s *Sentinel) Masters(sentinels []string, timeout time.Duration) (map[int]string, error) {
	masters, _, err := s.MastersWithEpoch(sentinels, timeout)
	return masters, err
}

// MastersWithEpoch 从同一轮已通过多数响应与冲突检查的结果中返回地址和配置版本。
// 不能在返回地址后再查询下一轮可能已经覆盖的 observed。
func (s *Sentinel) MastersWithEpoch(sentinels []string, timeout time.Duration) (map[int]string, map[int]int64, error) {
	cntx, cancel := context.WithTimeout(s.Context, timeout)
	// 取消会中断正在读取的连接，返回前还要收回查询协程和它们的日志回调。
	// results 可容纳所有结果，超时停止收票不会让发送者阻塞。
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()

	timeout += time.Second * 5
	results := make(chan map[int]*SentinelMaster, len(sentinels))

	var majority = 1 + len(sentinels)/2

	for _, sentinel := range sentinels {
		wg.Go(func() {
			masters, err := s.mastersDispatch(cntx, sentinel, timeout)
			if err != nil {
				s.errorf(err, "sentinel-[%s] masters failed", sentinel)
			}
			results <- masters
		})
	}

	current := make(map[int]masterObservation)

	var voted int
collect:
	for range sentinels {
		select {
		case <-cntx.Done():
			break collect
		case m := <-results:
			if m == nil {
				continue
			}
			for gid, master := range m {
				prev, ok := current[gid]
				switch {
				case !ok || prev.epoch < master.Epoch:
					current[gid] = masterObservation{epoch: master.Epoch, addr: master.Addr}
				case prev.epoch == master.Epoch && prev.addr != master.Addr:
					// 同一配置版本主地址冲突，不能由响应到达顺序决定路由。
					current[gid] = masterObservation{epoch: master.Epoch}
				}
			}
			voted += 1
		}
	}
	if err := cntx.Err(); err != nil && err != context.DeadlineExceeded {
		return nil, nil, errors.Trace(err)
	}
	if voted != len(sentinels) {
		s.printf("sentinel masters voted = (%d/%d) masters = %d (%v)", voted, len(sentinels), len(current), cntx.Err())
	}
	if voted < majority {
		return nil, nil, errors.Errorf("lost majority (%d/%d)", voted, len(sentinels))
	}
	accepted := s.acceptMasters(current)
	epochs := make(map[int]int64, len(accepted))
	for gid := range accepted {
		epochs[gid] = current[gid].epoch
	}
	return accepted, epochs, nil
}

// 仅达到多数响应的轮次可推进配置版本。缺少新主报告时不重发历史地址，
// 以免覆盖 Core 的更新。一个组的旧报告不能阻塞其他组恢复。
func (s *Sentinel) acceptMasters(current map[int]masterObservation) map[int]string {
	masters := make(map[int]string)
	s.observedMu.Lock()
	if s.observed == nil {
		s.observed = make(map[int]masterObservation)
	}
	for gid, next := range current {
		prev, ok := s.observed[gid]
		if ok && (next.epoch < prev.epoch || next.epoch == prev.epoch && prev.addr != "" && prev.addr != next.addr) {
			continue
		}
		s.observed[gid] = next
		if next.addr != "" {
			masters[gid] = next.addr
		}
	}
	s.observedMu.Unlock()
	for gid, next := range current {
		if masters[gid] == "" {
			s.printf("ignored stale or conflicting sentinel master for group-[%d], config-epoch = %d", gid, next.epoch)
		}
	}
	return masters
}

type MonitorConfig struct {
	Quorum          int
	ParallelSyncs   int
	DownAfter       time.Duration
	FailoverTimeout time.Duration

	NotificationScript   string
	ClientReconfigScript string
}

func (s *Sentinel) monitorGroupsCommand(client *Client, sentniel string, config *MonitorConfig, groups map[int]*net.TCPAddr) error {
	defer func() {
		if !client.isRecyclable() {
			client.Close()
		}
	}()
	var names []string
	for gid := range groups {
		names = append(names, s.NodeName(gid))
	}
	if err := s.removeCommand(client, names); err != nil {
		return err
	}
	for gid, tcpAddr := range groups {
		var ip, port = tcpAddr.IP.String(), tcpAddr.Port
		if err := client.Send("SENTINEL", "monitor", s.NodeName(gid), ip, port, config.Quorum); err != nil {
			return errors.Trace(err)
		}
	}
	if len(groups) != 0 {
		if err := client.Flush(); err != nil {
			return errors.Trace(err)
		}
	}
	for range groups {
		_, err := client.Receive()
		if err != nil {
			return errors.Trace(err)
		}
	}
	for gid := range groups {
		var args = []any{"set", s.NodeName(gid)}
		if config.ParallelSyncs != 0 {
			args = append(args, "parallel-syncs", config.ParallelSyncs)
		}
		if config.DownAfter != 0 {
			args = append(args, "down-after-milliseconds", int(config.DownAfter/time.Millisecond))
		}
		if config.FailoverTimeout != 0 {
			args = append(args, "failover-timeout", int(config.FailoverTimeout/time.Millisecond))
		}
		if s.Username != "" {
			args = append(args, "auth-user", s.Username)
		}
		if s.Auth != "" {
			args = append(args, "auth-pass", s.Auth)
		}
		if config.NotificationScript != "" {
			args = append(args, "notification-script", config.NotificationScript)
		}
		if config.ClientReconfigScript != "" {
			args = append(args, "client-reconfig-script", config.ClientReconfigScript)
		}
		if err := client.Send("SENTINEL", args...); err != nil {
			return errors.Trace(err)
		}
	}
	if len(groups) != 0 {
		if err := client.Flush(); err != nil {
			return errors.Trace(err)
		}
	}
	for range groups {
		_, err := client.Receive()
		if err != nil {
			return errors.Trace(err)
		}
	}
	return nil
}

func (s *Sentinel) monitorGroupsDispatch(ctx context.Context, sentinel string, timeout time.Duration,
	config *MonitorConfig, groups map[int]*net.TCPAddr) error {
	var err = s.dispatch(ctx, sentinel, timeout, func(c *Client) error {
		return s.monitorGroupsCommand(c, sentinel, config, groups)
	})
	if err != nil {
		if isContextCanceled(err) {
			return nil
		}
		return err
	}
	return nil
}

func (s *Sentinel) MonitorGroups(sentinels []string, timeout time.Duration, config *MonitorConfig, groups map[int]string) error {
	cntx, cancel := context.WithTimeout(s.Context, timeout)
	defer cancel()

	resolve := make(map[int]*net.TCPAddr)

	var exit = make(chan error, 1)

	go func() (err error) {
		defer func() {
			exit <- err
		}()
		for gid, addr := range groups {
			if err := cntx.Err(); err != nil {
				return errors.Trace(err)
			}
			tcpAddr, err := net.ResolveTCPAddr("tcp", addr)
			if err != nil {
				s.printf("sentinel monitor resolve tcp address of %s failed, %s", addr, err)
				return errors.Trace(err)
			}
			resolve[gid] = tcpAddr
		}
		return nil
	}()

	select {
	case <-cntx.Done():
		if cntx.Err() != context.DeadlineExceeded {
			s.printf("sentinel monitor canceled (%v)", cntx.Err())
		} else {
			s.printf("sentinel montior resolve tcp address (%v)", cntx.Err())
		}
		return errors.Trace(cntx.Err())
	case err := <-exit:
		if err != nil {
			return err
		}
	}

	timeout += time.Second * 5
	results := make(chan error, len(sentinels))

	for i := range sentinels {
		go func(sentinel string) {
			err := s.monitorGroupsDispatch(cntx, sentinel, timeout, config, resolve)
			if err != nil {
				s.errorf(err, "sentinel-[%s] monitor failed", sentinel)
			}
			results <- err
		}(sentinels[i])
	}

	var last error
	for range sentinels {
		select {
		case <-cntx.Done():
			if last != nil {
				return last
			}
			return errors.Trace(cntx.Err())
		case err := <-results:
			if err != nil {
				last = err
			}
		}
	}
	return last
}

func (s *Sentinel) removeCommand(client *Client, names []string) error {
	defer func() {
		if !client.isRecyclable() {
			client.Close()
		}
	}()
	exists, err := s.existsCommand(client, names)
	if err != nil {
		return err
	}
	var pending int
	for _, name := range names {
		if !exists[name] {
			continue
		}
		pending++
		if err := client.Send("SENTINEL", "remove", name); err != nil {
			return errors.Trace(err)
		}
	}
	if pending != 0 {
		if err := client.Flush(); err != nil {
			return errors.Trace(err)
		}
	}
	for _, name := range names {
		if !exists[name] {
			continue
		}
		_, err := client.Receive()
		if err != nil {
			return errors.Trace(err)
		}
	}
	return nil
}

func (s *Sentinel) removeGroupsDispatch(ctx context.Context, sentinel string, timeout time.Duration,
	groups map[int]bool) error {
	var names []string
	for gid := range groups {
		names = append(names, s.NodeName(gid))
	}
	var err = s.dispatch(ctx, sentinel, timeout, func(c *Client) error {
		return s.removeCommand(c, names)
	})
	if err != nil {
		if isContextCanceled(err) {
			return nil
		}
		return err
	}
	return nil
}

func (s *Sentinel) RemoveGroups(sentinels []string, timeout time.Duration, groups map[int]bool) error {
	cntx, cancel := context.WithTimeout(s.Context, timeout)
	defer cancel()

	timeout += time.Second * 5
	results := make(chan error, len(sentinels))

	for i := range sentinels {
		go func(sentinel string) {
			err := s.removeGroupsDispatch(cntx, sentinel, timeout, groups)
			if err != nil {
				s.errorf(err, "sentinel-[%s] remove failed", sentinel)
			}
			results <- err
		}(sentinels[i])
	}

	var last error
	for range sentinels {
		select {
		case <-cntx.Done():
			if last != nil {
				return last
			}
			return errors.Trace(cntx.Err())
		case err := <-results:
			if err != nil {
				last = err
			}
		}
	}
	return last
}

func (s *Sentinel) removeGroupsAllDispatch(ctx context.Context, sentinel string, timeout time.Duration) error {
	var err = s.dispatch(ctx, sentinel, timeout, func(c *Client) error {
		masters, err := s.mastersCommand(c)
		if err != nil {
			return err
		}
		var names []string
		for gid := range masters {
			names = append(names, s.NodeName(gid))
		}
		return s.removeCommand(c, names)
	})
	if err != nil {
		if isContextCanceled(err) {
			return nil
		}
		return err
	}
	return nil
}

func (s *Sentinel) RemoveGroupsAll(sentinels []string, timeout time.Duration) error {
	cntx, cancel := context.WithTimeout(s.Context, timeout)
	defer cancel()

	timeout += time.Second * 5
	results := make(chan error, len(sentinels))

	for i := range sentinels {
		go func(sentinel string) {
			err := s.removeGroupsAllDispatch(cntx, sentinel, timeout)
			if err != nil {
				s.errorf(err, "sentinel-[%s] remove failed", sentinel)
			}
			results <- err
		}(sentinels[i])
	}

	var last error
	for range sentinels {
		select {
		case <-cntx.Done():
			if last != nil {
				return last
			}
			return errors.Trace(cntx.Err())
		case err := <-results:
			if err != nil {
				last = err
			}
		}
	}
	return last
}

type SentinelGroup struct {
	Master map[string]string   `json:"master"`
	Slaves []map[string]string `json:"slaves,omitempty"`
}

func (s *Sentinel) MastersAndSlavesClient(client *Client) (map[string]*SentinelGroup, error) {
	defer func() {
		if !client.isRecyclable() {
			client.Close()
		}
	}()
	masters, err := s.mastersCommand(client)
	if err != nil {
		return nil, err
	}
	var names []string
	for gid := range masters {
		names = append(names, s.NodeName(gid))
	}
	slaves, err := s.slavesCommand(client, names)
	if err != nil {
		return nil, err
	}
	results := make(map[string]*SentinelGroup, len(masters))
	for gid, master := range masters {
		var name = s.NodeName(gid)
		results[name] = &SentinelGroup{
			Master: master, Slaves: slaves[name],
		}
	}
	return results, nil
}

func (s *Sentinel) MastersAndSlaves(sentinel string, timeout time.Duration) (map[string]*SentinelGroup, error) {
	var results map[string]*SentinelGroup
	var err = s.do(sentinel, timeout, func(c *Client) error {
		m, err := s.MastersAndSlavesClient(c)
		if err != nil {
			return err
		}
		results = m
		return nil
	})
	if err != nil {
		return nil, err
	}
	return results, nil
}

func (s *Sentinel) FlushConfig(sentinel string, timeout time.Duration) error {
	return s.do(sentinel, timeout, func(c *Client) error {
		_, err := c.Do("SENTINEL", "flushconfig")
		if err != nil {
			return err
		}
		return nil
	})
}
