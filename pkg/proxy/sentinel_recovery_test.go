package proxy

import (
	"testing"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/utils/redis"
)

func TestSentinelRetiredMonitorCannotOverwriteRoutes(t *testing.T) {
	p := newBareProxy(t)
	p.router = NewRouter(newProxyConfig())
	defer p.Close()
	old, current := redis.NewSentinel("prod", ""), redis.NewSentinel("prod", "")
	old.Cancel()
	p.ha.monitor = current
	primary := hotKeySwitchBackend(t, "new", "a")
	if err := p.FillSlot(&models.Slot{Id: 1, BackendAddr: primary.Addr(), BackendAddrGroupId: 1}); err != nil {
		t.Fatal(err)
	}
	if err := p.switchObservedMasters(map[int]string{1: primary.Addr()}, current); err != nil {
		t.Fatal(err)
	}
	if err := p.switchObservedMasters(map[int]string{1: "127.0.0.1:1"}, old); err != nil {
		t.Fatal(err)
	}
	_, masters := p.GetSentinels()
	if masters[1] != primary.Addr() || p.router.GetSlot(1).BackendAddr != primary.Addr() || p.HasSwitched() {
		t.Fatalf("旧监控覆盖了新主 %v, %v", masters, p.router.GetSlot(1))
	}
}

func TestSentinelSwitchPausesUnverifiedReplicaReads(t *testing.T) {
	primary := hotKeySwitchBackend(t, "old", "a")
	replica := hotKeySwitchBackend(t, "stale", "b")
	newPrimary := hotKeySwitchBackend(t, "new", "c")
	cfg := newProxyConfig()
	cfg.BackendPrimaryOnly = false
	router := NewRouter(cfg)
	defer router.Close()
	s := &Session{config: cfg}
	slot := &models.Slot{BackendAddrGroupId: 1, BackendAddr: primary.Addr(),
		ReplicaGroups: [][]string{{replica.Addr()}}, DispatchEpoch: 1, DispatchSeq: 1}
	fillStreamSlot(t, router, "key", slot)
	check := func(want string) {
		t.Helper()
		waitBackendConn(t, router, replica.Addr(), true)
		if got := streamCall(t, s, router, "GET", "key"); string(got.Value) != want {
			t.Fatalf("GET = %q, want %q", got.Value, want)
		}
	}
	check("stale")
	if err := router.SwitchMasters(map[int]string{1: newPrimary.Addr()}); err != nil {
		t.Fatal(err)
	}
	check("new")
	// 原下发版本的重放不解除保护，新的拓扑确认后才能恢复副本读。
	fillStreamSlot(t, router, "key", slot)
	check("new")
	slot.BackendAddr = newPrimary.Addr()
	slot.DispatchSeq++
	fillStreamSlot(t, router, "key", slot)
	check("stale")
}
