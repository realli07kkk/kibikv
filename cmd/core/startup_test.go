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
)

// kibikv-core resolves its config and logs the effective options inside
// main(), so the startup contract is verified by re-executing this test binary
// as a real kibikv-core process, like cmd/console/startup_test.go.
const (
	coreStartupHelperEnv = "KIBIKV_CORE_STARTUP_HELPER"
	coreStartupArgsEnv   = "KIBIKV_CORE_STARTUP_ARGS"
	coreStartupHelperRun = "^TestKibiKVCoreStartupHelperProcess$"
)

// TestKibiKVCoreStartupHelperProcess is not a normal test: when the helper
// environment variable is set it rewrites os.Args and runs the real main().
func TestKibiKVCoreStartupHelperProcess(t *testing.T) {
	if os.Getenv(coreStartupHelperEnv) != "1" {
		t.Skip("kibikv-core startup helper process")
	}
	os.Args = append([]string{"kibikv-core"}, strings.Split(os.Getenv(coreStartupArgsEnv), "\n")...)
	main()
}

// runKibiKVCore starts the helper process and returns its combined output
// and the error from Wait, which is non-nil for a non-zero exit status.
func runKibiKVCore(t *testing.T, argv ...string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run="+coreStartupHelperRun, "-test.count=1")
	cmd.Env = append(os.Environ(),
		coreStartupHelperEnv+"=1",
		coreStartupArgsEnv+"="+strings.Join(argv, "\n"),
	)
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("kibikv-core %v did not finish: %v\n%s", argv, ctx.Err(), out)
	}
	return string(out), err
}

// TestKibiKVCoreStartupLogDoesNotPrintCredentials pins that startup only
// records whether credentials are set: neither the option line, the config
// echo nor an error text may carry the --product_auth value. An unlistenable
// admin_addr keeps the run short and independent of etcd, which is reached
// only after the options were logged.
func TestKibiKVCoreStartupLogDoesNotPrintCredentials(t *testing.T) {
	const secret = "core-product-secret-4a"

	configFile := filepath.Join(t.TempDir(), "core.toml")
	if err := os.WriteFile(configFile, []byte("admin_addr = \"not-an-address\"\n"), 0600); err != nil {
		t.Fatal(err)
	}

	argv := []string{"--config=" + configFile, "--product_auth=" + secret}
	out, err := runKibiKVCore(t, argv...)
	if err == nil {
		t.Fatalf("kibikv-core %v exited successfully, want the listen failure\n%s", argv, out)
	}
	if strings.Contains(out, secret) {
		t.Fatalf("startup output leaks the product_auth value:\n%s", out)
	}
	for _, want := range []string{"product_auth=<set>", "<redacted>"} {
		if !strings.Contains(out, want) {
			t.Fatalf("startup output does not contain %q:\n%s", want, out)
		}
	}
}
