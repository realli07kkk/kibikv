// Copyright 2016 CodisLabs. All Rights Reserved.
// Licensed under the MIT (MIT-LICENSE.txt) license.

package topom

import (
	stdcontext "context"
	stderrors "errors"
	"net"
	"reflect"
	"syscall"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/utils/errors"
	"github.com/realli07kkk/kibikv/pkg/utils/log"
)

// 显式标识不能把别的入口改绑到现有记录，也不能给原地址重复计入容量。
func (ctx *context) checkProxyIdentity(p *models.Proxy) error {
	for _, cur := range ctx.proxy {
		if !p.TokenPinned && !cur.TokenPinned {
			continue
		}
		if cur.Token == p.Token && (cur.AdminAddr != p.AdminAddr || cur.ProxyAddr != p.ProxyAddr) ||
			cur.Token != p.Token && (cur.AdminAddr == p.AdminAddr || cur.ProxyAddr == p.ProxyAddr) {
			return errors.New("conflicting proxy identity or endpoint")
		}
	}
	return nil
}

// 生命周期操作保持拓扑写入串行，释放状态锁后只使用独立输入。Close 在释放持锁权前等待归还。
func (s *Topom) proxyIO(fn func() error) error {
	if s.closed {
		return ErrClosedTopom
	}
	s.bg.Add(1)
	s.mu.Unlock()
	defer func() { s.mu.Lock(); s.bg.Done() }()
	return fn()
}

func (s *Topom) CreateProxy(addr string) error { return s.registerProxy(addr, "", true) }

func (s *Topom) OnlineProxy(addr string) error { return s.onlineProxy(addr, "") }

// 不等待 topoWriteMu。入口关闭时 RemoveProxy 或 slot 锁下发可能正在等它应答。
func (s *Topom) recordProxyStop(r proxy.StopReceipt) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	snap := s.topo.Load()
	if s.closed || !s.online || snap == nil || !r.Matches(snap.proxy[r.Token]) {
		return false
	}
	if s.stoppedProxies == nil {
		s.stoppedProxies = make(map[string]string)
	}
	s.stoppedProxies[r.Token] = snap.proxy[r.Token].StopDigest
	return true
}

func (s *Topom) onlineProxy(addr, expectedToken string) error {
	return s.registerProxy(addr, expectedToken, false)
}

func (s *Topom) registerProxy(addr, expectedToken string, create bool) error {
	s.topoWriteMu.Lock()
	defer s.topoWriteMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.online {
		return ErrNotOnline
	}
	var p *models.Proxy
	var c *proxy.ApiClient
	err := s.proxyIO(func() error {
		if s.managed != nil && s.managed.resources[addr].Kind != "proxy" {
			return errors.New("proxy outside cluster inventory")
		}
		api := proxy.NewApiClient(addr)
		api.ProxyTransport = s.proxyTransport
		api.SetTimeout(3 * time.Second)
		var err error
		p, err = api.Model()
		if err != nil || p.Token == "" || p.AdminAddr == "" {
			return errors.Errorf("proxy@%s fetch model failed", addr)
		}
		if s.managed != nil && !s.managed.resources[addr].MatchesProxy(p, s.managed.Name) {
			return errors.New("proxy identity mismatch")
		}
		c = s.newProxyClient(p)
		if err := c.XPing(); err != nil {
			return errors.Errorf("proxy@%s check xauth failed", addr)
		}
		return s.confirmOwnership()
	})
	if err != nil {
		return err
	}
	ctx, err := s.newContext()
	if err != nil {
		return err
	}
	if err := ctx.checkProxyIdentity(p); err != nil {
		return err
	}
	old := ctx.proxy[p.Token]
	if expectedToken != "" && (p.Token != expectedToken || old == nil || old.AdminAddr != addr) {
		return errors.New("stale proxy sample")
	}
	if old != nil && create {
		return errors.Errorf("proxy-[%s] already exists", p.Token)
	}
	defer s.dirtyProxyCache(p.Token)
	p.ReinitRequired = true
	if old == nil {
		p.Id = ctx.maxProxyId() + 1
		err = s.storeCreateProxy(p)
	} else {
		p.Id = old.Id
		err = s.storeUpdateProxy(p)
	}
	if err != nil {
		return err
	}
	return s.reinitProxy(p, c)
}

