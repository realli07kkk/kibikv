package proxy

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
	"github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
)

func TestACLPoolAdmissionAndIdle(t *testing.T) {
	be := newReactorGateServer(t)
	gate := make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	defer release()
	be.set(func(a []string) *redis.Resp {
		if a[0] == "HELLO" {
			return &redis.Resp{Type: redis.TypeMap, Array: []*redis.Resp{bulkReply("proto"), intReply(3)}}
		}
		return RespOK
	}, func(a []string) <-chan struct{} {
		if a[0] == "SET" {
			return gate
		}
		return nil
	})
	d := newTestRouterWith(t, be.Addr(), func(c *Config) {
		c.CodisACLEnabled = true
		c.BackendNumberDatabases = 4
		c.BackendPrimaryParallel = 4
		c.ACLBackendMaxConnections = 2
	})
	mustNoError(t, d.SetACL(aclTestACL(1, true, "app_ro", "secret")))
	user := aclTestIdentity(1)
	var hold aclBorrows
	a := d.selectUserBackend(be.Addr(), 0, 3, false, user, true, false, &hold)
	if a == nil {
		t.Fatal("单一活跃会话不能预建四条连接")
	}
	waitUntil(t, a.IsConnected)
	sweep := func() { d.expireIdleACL(time.Now().Add(time.Hour)) }
	sweep()
	if a.isClosed() {
		t.Fatal("选路后尚未入队时被回收")
	}
	if c := a.protocol3(); c == nil {
		t.Fatal("未创建独立协议连接")
	} else {
		waitUntil(t, c.IsConnected)
	}
	if c := d.userBackendConn(be.Addr(), 1, 3, false, user, true); c != nil {
		t.Fatal("DB 绕过总配额")
	}
	if c := d.userBackendConn(be.Addr(), 0, 3, true, user, true); c != nil {
		t.Fatal("副本绕过总配额")
	}
	if st := d.aclPools.stats(d.config); st.Active != 2 || st.Created != 2 || st.Rejected != 2 {
		t.Fatal(st)
	}
	r := newRequest()
	r.OpStr, r.Multi, r.ACLIdentity = "SET", queryArgs("SET", "k", "v"), user
	a.PushBack(r)
	hold.release()
	waitUntil(t, func() bool { return commandExists(be.commands(), []string{"SET", "k", "v"}) })
	sweep()
	if a.isClosed() {
		t.Fatal("请求已离开队列但仍待回复时被关闭")
	}
	release()
	waitBatch(t, r)
	if r.Err != nil || string(r.Resp.Value) != "OK" {
		t.Fatal(r.Err, r.Resp)
	}
	releaseRequest(r)
	sweep()
	waitUntil(t, func() bool { return d.aclPools.stats(d.config).Active == 0 })
	if st := d.aclPools.stats(d.config); st.Evicted != 2 || st.LastUsedUnix <= 0 || !a.isClosed() || !a.twin.Load().isClosed() || len(d.userPools.snapshot.Load().primary) != 0 {
		t.Fatal(st)
	}
	if c := d.userBackendConn(be.Addr(), 1, 3, false, user, true); c == nil || c == a {
		t.Fatal("未归还额度")
	}
	mustNoError(t, d.SetACL(aclTestACL(2, true, "app_ro", "new-secret")))
	if c := d.userBackendConn(be.Addr(), 1, 3, false, user, true); c != nil {
		t.Fatal("复用了旧凭据")
	}
	waitUntil(t, func() bool { return d.aclPools.stats(d.config).Active == 0 })
}

func TestACLPoolIsolatedLimits(t *testing.T) {
	a, b := redistest.NewServer(t, nil), redistest.NewServer(t, nil)
	cfg := aclTestConfig()
	cfg.ACLBackendMaxPerUser, cfg.ACLBackendMaxPerNode = 1, 1
	d := NewRouter(cfg)
	defer d.Close()
	mustNoError(t, d.SetACL(aclTestACL(1, true, "app_ro", "secret")))
	u, v := aclTestIdentity(1), aclTestIdentity(1)
	v.Username = "other"
	if d.userBackendConn(a.Addr(), 0, 0, false, u, true) == nil {
		t.Fatal("首个连接未分配")
	}
	if d.userBackendConn(b.Addr(), 0, 0, false, u, true) != nil {
		t.Fatal("同用户跨节点超限")
	}
	if d.userBackendConn(a.Addr(), 0, 0, false, v, true) != nil {
		t.Fatal("同节点跨用户超限")
	}
	if d.userBackendConn(b.Addr(), 0, 0, false, v, true) == nil {
		t.Fatal("无关用户/节点也被拒绝")
	}
}

