package proxy

import (
	"runtime/debug"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/utils/unsafe2"
)

func TestProxyRuntimeMemory(t *testing.T) {
	prev := debug.SetMemoryLimit(-1)
	defer debug.SetMemoryLimit(prev)
	defer unsafe2.SetMaxOffheapBytes(unsafe2.MaxOffheapBytes())
	cfg := newProxyConfig()
	cfg.ProxyMemoryMode = "runtime"
	cfg.ProxyMemoryLimit = 192 << 20
	cfg.ProxyHeapPlaceholder = 256 << 20
	cfg.ProxyMaxOffheapBytes = 1 << 30
	p, e := New(cfg)
	if e != nil {
		t.Fatal(e)
	}
	defer p.Close()
	if len(p.ignore) != 0 || p.Config().ProxyHeapPlaceholder != 0 || p.Config().ProxyMaxOffheapBytes != 0 || unsafe2.MaxOffheapBytes() != 0 || debug.SetMemoryLimit(-1) != 192<<20 {
		t.Fatal("没有启用 Go 内存策略")
	}
	if cfg.ProxyMaxOffheapBytes == 0 || cfg.ProxyHeapPlaceholder == 0 {
		t.Fatal("修改了外部配置")
	}
}

func TestProxyBudgetConfig(t *testing.T) {
	cfg := NewDefaultConfig()
	if cfg.ProxyMemoryMode != "legacy" || cfg.ProxyMaxOffheapBytes != 1<<30 || cfg.ProxyHeapPlaceholder != 256<<20 || cfg.SessionPipelineBytes != 16<<20 || cfg.ProxyPipelineBytes != 1<<30 || cfg.ACLBackendIdleTimeout.Duration() != 5*time.Minute {
		t.Fatal("unexpected defaults")
	}
	for _, bad := range []func(*Config){
		func(c *Config) { c.ProxyMemoryMode = "wrong" },
		func(c *Config) { c.SessionPipelineBytes = -1 },
		func(c *Config) { c.ProxyPipelineBytes = -1 },
		func(c *Config) { c.ACLBackendIdleTimeout = -1 },
		func(c *Config) { c.ACLBackendMaxConnections = -1 },
		func(c *Config) { c.ACLBackendMaxPerNode = -1 },
		func(c *Config) { c.ACLBackendMaxPerUser = -1 },
	} {
		c := *cfg
		bad(&c)
		if err := c.Validate(); err == nil {
			t.Fatal("接受了无效配置")
		}
	}
	cfg.SessionPipelineBytes, cfg.ProxyPipelineBytes, cfg.ACLBackendIdleTimeout = 0, 0, 0
	if e := cfg.Validate(); e != nil {
		t.Fatal(e)
	}
}
