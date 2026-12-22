package topom

import (
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/pkg/consoleauth"
)

type recordedRoutes []topomAPIRoute

func (r *recordedRoutes) Get(pattern string, _ http.HandlerFunc) {
	*r = append(*r, topomAPIRoute{http.MethodGet, pattern})
}

func (r *recordedRoutes) Put(pattern string, _ http.HandlerFunc) {
	*r = append(*r, topomAPIRoute{http.MethodPut, pattern})
}

func (r *recordedRoutes) Post(pattern string, _ http.HandlerFunc) {
	*r = append(*r, topomAPIRoute{http.MethodPost, pattern})
}

// 期望值独立于按路径前缀匹配的 Allowed，避免新增接口无意继承整个目录的权限。
func TestConsoleRoutePermissions(t *testing.T) {
	data, err := os.ReadFile("testdata/console_routes.txt")
	if err != nil {
		t.Fatal(err)
	}
	want := make(map[topomAPIRoute][]string)
	for line := range strings.Lines(string(data)) {
		fields := strings.Fields(line)
		if len(fields) == 0 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		if len(fields) < 3 {
			t.Fatalf("缺少权限 %q", line)
		}
		key := topomAPIRoute{fields[0], fields[1]}
		if want[key] != nil {
			t.Fatalf("重复路由 %v", key)
		}
		want[key] = fields[2:]
	}

	var registered recordedRoutes
	new(apiServer).registerConsoleRoutes(&registered)
	for _, route := range registered {
		roles, ok := want[route]
		if !ok {
			t.Errorf("未经权限核对或重复注册的路由 %v", route)
			continue
		}
		delete(want, route)
		parts := strings.Split(route.path, "/")
		for i, part := range parts {
			if strings.HasPrefix(part, "{") {
				parts[i] = "sample"
			}
		}
		path := strings.Join(parts, "/")
		methods := []string{route.method}
		if route.method == http.MethodGet {
			methods = append(methods, http.MethodHead)
		}
		for _, method := range methods {
			for _, suffix := range []string{"", "/"} {
				if got := consoleRouteRoles(t, method, path+suffix); !slices.Equal(roles, got) {
					t.Errorf("%s %s%s 允许 %v，期望 %v", method, route.path, suffix, got, roles)
				}
			}
		}
	}
	for route := range want {
		t.Errorf("权限清单中的路由未注册 %v", route)
	}
	t.Logf("已逐项核对 %d 条 Dashboard 管理路由", len(registered))
}

func consoleRouteRoles(t *testing.T, method, path string) []string {
	t.Helper()
	now := time.Now()
	v := consoleauth.Verifier{Root: consoleauth.NewKey(), Product: "orders"}
	var accepted []string
	for _, role := range []string{
		consoleauth.Reader, consoleauth.Operator, consoleauth.DBA, consoleauth.Auditor, consoleauth.Admin,
		consoleauth.CLI, consoleauth.HA, consoleauth.Proxy, "unknown",
	} {
		req := httptest.NewRequest(method, path, nil)
		id := consoleauth.Identity{Role: role, User: "user", Product: v.Product}
		if consoleauth.IsService(role) {
			id.User, id.Product = role, ""
		}
		err := v.Root.Derive(role).Sign(req, id, now)
		if consoleauth.Allowed(role, req) != (err == nil) {
			t.Fatalf("%s %s %s 签名与权限判断不一致 %v", role, method, path, err)
		}
		if err == nil {
			if actual, ok := v.Verify(req, now); !ok || actual != id {
				t.Fatalf("%s %s %s 未通过 Dashboard 身份复核", role, method, path)
			}
			accepted = append(accepted, role)
		}
	}
	return accepted
}
