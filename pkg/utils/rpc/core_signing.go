package rpc

import (
	"crypto/tls"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/realli07kkk/kibikv/internal/compat"
	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/coreclient"
	"github.com/realli07kkk/kibikv/pkg/utils/tlsconfig"
)

type serviceIdentity struct {
	pools     sync.Map
	native    bool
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
	return configureCoreClient(role, false)
}

// ConfigureNativeCoreClient 只用于显式的集群选择。原单地址路径继续发送旧版签名。
func ConfigureNativeCoreClient(role string) error {
	return configureCoreClient(role, true)
}
func configureCoreClient(role string, native bool) error {
	if !consoleauth.IsService(role) {
		return fmt.Errorf("invalid core service")
	}
	file := compat.CoreEnv("KEY_FILE")
	cfg, e := tlsconfig.CoreClient()
	if e != nil {
		return e
	}
	if native && file == "" {
		return fmt.Errorf("managed Core requires a scoped signing key")
	}
	if file == "" && cfg == nil {
		coreSigner.Store(nil)
		return nil
	}
	s := &serviceIdentity{role: role, native: native, secure: cfg != nil}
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
	return coreRequestFor(c, r, r.URL.Host)
}

func coreRequestFor(c *http.Client, r *http.Request, endpoints string) (*http.Client, error) {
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
	cluster, p := consoleauth.SplitClusterPath(p)
	s := coreSigner.Load()
	if strings.Contains(endpoints, ",") && (cluster == "" || s == nil || s.key == (consoleauth.Key{})) {
		return nil, fmt.Errorf("multiple Core endpoints require a scoped identity")
	}
	if s == nil || !strings.HasPrefix(p, "/api/v1/operations/") && p != "/topom" && !strings.HasPrefix(p, "/api/topom/") && !strings.HasPrefix(p, "/topom/") {
		return c, nil
	}
	if s.secure {
		r.URL.Scheme = "https"
	}
	if cluster != "" && s.key != (consoleauth.Key{}) && (s.native || strings.Contains(endpoints, ",")) {
		key := endpoints
		if prev, ok := s.pools.Load(key); ok {
			return prev.(*http.Client), nil
		}
		tr, err := coreclient.New(s.transport.Transport, key, func(req *http.Request) error {
			return s.key.Sign(req, consoleauth.Identity{User: s.role, Role: s.role}, time.Now())
		})
		if err != nil {
			return nil, err
		}
		httpClient := *s.transport
		httpClient.Transport = tr
		value, _ := s.pools.LoadOrStore(key, &httpClient)
		return value.(*http.Client), nil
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
