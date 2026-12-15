package cases

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/realli07kkk/kibikv/tools/kibikv-bench/internal/cluster"
	"github.com/realli07kkk/kibikv/tools/kibikv-bench/internal/engine"
	"github.com/realli07kkk/kibikv/tools/kibikv-bench/internal/evidence"
)

func scenarioRun(ctx context.Context, c *evidence.Case, phase string, cfg engine.Config) (*engine.BenchmarkResult, bool) {
	res, err := engine.RunBenchmark(ctx, cfg)
	if err != nil {
		c.Fail(phase + ": " + err.Error())
		return nil, false
	}
	c.Set(phase, res)
	if res.Aborted != "" {
		c.Fail(phase + " aborted: " + res.Aborted)
		return res, false
	}
	if res.ValidSamples < cfg.Samples {
		c.Blocked("insufficient valid samples in " + phase)
		return res, false
	}
	return res, true
}

func stable(status string) bool { return status == "ready" || status == "not_configured" }

// QPS API 没有条件写。只允许从明确的关闭状态出发，回读发现后来版本时不覆盖。
func restoreQPS(c *evidence.Case, ctrl *cluster.Control, base int64, limit int) {
	v, err := ctrl.GetQPSLimit()
	if err == nil && v.Revision == base && v.Limit == 0 {
		return
	}
	if err != nil || v.Revision != base+1 || v.Limit != limit {
		c.Fail(fmt.Sprintf("cannot confirm benchmark QPS revision, inspect before restoring (revision=%d, error=%v)", v.Revision, err))
		return
	}
	restored, err := ctrl.PutQPSLimit(0)
	if err != nil || restored.Limit != 0 || restored.Revision != v.Revision+1 || restored.SyncStatus != "ready" {
		c.Fail(fmt.Sprintf("QPS restore unconfirmed: revision=%d, error=%v", restored.Revision, err))
		return
	}
	c.Set("restored_view", restored)
}

func restoreACL(c *evidence.Case, ctrl *cluster.Control, base int64, user string) {
	v, err := ctrl.GetACL()
	if err == nil && !v.BackendPending && v.Revision == base && !v.Enabled && len(v.Users) == 0 {
		return
	}
	if err != nil || v.Revision != base+1 || len(v.Users) != 1 || v.Users[0].Name != user || len(v.Roles) > 0 {
		c.Fail(fmt.Sprintf("cannot confirm benchmark ACL revision, inspect before restoring (revision=%d, error=%v)", v.Revision, err))
		return
	}
	restored, err := ctrl.PutACL(map[string]any{"expected_revision": v.Revision, "enabled": false, "users": []any{}})
	if err != nil || restored.Enabled || restored.Revision != v.Revision+1 || restored.SyncStatus != "ready" || restored.BackendPending {
		c.Fail(fmt.Sprintf("ACL restore unconfirmed: revision=%d, error=%v", restored.Revision, err))
		return
	}
	c.Set("restored_view", restored)
}

// 原配置只保留在内存；启用过程失败时同样尝试复原并报告恢复错误。
func switchProxy(b *Context, c *evidence.Case, name string, values map[string]any) (func(), error) {
	ctrl := b.Control
	if err := ctrl.CheckLocalProxy(0); err != nil {
		return nil, err
	}
	path := b.Cluster.Proxies[0].Conf
	original, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	restore := func() {
		if err := os.WriteFile(path, original, 0600); err != nil {
			c.Fail("restore proxy config: " + err.Error())
			return
		}
		if _, err := ctrl.RestartProxy(0, "restore-"+name, time.Minute); err != nil {
			c.Fail("restore proxy: " + err.Error())
			return
		}
		c.Step("original proxy config restored and proxy restarted", nil)
	}
	if err := cluster.RewriteTOML(path, values); err != nil {
		return nil, err
	}
	pid, err := ctrl.RestartProxy(0, "enable-"+name, time.Minute)
	if err != nil {
		restore()
		return nil, err
	}
	c.Step("proxy restarted with "+name, map[string]any{"pid": pid})
	return restore, nil
}
