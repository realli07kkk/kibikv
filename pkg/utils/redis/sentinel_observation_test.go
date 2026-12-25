package redis

import (
	"maps"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis/redistest"
)

func masterReport(name, epoch, port string) *redistest.Resp {
	return sentinelStringMap("name", name, "ip", "127.0.0.1", "port", port, "config-epoch", epoch)
}

func sentinelReporter(t *testing.T, rows ...*redistest.Resp) string {
	t.Helper()
	return newRedisClientTestServer(t, func(args []string) *redistest.Resp {
		return redistest.Array(rows...)
	}).Addr()
}

func TestSentinelMasterObservations(t *testing.T) {
	old := sentinelReporter(t, masterReport("prod-1", "7", "6379"))
	next := sentinelReporter(t, masterReport("prod-1", "8", "6380"))
	conflict := sentinelReporter(t, masterReport("prod-1", "8", "6379"))
	latest := sentinelReporter(t, masterReport("prod-1", "9", "6381"))
	other := sentinelReporter(t, masterReport("prod-2", "0", "6382"))
	s := NewSentinel("prod", "")
	defer s.Cancel()
	check := func(want map[int]string, servers ...string) {
		t.Helper()
		got, err := s.Masters(servers, time.Second)
		if err != nil || !maps.Equal(got, want) {
			t.Errorf("masters = %v, err = %v, want %v", got, err, want)
		}
	}
	// 最高 Sentinel 配置版本下出现地址冲突时保留现有路由，其他组仍可切换。
	check(map[int]string{2: "127.0.0.1:6382"}, next, conflict, other)
	check(map[int]string{1: "127.0.0.1:6380"}, old, next)
	check(map[int]string{2: "127.0.0.1:6382"}, old, other)
	check(map[int]string{2: "127.0.0.1:6382"}, conflict, other)
	check(map[int]string{1: "127.0.0.1:6380"}, next)
	// 少数响应中的较高配置版本不能改变之后的判断。
	broken := newRedisClientTestServer(t, func(args []string) *redistest.Resp {
		return redistest.Error("ERR unavailable")
	})
	if got, err := s.Masters([]string{latest, broken.Addr()}, time.Second); err == nil || got != nil {
		t.Fatalf("未达到多数却采纳了主地址 %v, %v", got, err)
	}
	check(map[int]string{1: "127.0.0.1:6380"}, next)
	check(map[int]string{1: "127.0.0.1:6381"}, next, conflict, latest)
	// 新的监控生命周期允许重新建立基线。
	fresh := NewSentinel("prod", "")
	defer fresh.Cancel()
	if got, err := fresh.Masters([]string{old}, time.Second); err != nil || got[1] != "127.0.0.1:6379" {
		t.Fatalf("新的监控继承了旧状态 %v, %v", got, err)
	}
}

func TestSentinelIgnoresMalformedRoute(t *testing.T) {
	s := NewSentinel("prod", "")
	defer s.Cancel()
	server := sentinelReporter(t,
		masterReport("prod-0", "10", "6379"),
		masterReport("prod-+1", "10", "6379"),
		masterReport("prod-2", "-1", "6379"),
		masterReport("prod-3", "10", "0"),
		masterReport("prod-4", "10", "65536"),
		masterReport("prod-5", "10", "bad"),
		masterReport("prod-10000", "10", "6380"),
		masterReport("prod-6", "10", "6380"))
	got, err := s.Masters([]string{server}, time.Second)
	if err != nil || !maps.Equal(got, map[int]string{6: "127.0.0.1:6380"}) {
		t.Fatalf("不应发布无效组、代际或端口 %v, %v", got, err)
	}
}
