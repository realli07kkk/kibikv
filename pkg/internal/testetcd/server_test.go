package testetcd

import (
	"os"
	"path/filepath"
	"testing"
)

func TestServerSelection(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	first := filepath.Join(dir, "legacy")
	second := filepath.Join(dir, "current")
	for _, path := range []string{first, second} {
		if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("CODIS_ETCD_SERVER_BINARY", first)
	t.Setenv("KIBIKV_ETCD_SERVER_BINARY", "")
	if got := Server(t); got != first {
		t.Fatalf("旧变量失效 %q", got)
	}
	t.Setenv("KIBIKV_ETCD_SERVER_BINARY", second)
	if got := Server(t); got != second {
		t.Fatalf("新变量未优先 %q", got)
	}
	if err := os.Chmod(second, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	for _, path := range []string{"missing", dir, second, filepath.Join("gone", "legacy")} {
		if _, err := resolveServer(path); err == nil {
			t.Fatalf("错误路径被接受 %q", path)
		}
	}
}
