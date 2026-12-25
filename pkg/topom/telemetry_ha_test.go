package topom

import (
	"errors"
	"io"
	"net"
	"syscall"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/internal/oteltest"
	"github.com/realli07kkk/kibikv/pkg/monitor"
	"github.com/realli07kkk/kibikv/pkg/proxy"
)

func otelSentinelCluster(t *testing.T) (*oteltest.Receiver, *Topom, *proxy.Proxy, []*migrationRedis, []*migrationRedis) {
	t.Helper()
	if testing.Short() {
		t.Skip("需要临时 Server 和 Sentinel")
	}
	recv := oteltest.Start(t)
	s, nodes := failoverFixture(t, 1)
	cfg := proxy.NewDefaultConfig()
	cfg.ProductAuth, cfg.ProductName = "", s.config.ProductName
	cfg.AdminAddr, cfg.ProxyAddr = "127.0.0.1:0", "127.0.0.1:0"
	cfg.ProxyHeapPlaceholder, cfg.ProxyMaxOffheapBytes = 0, 0
	p, err := proxy.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	if err = s.CreateProxy(p.Model().AdminAddr); err != nil {
		t.Fatal(err)
	}
	return recv, s, p, nodes, startElectionMembers(t, s)
}

func TestOTelSentinelElectionAndRoutes(t *testing.T) {
	recv, s, p, nodes, _ := otelSentinelCluster(t)
	preview := waitPlan(t, s, failoverRequest{Group: 1, Action: "check"})
	job, err := s.plannedFailover(t.Context(), failoverRequest{Group: 1, Action: "start", Ticket: preview.Ticket, Confirm: "FAILOVER"}, "dba")
	if err != nil || job.Status != "accepted" {
		t.Fatal(err, job)
	}
	result := waitPlan(t, s, failoverRequest{Group: 1, Action: "verify", ID: job.ID})
	if result.Status != "switched" || result.Target != nodes[1].addr {
		t.Fatal(result)
	}
	checkOTelSwitch(t, s, p, recv, "planned")
}

func TestOTelSentinelAutomaticSwitch(t *testing.T) {
	recv, s, p, nodes, members := otelSentinelCluster(t)
	// 等到三台 Sentinel 已互相发现，且 Core 已确认主库和副本的角色。
	waitPlan(t, s, failoverRequest{Group: 1, Action: "check"})
	for _, member := range members {
		member.do("SENTINEL", "SET", s.sentinelName(1), "down-after-milliseconds", 2000)
	}
	if v := dialCompatibility(t, p).do("GET", "switch-key"); string(v.Value) != "before" {
		t.Fatal(v)
	}
	// 仅操作由测试创建、已核实 PID 的临时回环实例。等端口拒绝连接，再核对新主。
	if _, err := nodes[0].c.Do("SHUTDOWN", "NOSAVE", "NOW"); err != nil && !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
	waitMigrationCheck(t, func() bool {
		c, err := net.DialTimeout("tcp", nodes[0].addr, 150*time.Millisecond)
		if c != nil {
			c.Close()
		}
		return errors.Is(err, syscall.ECONNREFUSED)
	})
	for until := time.Now().Add(35 * time.Second); time.Now().Before(until); time.Sleep(100 * time.Millisecond) {
		snap := s.topo.Load()
		if snap == nil {
			continue
		}
		g := snap.group[1]
		if g != nil && g.Election == nil && !g.MasterPending && len(g.Servers) > 0 && g.Servers[0].Addr == nodes[1].addr {
			checkOTelSwitch(t, s, p, recv, "sentinel")
			if recv.HistogramCount("kibikv_ha_failure_detection_duration_seconds") == 0 {
				t.Fatal("missing Sentinel failure detection")
			}
			return
		}
	}
	t.Fatal("automatic switch did not finish")
}

func checkOTelSwitch(t *testing.T, s *Topom, p *proxy.Proxy, recv *oteltest.Receiver, source string) {
	t.Helper()
	c := dialCompatibility(t, p)
	if v := c.do("GET", "switch-key"); string(v.Value) != "before" {
		t.Fatal(v)
	}
	p.Close()
	s.Close()
	recv.Close()
	if recv.Sum("kibikv_ha_subscription_failures_total") != 0 {
		t.Fatal("unexpected Sentinel subscription failures")
	}
	for name, want := range map[string]string{"kibikv_ha_election_duration_seconds": "sentinel", "kibikv_ha_route_convergence_duration_seconds": source} {
		var count, extra uint64
		for _, pt := range recv.Metrics[name].GetHistogram().GetDataPoints() {
			var matched, success bool
			for _, a := range pt.Attributes {
				switch a.Key {
				case "source":
					matched = a.Value.GetStringValue() == want
				case "success":
					success = a.Value.GetBoolValue()
				}
			}
			if matched && success {
				count += pt.Count
			} else if success {
				extra += pt.Count
			}
		}
		// 地址不变时，首次同步 Sentinel 配置版本不能额外增加一次路由收敛计数。
		if count != 1 || extra != 0 {
			t.Errorf("%s source %s, successful samples=%d, other sources=%d", name, want, count, extra)
		}
	}
}

func TestOTelMonitorSemantics(t *testing.T) {
	recv := oteltest.Start(t)
	s := openTopom(t)
	defer s.Close()
	s.captureHistory(time.Now())
	f := monitor.NewFrame(time.Now().Unix())
	for k := range engineRates {
		f.Set("server/test", k, 42)
	}
	for _, k := range []string{"expired_total", "audit_dropped_total", "ha_switches", "reconnects", "reconnect_attempts", "evicted_total", "window_errors", "repl_compressed_bytes", "migration_failures", "p99_us", "avg_us", "memory_percent", "cache_hit_percent", "qps", "aof_current_size", "recovery_seconds"} {
		f.Set("cluster/total", k, 5)
	}
	s.history.export.Store(&exportFrame{f, time.Minute})
	s.Close()
	recv.Close()
	for k := range engineRates {
		if recv.Sum("kibikv_monitor_"+k) != 42 {
			t.Error("counter", k)
		}
	}
	for _, k := range []string{"expired_total", "audit_dropped_total", "ha_switches", "reconnect_attempts", "reconnects", "evicted_total"} {
		m := recv.Metrics["kibikv_monitor_"+k]
		if !m.GetSum().GetIsMonotonic() || recv.Sum(m.Name) != 5 {
			t.Error(k)
		}
	}
	for k, unit := range map[string]string{"window_errors": "1", "repl_compressed_bytes": "By", "migration_failures": "1", "p99_us": "us", "avg_us": "us", "memory_percent": "%", "cache_hit_percent": "%", "qps": "1/s", "aof_current_size": "By", "recovery_seconds": "s"} {
		m := recv.Metrics["kibikv_monitor_"+k]
		if m.GetUnit() != unit || m.GetGauge() == nil {
			t.Error(k, m)
		}
	}
	if recv.HistogramCount("kibikv_monitor_collect_duration_seconds") != 1 {
		t.Error("missing capture")
	}
}