func TestACLPoolPrimaryOrderAndBusy(t *testing.T) {
	for _, raw := range []bool{false, true} {
		t.Run(fmt.Sprintf("raw=%v", raw), func(t *testing.T) {
			be := redistest.NewServer(t, func(a []string) *redis.Resp { return RespOK })
			d := newTestRouterWith(t, be.Addr(), func(c *Config) {
				c.CodisACLEnabled = true
				c.BackendPrimaryParallel = 4
				c.ACLBackendMaxConnections = 1
				c.ProxyRawPassthrough = raw
			})
			mustNoError(t, d.SetACL(aclTestACL(1, true, "app_ro", "secret")))
			w := newWireSession(t, d, nil)
			auth := rawRespCommand("AUTH", "app_ro", "secret")
			if got := string(w.roundTrip(auth)); got != "+OK\r\n" {
				t.Fatal(got)
			}
			w.send(append(rawRespCommand("SET", "k", "first"), rawRespCommand("SET", "k", "last")...))
			if got := string(w.readN(2)); got != "+OK\r\n+OK\r\n" {
				t.Fatal(got)
			}
			if cmds := be.Commands(); len(cmds) != 3 || cmds[0][0] != "AUTH" || cmds[1][2] != "first" || cmds[2][2] != "last" {
				t.Fatal("后端认证或顺序错误")
			}
			second := newWireSession(t, d, nil)
			second.roundTrip(auth)
			if got := string(second.roundTrip(rawRespCommand("SET", "k", "denied"))); got != "-BUSY ACL backend connection limit reached\r\n" {
				t.Fatal(got)
			}
			if be.CountCommand("SET") != 2 || be.CountCommand("AUTH") != 1 {
				t.Fatal("被拒写仍然拨号或执行")
			}
		})
	}
}
func TestACLPoolFirstProtocolAndFallback(t *testing.T) {
	for _, resp3 := range []bool{false, true} {
		t.Run(fmt.Sprintf("resp3=%v", resp3), func(t *testing.T) {
			be := newReactorGateServer(t)
			be.set(func(args []string) *redis.Resp {
				if args[0] == "HELLO" {
					return &redis.Resp{Type: redis.TypeMap, Array: []*redis.Resp{bulkReply("proto"), intReply(3)}}
				}
				return RespOK
			}, nil)
			secondary := redistest.NewServer(t, func([]string) *redistest.Resp { return redistest.Bulk("replica") })
			cfg := aclTestConfig()
			cfg.ACLBackendMaxConnections = 1
			cfg.RESP3Enabled = true
			d := NewRouter(cfg)
			defer d.Close()
			mustNoError(t, d.SetACL(aclTestACL(1, true, "app_ro", "secret")))
			slot := &models.Slot{Id: 9, BackendAddr: be.Addr(), BackendAddrGroupId: 1, ReplicaGroups: [][]string{{secondary.Addr()}}}
			mustNoError(t, d.FillSlot(slot))
			var b aclBorrows
			user := aclTestIdentity(1)
			r := newRequest()
			r.OpStr, r.Multi, r.resp3, r.ACLIdentity, r.borrows = "GET", queryArgs("GET", "k"), resp3, user, &b
			if err := d.dispatchSlot(r, 9); err != nil {
				t.Fatal(err)
			}
			b.release()
			waitBatch(t, r)
			if r.Err != nil || r.Resp == nil || string(r.Resp.Value) != "OK" {
				t.Fatal(r.Err, r.Resp)
			}
			releaseRequest(r)
			lane := d.userBackendConn(be.Addr(), 0, 0, false, user, true)
			if lane == nil || lane.resp3 != resp3 || lane.twin.Load() != nil || d.aclPools.stats(cfg).Active != 1 || secondary.CountCommand("GET") != 0 {
				t.Fatal("unexpected protocol, excess connection, or no fallback")
			}
			// 对侧协议需要另一个配额，不能复用错误的线协议或多拨号。
			other := newRequest()
			other.resp3, other.Multi = !resp3, queryArgs("GET", "k")
			lane.PushBack(other)
			waitBatch(t, other)
			if other.Err != nil || other.Resp == nil || string(other.Resp.Value) != errACLPoolFull.Error() || lane.twin.Load() != nil {
				t.Fatal(other.Err, other.Resp)
			}
			releaseRequest(other)
		})
	}
}

func TestACLPoolLargeBorrowSet(t *testing.T) {
	var b aclBorrows
	lanes := make([]aclLane, 1024)
	for range 2 {
		for range 3 {
			for i := range lanes {
				b.hold(&lanes[i])
			}
		}
		for i := range lanes {
			if lanes[i].refs.Load() != 1 {
				t.Fatal(i)
			}
		}
		b.release()
		if b.seen != nil || cap(b.others) > 256 {
			t.Fatal("retained large borrow index")
		}
		for i := range lanes {
			if lanes[i].refs.Load() != 0 {
				t.Fatal(i)
			}
		}
	}
}
