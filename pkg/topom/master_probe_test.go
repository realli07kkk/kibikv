package topom

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
	"github.com/realli07kkk/kibikv/pkg/utils/redis"
)

func TestMasterAliasProbeRechecksGroup(t *testing.T) {
	tm := openRouteTestTopom(t)
	started, release := make(chan struct{}, 1), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	node := func(id string, delay bool) string {
		return redistest.NewServer(t, func(args []string) *redistest.Resp {
			if strings.EqualFold(args[0], "INFO") {
				if delay {
					started <- struct{}{}
					<-release
				}
				return redistest.Bulk("run_id:" + id + "\r\n")
			}
			return redistest.OK()
		}).Addr()
	}
	a, b, alias := node("a", false), node("b", false), node("b", true)
	contextCreateGroup(t, tm, statsTestGroup(1, a, b))
	c, d := node("c", false), node("d", false)
	e := node("e", false)
	contextCreateGroup(t, tm, statsTestGroup(2, c, d))
	contextCreateGroup(t, tm, statsTestGroup(3, e))
	report := func(addr string, epoch int64) error {
		return tm.switchMasterEpochs(map[int]string{1: addr}, map[int]int64{1: epoch}, nil)
	}
	done := make(chan error, 1)
	go func() {
		done <- tm.switchMasterEpochs(map[int]string{1: alias, 2: d}, map[int]int64{1: 5, 2: 5}, nil)
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("未收到别名探测")
	}
	if !tm.topoWriteMu.TryLock() {
		t.Error("INFO 等待期间仍占用 topoWriteMu")
	} else {
		tm.topoWriteMu.Unlock()
	}
	if !tm.mu.TryLock() {
		t.Error("INFO 等待期间仍占用 Topom.mu")
	} else {
		tm.mu.Unlock()
	}
	if t.Failed() {
		unblock()
		<-done
		return
	}
	// 真实提交两次，成员顺序恢复，但旧别名结果不能跨过组版本。
	if err := report(b, 1); err != nil {
		t.Fatal(err)
	}
	if err := tm.switchMasterEpochs(map[int]string{1: a, 3: e}, map[int]int64{1: 2, 3: 2}, nil); err != nil {
		t.Fatal(err)
	}
	unblock()
	if err := <-done; err == nil {
		t.Fatal("旧探测未要求重新核对")
	}
	if g := getGroup(t, tm, 1); g.Servers[0].Addr != a || g.Master.Epoch != 2 {
		t.Fatalf("旧探测覆盖新组 %+v", g)
	}
	if g := getGroup(t, tm, 2); g.Servers[0].Addr != d || g.Master.Epoch != 5 {
		t.Fatalf("无关组的有效结果丢失 %+v", g)
	}
	if m := tm.statsView.Load().masters; m[1] != a || m[2] != d || m[3] != e {
		t.Fatalf("监控视图丢失有效结果或覆盖了新观察 %v", m)
	}
	if err := report(alias, 5); err != nil {
		t.Fatal(err)
	}
	if g := getGroup(t, tm, 1); g.Servers[0].Addr != b || g.Master.Epoch != 5 {
		t.Fatalf("重新探测未识别别名 %+v", g)
	}
}

func TestMasterAliasProbeStopsWithMonitor(t *testing.T) {
	tm := openRouteTestTopom(t)
	source := redis.NewSentinel("prod", "")
	tm.mu.Lock()
	tm.ha.monitor = source
	tm.mu.Unlock()
	started, release := make(chan struct{}, 1), make(chan struct{})
	defer close(release)
	makeNode := func(block bool) string {
		return redistest.NewServer(t, func(a []string) *redistest.Resp {
			if strings.EqualFold(a[0], "INFO") {
				if block {
					started <- struct{}{}
					<-release
				}
				return redistest.Bulk("run_id:replica\r\n")
			}
			return redistest.OK()
		}).Addr()
	}
	primary, replica, alias := redistest.NewServer(t, nil).Addr(), makeNode(false), makeNode(true)
	contextCreateGroup(t, tm, statsTestGroup(1, primary, replica))
	done := make(chan error, 1)
	go func() {
		done <- tm.switchMasterEpochs(map[int]string{1: alias}, map[int]int64{1: 1}, source)
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("未收到别名探测")
	}
	tm.mu.Lock()
	tm.rewatchSentinels(nil)
	tm.mu.Unlock()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("旧监控取消后探测未退出")
	}
	if g := getGroup(t, tm, 1); g.Servers[0].Addr != primary || g.Master.Source != "" ||
		len(tm.statsView.Load().masters) != 0 {
		t.Fatalf("旧监控更新了主库 %+v", g)
	}
}
