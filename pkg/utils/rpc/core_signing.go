package rpc

import (
	"crypto/tls"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/realli07kkk/kibikv/internal/compat"
	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/utils/tlsconfig"
)

type serviceIdentity struct {
	role      string
	key       consoleauth.Key
	transport *http.Client
	secure    bool
}

var coreSigner atomic.Pointer[serviceIdentity]
var proxyAdminClient atomic.Pointer[http.Client]

// 仅在 Core 和直连 Proxy 的 Admin 启动时初始化。所有管理请求共享同一信任域。
func ConfigureProxyAdminClient() error {
	cfg, err := tlsconfig.ProxyAdminClient()
	if err != nil {
		return err
	}
	var c *http.Client
	if cfg != nil {
		c = managementClient(cfg)
	}
	if old := proxyAdminClient.Swap(c); old != nil {
		old.CloseIdleConnections()
	}
	return nil
}

func managementClient(cfg *tls.Config) *http.Client {
	tr := client.Transport.(*http.Transport).Clone()
	tr.TLSClientConfig = cfg
	tr.TLSHandshakeTimeout = 5 * time.Second
	return &http.Client{Transport: tr, Timeout: client.Timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// 只由独立命令的入口初始化。Core 下发到 Proxy 的请求沿用原有 xauth。
func ConfigureCoreClient(role string) error {
	if !consoleauth.IsService(role) {
		return fmt.Errorf("invalid core service")
	}
	file := compat.CoreEnv("KEY_FILE")
	cfg, e := tlsconfig.CoreClient()
	if e != nil {
		return e
	}
	if file == "" && cfg == nil {
		coreSigner.Store(nil)
		return nil
	}
	s := &serviceIdentity{role: role, secure: cfg != nil}
	if file != "" {
		s.key, e = consoleauth.LoadKey(file)
		if e != nil {
			return e
		}
	}
	s.transport = managementClient(cfg)
	coreSigner.Store(s)
	return nil
}

// POST 由自定义地址的 metrics 上报使用，不携带 Core 身份或客户端证书。
func coreRequest(c *http.Client, r *http.Request) (*http.Client, error) {
	if r.Method == http.MethodPost {
		return c, nil
	}
	p := r.URL.Path
	if p == "/proxy" || strings.HasPrefix(p, "/proxy/") || strings.HasPrefix(p, "/api/proxy/") {
		if c != client {
			if tr, ok := c.Transport.(*http.Transport); ok && tr.TLSClientConfig != nil {
				r.URL.Scheme = "https"
			}
			return c, nil
		}
		if secure := proxyAdminClient.Load(); secure != nil {
			r.URL.Scheme = "https"
			return secure, nil
		}
		return c, nil
	}
	_, p = consoleauth.SplitClusterPath(p)
	s := coreSigner.Load()
	if s == nil || p != "/topom" && !strings.HasPrefix(p, "/api/topom/") && !strings.HasPrefix(p, "/topom/") {
		return c, nil
	}
	if s.secure {
		r.URL.Scheme = "https"
	}
	if s.key != (consoleauth.Key{}) {
		if err := s.key.Sign(r, consoleauth.Identity{User: s.role, Role: s.role}, time.Now()); err != nil {
			return nil, err
		}
	}
	return s.transport, nil
}

// Deprecated: use ConfigureCoreClient.
func ConfigureDashboardClient(role string) error { return ConfigureCoreClient(role) }
