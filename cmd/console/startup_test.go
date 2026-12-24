// Copyright 2016 CodisLabs. All Rights Reserved.
// Licensed under the MIT (MIT-LICENSE.txt) license.

package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/internal/testtls"
)

// kibikv-console builds its core loader inside main(), so the startup contract
// is verified by re-executing this test binary as a real kibikv-console process.
const (
	consoleStartupHelperEnv = "KIBIKV_CONSOLE_STARTUP_HELPER"
	consoleStartupArgsEnv   = "KIBIKV_CONSOLE_STARTUP_ARGS"
	consoleStartupHelperRun = "^TestKibiKVConsoleStartupHelperProcess$"
)

// TestKibiKVConsoleStartupHelperProcess is not a normal test: when the helper
// environment variable is set it rewrites os.Args and runs the real main().
func TestKibiKVConsoleStartupHelperProcess(t *testing.T) {
	if os.Getenv(consoleStartupHelperEnv) != "1" {
		t.Skip("kibikv-console startup helper process")
	}
	os.Args = append([]string{"kibikv-console"}, strings.Split(os.Getenv(consoleStartupArgsEnv), "\n")...)
	main()
}

// runKibiKVConsole starts the helper process and returns its combined output and the
// error from Wait, which is non-nil for a non-zero exit status.
func runKibiKVConsole(t *testing.T, argv ...string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run="+consoleStartupHelperRun, "-test.count=1")
	cmd.Env = append(os.Environ(),
		consoleStartupHelperEnv+"=1",
		consoleStartupArgsEnv+"="+strings.Join(argv, "\n"),
	)
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("kibikv-console %v did not finish: %v\n%s", argv, ctx.Err(), out)
	}
	return string(out), err
}

// consoleStartupAssets returns an assets directory holding the index.html that main
// requires before it builds the core loader.
func consoleStartupAssets(t *testing.T) string {
	t.Helper()
	assets := t.TempDir()
	if err := os.WriteFile(filepath.Join(assets, "index.html"), []byte("<html></html>"), 0644); err != nil {
		t.Fatal(err)
	}
	return assets
}

// TestKibiKVConsoleExitsNonZeroWhenTheDynamicSourceIsInvalid pins that the dynamic
// etcd source is validated before serving: an invalid address or connection
// file exits non-zero with the reason, before any connection is attempted.
func TestKibiKVConsoleExitsNonZeroWhenTheDynamicSourceIsInvalid(t *testing.T) {
	assets := consoleStartupAssets(t)

	secretFile := filepath.Join(t.TempDir(), "etcd.toml")
	secretConfig := "endpoints = [\"127.0.0.1:2379\"]\nusername = \"console\"\npassword = \"console-super-secret\"\n"
	if err := os.WriteFile(secretFile, []byte(secretConfig), 0600); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name  string
		argv  []string
		want  string
		leaks []string
	}{
		{
			name: "etcd endpoints without scheme",
			argv: []string{"--etcd=127.0.0.1:2379"},
			want: "invalid endpoints",
		},
		{
			name: "missing etcd config file",
			argv: []string{"--etcd-config=" + filepath.Join(t.TempDir(), "missing.toml")},
			want: "invalid etcd config file",
		},
		{
			name:  "etcd config file is never echoed",
			argv:  []string{"--etcd-config=" + secretFile},
			want:  "invalid endpoints",
			leaks: []string{"console-super-secret"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			argv := append([]string{
				"--assets-dir=" + assets,
				"--listen=127.0.0.1:0",
				"--log-level=ERROR",
			}, tt.argv...)
			out, err := runKibiKVConsole(t, argv...)
			if err == nil {
				t.Fatalf("kibikv-console %v exited successfully, want a failure\n%s", argv, out)
			}
			if !strings.Contains(out, tt.want) {
				t.Fatalf("kibikv-console %v output does not contain %q:\n%s", argv, tt.want, out)
			}
			for _, leak := range tt.leaks {
				if strings.Contains(out, leak) {
					t.Fatalf("kibikv-console %v output leaks %q:\n%s", argv, leak, out)
				}
			}
		})
	}
}

// TestKibiKVConsoleHelpMentionsBothSources pins the help output of the real binary:
// the removed backends are gone and both core sources are documented.
func TestKibiKVConsoleHelpMentionsBothSources(t *testing.T) {
	out, err := runKibiKVConsole(t, "--help")
	if err != nil {
		t.Fatalf("kibikv-console --help failed: %v\n%s", err, out)
	}
	for _, legacy := range []string{"zookeeper", "filesystem", "consul"} {
		if strings.Contains(out, legacy) {
			t.Fatalf("--help still mentions %q:\n%s", legacy, out)
		}
	}
	for _, want := range []string{"--core-list", "--etcd", "--etcd-config", "--listen"} {
		if !strings.Contains(out, want) {
			t.Fatalf("--help does not mention %q:\n%s", want, out)
		}
	}
}

func TestConsoleProtectsRenamedTLSKey(t *testing.T) {
	p := testtls.New(t)
	assets := consoleStartupAssets(t)
	key := filepath.Join(assets, "private.key")
	b, err := os.ReadFile(p.Key)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(key, b, 0600); err != nil {
		t.Fatal(err)
	}
	prefixes := []string{"KIBIKV_CORE_", "KIBIKV_DASHBOARD_", "CODIS_DASHBOARD_"}
	for _, prefix := range prefixes {
		t.Run(prefix, func(t *testing.T) {
			for _, name := range prefixes {
				for _, suffix := range []string{"CA", "CERT", "KEY"} {
					t.Setenv(name+"TLS_"+suffix+"_FILE", "")
				}
			}
			t.Setenv(prefix+"TLS_CA_FILE", p.CA)
			t.Setenv(prefix+"TLS_CERT_FILE", p.Cert)
			t.Setenv(prefix+"TLS_KEY_FILE", key)
			out, err := runKibiKVConsole(t, "--assets-dir="+assets, "--core-list=unused", "--listen=invalid-address")
			if err == nil || !strings.Contains(out, "check private key path") || strings.Contains(out, "loaded 2 static assets") {
				t.Fatalf("private assets check did not run before caching (%v)", err)
			}
		})
	}
}
