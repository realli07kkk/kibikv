package compat

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEnvPriority(t *testing.T) {
	t.Setenv("CODIS_SAMPLE", "old")
	for _, s := range []struct{ new, want string }{{"", "old"}, {"new", "new"}} {
		t.Setenv("KIBIKV_SAMPLE", s.new)
		if got := Env("KIBIKV_SAMPLE", "CODIS_SAMPLE"); got != s.want {
			t.Fatal(got)
		}
	}
}

func TestBinarySelection(t *testing.T) {
	dir := t.TempDir()
	old, current, custom := filepath.Join(dir, "codis-shake"), filepath.Join(dir, "kibikv-shake"), filepath.Join(dir, "custom")
	check := func(p, want string) {
		t.Helper()
		if got := Binary(p, "shake"); got != want {
			t.Fatalf("%s resolved to %q, want %q", p, got, want)
		}
	}
	check(current, current)
	if e := os.WriteFile(old, nil, 0700); e != nil {
		t.Fatal(e)
	}
	check(current, old)
	check(custom, custom)
	if e := os.Symlink("absent", current); e != nil {
		t.Fatal(e)
	}
	check(current, current)
	check(old, old)
	if e := os.Remove(old); e != nil {
		t.Fatal(e)
	}
	check(old, current)
}

func TestCoreEnvPriority(t *testing.T) {
	t.Setenv("KIBIKV_CORE_KEY_FILE", "")
	t.Setenv("KIBIKV_DASHBOARD_KEY_FILE", "")
	for _, name := range []string{"CODIS_DASHBOARD_KEY_FILE", "KIBIKV_DASHBOARD_KEY_FILE", "KIBIKV_CORE_KEY_FILE"} {
		t.Setenv(name, name)
		if got := CoreEnv("KEY_FILE"); got != name {
			t.Fatalf("got %q want %q", got, name)
		}
	}
}
