// Package testetcd 统一选择集成测试的独立 etcd 进程。
package testetcd

import (
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/realli07kkk/kibikv/internal/compat"
)

// Server 仅在未请求集成测试时跳过。显式指定的程序缺失或不可执行时必须报错。
func Server(t testing.TB) string {
	t.Helper()
	path := compat.Env("KIBIKV_ETCD_SERVER_BINARY", "CODIS_ETCD_SERVER_BINARY")
	if path == "" {
		t.Skip("KIBIKV_ETCD_SERVER_BINARY is not set; skipping etcd integration test")
	}
	bin, err := resolveServer(path)
	if err != nil {
		t.Fatalf("KIBIKV_ETCD_SERVER_BINARY = %q is not an executable file: %v", path, err)
	}
	return bin
}

func resolveServer(path string) (string, error) {
	// 先固定绝对路径，防止输入有误时误用 PATH 里的同名程序。
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return exec.LookPath(abs)
}
