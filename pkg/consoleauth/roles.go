// Package consoleauth 定义 Console、Core 和内部服务共同使用的管理权限。
package consoleauth

import (
	"net/http"
	"path"
	"regexp"
	"strings"
)

const (
	Reader   = "reader"
	Operator = "operator"
	DBA      = "dba"
	Auditor  = "auditor"
	Admin    = "admin"

	// 服务身份参与密钥派生与签名验证，不随可执行文件改名。
	CLI   = "codis-admin"
	HA    = "codis-ha"
	Proxy = "codis-proxy"
)

func IsRole(role string) bool {
	switch role {
	case Reader, Operator, DBA, Auditor, Admin:
		return true
	}
	return false
}
func IsService(role string) bool { return role == CLI || role == HA || role == Proxy }

var clusterPath = regexp.MustCompile(`^/clusters/([a-zA-Z0-9_][a-zA-Z0-9_.-]*)/`)

// SplitClusterPath 只解析显式前缀。签名仍绑定完整的原始 RequestURI。
func SplitClusterPath(p string) (string, string) {
	if m := clusterPath.FindStringSubmatch(p); m != nil {
		return m[1], p[len(m[0])-1:]
	}
	return "", p
}

// 新增路由时在此显式划分权限。拒绝前后端可能以不同方式解释的路径。
func Allowed(role string, r *http.Request) bool {
	u := r.URL
	p := strings.TrimSuffix(u.Path, "/")
	if p == "" || path.Clean(p) != p || strings.Contains(u.Path, "//") || strings.ContainsAny(u.Path, "\\\r\n\x00") || strings.Contains(strings.ToLower(u.EscapedPath()), "%2f") {
		return false
	}
	_, p = SplitClusterPath(p)
	read := r.Method == http.MethodGet || r.Method == http.MethodHead
	put := r.Method == http.MethodPut
	if !read && !put && r.Method != http.MethodPost {
		return false
	}
	if !IsRole(role) && !IsService(role) {
		return false
	}
	if strings.HasPrefix(p, "/api/v1/operations/") || strings.HasPrefix(p, "/api/topom/leadership/") {
		if strings.HasPrefix(p, "/api/topom/leadership/step-down/") {
			return put && (role == Admin || role == CLI)
		}
		return read && (IsRole(role) || role == CLI || role == Proxy)
	}
	if p == "/api/topom/model" {
		return read
	}
	if !IsService(role) || role == CLI {
		switch p {
		case "/topom", "/topom/model", "/topom/stats", "/topom/slots":
			return read
		}
	}
	op, ok := strings.CutPrefix(p, "/api/topom/")
	if !ok {
		return false
	}
	if strings.HasPrefix(op, "proxy/stopped/") {
		return role == Proxy && put
	}
	if role == Proxy {
		return put && (strings.HasPrefix(op, "hot-key-cache/invalidate/") || strings.HasPrefix(op, "proxy/online/"))
	}
	if role == HA {
		return read && strings.HasPrefix(op, "health/") || put && strings.HasPrefix(op, "group/promote/")
	}
	if role == CLI {
		return true
	}
	if strings.HasPrefix(op, "hot-key-cache/") {
		return false
	}
	if role == Admin {
		return true
	}
	family, _, _ := strings.Cut(op, "/")
	if read {
		switch family {
		case "stats", "model", "topology", "slots", "health", "xping":
			return true
		case "audit":
			return role == Auditor
		}
		if role == Auditor {
			return false
		}
		switch family {
		case "monitor", "diagnostics", "alerts":
			return true
		case "auth-guard", "policies", "proxy", "parameters", "tasks":
			return role == Operator || role == DBA
		case "group", "sentinels", "data-migration", "pitr", "rdb-analysis":
			return role == DBA
		}
		return false
	}
	if role == Operator {
		if r.Method == http.MethodPost {
			return strings.HasPrefix(op, "access-preview/")
		}
		switch family {
		case "alerts", "auth-guard", "policies", "diagnostics":
			return true
		}
		return strings.HasPrefix(op, "proxy/qps-limit/") || strings.HasPrefix(op, "proxy/cache-rules/")
	}
	if role == DBA {
		switch family {
		case "group", "slots", "sentinels", "data-migration", "pitr", "rdb-analysis":
			return true
		}
		if family == "proxy" {
			return strings.HasPrefix(op, "proxy/create/") || strings.HasPrefix(op, "proxy/online/") || strings.HasPrefix(op, "proxy/reinit/") || strings.HasPrefix(op, "proxy/remove/")
		}
	}
	return false
}
