package rpc

import (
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

var dashboardSigner atomic.Pointer[serviceIdentity]

// 只由独立命令的入口初始化。Dashboard 下发到 Proxy 的请求沿用原有 xauth。
func ConfigureDashboardClient(role string) error {
	if !consoleauth.IsService(role) {
		return fmt.Errorf("invalid dashboard service")
	}
	file := compat.Env("KIBIKV_DASHBOARD_KEY_FILE", "CODIS_DASHBOARD_KEY_FILE")
	cfg, e := tlsconfig.DashboardClient()
	if e != nil {
		return e
	}
	if file == "" && cfg == nil {
		dashboardSigner.Store(nil)
		return nil
	}
	s := &serviceIdentity{role: role, secure: cfg != nil}
	if file != "" {
		s.key, e = consoleauth.LoadKey(file)
		if e != nil {
			return e
		}
	}
	tr := client.Transport.(*http.Transport).Clone()
	tr.TLSClientConfig = cfg
	tr.TLSHandshakeTimeout = 5 * time.Second
	s.transport = &http.Client{Transport: tr, Timeout: client.Timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	dashboardSigner.Store(s)
	return nil
}

// POST 由自定义地址的 metrics 上报使用，不携带 Dashboard 身份或客户端证书。
func dashboardRequest(c *http.Client, r *http.Request) (*http.Client, error) {
	s := dashboardSigner.Load()
	if s == nil || r.Method == http.MethodPost || r.URL.Path != "/topom" && !strings.HasPrefix(r.URL.Path, "/api/topom/") && !strings.HasPrefix(r.URL.Path, "/topom/") {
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