func (s *Topom) RemoveProxy(token string, force bool) error {
	s.topoWriteMu.Lock()
	defer s.topoWriteMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, err := s.newContext()
	if err != nil {
		return err
	}

	p, err := ctx.getProxy(token)
	if err != nil {
		return err
	}
	c := s.newProxyClient(p)
	c.SetTimeout(3 * time.Second)

	// 明确记录可能已送达的关闭请求，网络不明时仍把入口纳入拓扑。
	p = cloneProxy(p)
	if !p.ReinitRequired {
		p.ReinitRequired = true
		if err := s.storeUpdateProxy(p); err != nil {
			return err
		}
	}
	err = s.proxyIO(func() error {
		if err := s.confirmOwnership(); err != nil {
			return err
		}
		if err := c.Shutdown(); err != nil {
			log.WarnErrorf(err, "proxy-[%s] shutdown failed, force remove = %t", token, force)
			if !force || !proxyListenersStopped(p) {
				return errors.Errorf("proxy-[%s] shutdown unconfirmed, retained until full reinitialization", token)
			}
		}
		return s.confirmOwnership()
	})
	if err != nil {
		return err
	}
	if s.closed {
		return ErrClosedTopom
	}
	defer s.dirtyProxyCache(p.Token)

	return s.storeRemoveProxy(p)
}

// 显式强制移除已停机实例时，超时、管理接口错误或仍在监听均不能证明停机。
func proxyListenersStopped(p *models.Proxy) bool {
	for _, addr := range []string{p.AdminAddr, p.ProxyAddr} {
		c, err := net.DialTimeout("tcp", addr, 300*time.Millisecond)
		if c != nil {
			c.Close()
		}
		if !stderrors.Is(err, syscall.ECONNREFUSED) {
			log.Warnf("proxy listener %s stop unconfirmed: %v", addr, err)
			return false
		}
	}
	return true
}

func (s *Topom) ReinitProxy(token string) error {
	s.topoWriteMu.Lock()
	defer s.topoWriteMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, err := s.newContext()
	if err != nil {
		return err
	}

	p, err := ctx.getProxy(token)
	if err != nil {
		return err
	}
	c := s.newProxyClient(p)

	p = cloneProxy(p)
	if !p.ReinitRequired {
		p.ReinitRequired = true
		if err := s.storeUpdateProxy(p); err != nil {
			return err
		}
	}
	defer s.dirtyProxyCache(p.Token)
	return s.reinitProxy(p, c)
}

func (s *Topom) newProxyClient(p *models.Proxy) *proxy.ApiClient {
	c := proxy.NewApiClient(p.AdminAddr)
	c.ProxyTransport = s.proxyTransport
	c.SetTimeout(5 * time.Second)
	c.SetXAuth(s.config.ProductName, s.config.ProductAuth, p.Token)
	return c
}

// nextDispatchVersion returns the (DispatchEpoch, DispatchSeq) stamped on a
// new FillSlots dispatch intent. Callers must hold s.mu.
//
// DispatchEpoch is the CreateRevision of the persistent /topom lock this
// Core holds, so two Core tenures can never share an epoch. It is
// only meaningful while online; a Topom with no lock emits an unversioned
// (0, 0) intent, which proxies accept only before they have a watermark.
func (s *Topom) nextDispatchVersion() (epoch, seq int64) {
	s.dispatchSeq++
	if s.lock == nil {
		return 0, 0
	}
	return s.lock.CreateRevision, s.dispatchSeq
}

// stampDispatchVersion writes one dispatch version onto a per-proxy slot
// slice. Each proxy gets its own models.Slot copies from ctx.toSlotSlice, so
// they can be stamped in place without sharing state across the fan-out.
func stampDispatchVersion(slots []*models.Slot, epoch, seq int64) {
	for _, m := range slots {
		m.DispatchEpoch = epoch
		m.DispatchSeq = seq
	}
}

