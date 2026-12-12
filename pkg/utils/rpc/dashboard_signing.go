package rpc

import (
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/CodisLabs/codis/pkg/consoleauth"
)

type serviceIdentity struct {
	role string
	key  consoleauth.Key
}

var dashboardSigner atomic.Pointer[serviceIdentity]

// 只由独立命令的入口初始化。Dashboard 下发到 Proxy 的请求沿用原有 xauth。
func ConfigureDashboardSigning(role string) error {
	if !consoleauth.IsService(role) {
		return fmt.Errorf("invalid dashboard service")
	}
	file := os.Getenv("CODIS_DASHBOARD_KEY_FILE")
	if file == "" {
		return nil
	}
	key, e := consoleauth.LoadKey(file)
	if e != nil {
		return e
	}
	dashboardSigner.Store(&serviceIdentity{role: role, key: key})
	return nil
}
func signDashboardRequest(r *http.Request) error {
	s := dashboardSigner.Load()
	if s == nil || r.URL.Path != "/topom" && !strings.HasPrefix(r.URL.Path, "/api/topom/") && !strings.HasPrefix(r.URL.Path, "/topom/") {
		return nil
	}
	return s.key.Sign(r, consoleauth.Identity{User: s.role, Role: s.role}, time.Now())
}
