// Package testvalkey 统一选择集成测试使用的 Valkey 服务端。
package testvalkey

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/internal/compat"
)

// Server 仅使用显式指定的 KibiKV Server 或仓库构建产物，不搜索 PATH。
// defaultPath 为空时，保留仅通过环境变量开启的集成测试。
func Server(t testing.TB, defaultPath string) string {
	t.Helper()
	path := compat.Env("KIBIKV_TEST_KIBIKV_SERVER", "CODIS_TEST_CODIS_SERVER")
	if path == "" {
		if defaultPath == "" {
			t.Skip("设置 KIBIKV_TEST_KIBIKV_SERVER 为本地 kibikv-server 绝对路径以运行集成测试")
		}
		path = compat.Binary(defaultPath, "server")
		if _, err := os.Lstat(path); os.IsNotExist(err) {
			t.Skip("请运行 make kibikv-server 以启用 Valkey 集成测试")
		}
	}
	bin, err := resolveServer(path)
	if err != nil {
		t.Fatalf("验证测试服务端 %q 失败: %v", path, err)
	}
	return bin
}

func resolveServer(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	bin, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	switch filepath.Base(bin) {
	case "kibikv-server", "codis-server", "valkey-server":
	default:
		return "", fmt.Errorf("预期 kibikv-server、codis-server 或 valkey-server，实际为 %s", bin)
	}
	// 旧工作区可能遗留同名的其他引擎，启动服务前先核对构建版本。
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "--version").Output()
	if err != nil {
		return "", err
	}
	fields := strings.Fields(string(out))
	if len(fields) < 3 || fields[0] != "Valkey" || fields[1] != "server" || fields[2] != "v=9.2.2" {
		return "", fmt.Errorf("需要 Valkey 9.2.2，请用当前源码重新构建 kibikv-server")
	}
	return bin, nil
}