func (s *Topom) reinitProxy(p *models.Proxy, c *proxy.ApiClient) error {
	snap := s.topo.Load()
	if snap == nil || snap.proxy[p.Token] == nil {
		return errors.New("missing proxy initialization snapshot")
	}
	epoch, seq := s.nextDispatchVersion()
	current := func() bool {
		now := s.topo.Load()
		if now == snap {
			return true
		}
		return now != nil && reflect.DeepEqual(snap.proxy[p.Token], now.proxy[p.Token]) && reflect.DeepEqual(snap.acl, now.acl) &&
			reflect.DeepEqual(snap.policies, now.policies) && reflect.DeepEqual(snap.proxyQPSLimit, now.proxyQPSLimit) &&
			snap.forwardMethod == now.forwardMethod && reflect.DeepEqual(snap.group, now.group) && reflect.DeepEqual(snap.slots, now.slots) &&
			reflect.DeepEqual(snap.sentinel, now.sentinel)
	}
	err := s.proxyIO(func() error {
		ctx, cancel := stdcontext.WithTimeout(stdcontext.Background(), 10*time.Second)
		defer cancel()
		deadline, _ := ctx.Deadline()
		budget := func() error {
			remaining := time.Until(deadline)
			if remaining <= 0 {
				return stdcontext.DeadlineExceeded
			}
			if s.closedFlag.Load() {
				return ErrClosedTopom
			}
			c.SetTimeout(min(remaining, 5*time.Second))
			return nil
		}
		if err := s.confirmOwnershipContext(ctx); err != nil {
			return err
		}
		slots, err := snap.newContext().toSlotSliceWithin(ctx, snap.slots, p)
		if err != nil {
			return err
		}
		stampDispatchVersion(slots, epoch, seq)
		if err := budget(); err != nil {
			return err
		}
		receipt, err := c.ApplySlots(slots)
		if err != nil || len(receipt.Pending) != 0 {
			return errors.Errorf("proxy-[%s] fillslots unconfirmed", p.Token)
		}
		if err := budget(); err != nil {
			return err
		}
		if err := c.SetACL(snap.acl); err != nil {
			return errors.Errorf("proxy-[%s] set acl failed", p.Token)
		}
		if q := snap.proxyQPSLimit; shouldSyncProxyQPSLimit(q) {
			if err := budget(); err != nil {
				return err
			}
			if err := c.SetQPSLimit(q.Revision, q.Limit); err != nil {
				return errors.Errorf("proxy-[%s] set qps limit failed", p.Token)
			}
		}
		if err := restorePolicies(c, p.Token, snap.policies, budget); err != nil {
			return err
		}
		if err := budget(); err != nil {
			return err
		}
		if err := c.SetSentinels(snap.sentinel); err != nil {
			return errors.Errorf("proxy-[%s] set sentinels failed", p.Token)
		}
		if err := budget(); err != nil {
			return err
		}
		actual, err := c.Model()
		if err != nil || actual.Token != p.Token || actual.StartTime != p.StartTime || actual.AdminAddr != p.AdminAddr ||
			actual.ProxyAddr != p.ProxyAddr || !current() {
			return errors.Errorf("proxy-[%s] process or configuration changed", p.Token)
		}
		if err := s.confirmOwnershipContext(ctx); err != nil {
			return err
		}
		if err := budget(); err != nil {
			return err
		}
		if err := c.StartWithCore(s.model.AdminAddr); err != nil {
			return errors.Errorf("proxy-[%s] start failed", p.Token)
		}
		return s.confirmOwnershipContext(ctx)
	})
	if err != nil {
		return err
	}
	if s.closed {
		return ErrClosedTopom
	}
	if !current() {
		return errors.New("configuration changed during proxy initialization")
	}
	cp := *p
	cp.ReinitRequired = false
	return s.storeUpdateProxy(&cp)
}

// 仍可能持有旧路由的实例恢复管理连接后，必须先完成全量路由下发。
func (ctx *context) checkProxyRouting() error {
	for token, p := range ctx.proxy {
		if p.ReinitRequired {
			return errors.Errorf("proxy-[%s] requires full reinitialization", token)
		}
	}
	return nil
}

func (s *Topom) resyncSlotMappingsByGroupId(ctx *context, gid int) error {
	return s.resyncSlotMappings(ctx, ctx.getSlotMappingsByGroupId(gid)...)
}

// 以实际生效版本为准。未上报 ACL 或回调地址的老 Proxy 仍走原纳管流程。
func (s *Topom) reconcileProxyConfig(p *models.Proxy, st *proxy.Stats) {
	snap := s.topo.Load()
	if snap == nil || snap.proxy[p.Token] == nil || snap.proxy[p.Token].AdminAddr != p.AdminAddr || snap.proxy[p.Token].StartTime != p.StartTime || s.closedFlag.Load() {
		return
	}
	c := s.newProxyClient(p)
	c.SetTimeout(time.Second)
	if a := snap.acl; a != nil && st.ACLRevision != nil && *st.ACLRevision < a.Revision {
		if err := c.SetACL(a); err != nil {
			log.WarnErrorf(err, "repair ACL on %s", p.Token)
		}
	}
	if q := snap.proxyQPSLimit; shouldSyncProxyQPSLimit(q) && (st.QPSLimit == nil || st.QPSLimit.Revision < q.Revision) {
		if err := c.SetQPSLimit(q.Revision, q.Limit); err != nil {
			log.WarnErrorf(err, "repair QPS limit on %s", p.Token)
		}
	}
	repairPolicies(c, p.Token, snap.policies, st)
	if addr := st.BroadcastDashboard; addr != nil && *addr != s.model.AdminAddr {
		if err := c.StartWithCore(s.model.AdminAddr); err != nil {
			log.WarnErrorf(err, "repair broadcast core on %s", p.Token)
		}
	}
}
