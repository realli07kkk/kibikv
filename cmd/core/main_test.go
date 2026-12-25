// Copyright 2016 CodisLabs. All Rights Reserved.
// Licensed under the MIT (MIT-LICENSE.txt) license.

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/realli07kkk/kibikv/cmd/internal/cli"
	coordarg "github.com/realli07kkk/kibikv/cmd/internal/coordinator"
	"github.com/realli07kkk/kibikv/pkg/topom"
)

// parseCoreUsage drives the typed parser, mirroring main() except that
// argv is explicit.
func parseCoreUsage(t *testing.T, argv ...string) *coreConfig {
	t.Helper()
	cfg, help, err := parseCoreArgs(argv)
	if err != nil {
		t.Fatalf("parseCoreArgs(%v) failed: %v", argv, err)
	}
	if help {
		t.Fatalf("parseCoreArgs(%v) unexpectedly asked for help", argv)
	}
	return cfg
}

// parseCoreUsageError parses an argv that is expected to be rejected.
func parseCoreUsageError(t *testing.T, argv ...string) error {
	t.Helper()
	_, help, err := parseCoreArgs(argv)
	if help {
		t.Fatalf("parseCoreArgs(%v) unexpectedly asked for help", argv)
	}
	return err
}

func coreMustBool(t *testing.T, got cli.Bool, flag string, want bool) {
	t.Helper()
	if got.Value != want {
		t.Fatalf("%s = %v, want %v", flag, got.Value, want)
	}
	if got.Provided != want {
		t.Fatalf("%s: provided = %v, want %v", flag, got.Provided, want)
	}
}

func coreMustString(t *testing.T, got cli.String, flag string, want string) {
	t.Helper()
	if !got.Provided {
		t.Fatalf("%s: want string(%q), got not provided", flag, want)
	}
	if got.Value != want {
		t.Fatalf("%s = %q, want %q", flag, got.Value, want)
	}
}

func coreMustUnset(t *testing.T, got cli.String, flag string) {
	t.Helper()
	if got.Provided {
		t.Fatalf("%s = %#v, want not provided", flag, got.Value)
	}
}

func coreStringArg(cfg *coreConfig, flag string) cli.String {
	switch flag {
	case "--ncpu":
		return cfg.NCPU
	case "--config":
		return cfg.Config
	case "--log":
		return cfg.Log
	case "--log-level":
		return cfg.LogLevel
	case "--host-admin":
		return cfg.HostAdmin
	case "--pidfile":
		return cfg.Pidfile
	case "--product_name":
		return cfg.ProductName
	case "--product_auth":
		return cfg.ProductAuth
	default:
		panic("unknown core flag " + flag)
	}
}

var coreStringFlags = []string{
	"--ncpu", "--config", "--log", "--log-level", "--host-admin", "--pidfile",
	"--product_name", "--product_auth",
}

func TestCoreOneShotFlagsParseAsBools(t *testing.T) {
	tests := []struct {
		name       string
		argv       []string
		wantConfig bool
		wantVer    bool
	}{
		{"no flags", nil, false, false},
		{"default-config", []string{"--default-config"}, true, false},
		{"version", []string{"--version"}, false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := parseCoreUsage(t, tt.argv...)
			coreMustBool(t, cfg.DefaultConfig, "--default-config", tt.wantConfig)
			coreMustBool(t, cfg.Version, "--version", tt.wantVer)
			if tt.wantConfig || tt.wantVer {
				for _, flag := range coreStringFlags {
					coreMustUnset(t, coreStringArg(cfg, flag), flag)
				}
			}
		})
	}
}

func TestCoreOneShotFlagsAreExclusive(t *testing.T) {
	tests := [][]string{
		{"--default-config", "--version"},
		{"--default-config", "--etcd=http://127.0.0.1:2379"},
		{"--version", "--etcd=http://127.0.0.1:2379"},
		{"--version", "--config=/tmp/topom.conf"},
	}
	for _, argv := range tests {
		if err := parseCoreUsageError(t, argv...); err == nil {
			t.Fatalf("argv %v: expected parse error", argv)
		}
	}
}

// TestCoreStringFlagsAbsentAreNil pins the "not provided" contract for
// every value-taking flag. The connection options are checked separately.
func TestCoreStringFlagsAbsentAreNil(t *testing.T) {
	cfg := parseCoreUsage(t)
	for _, flag := range coreStringFlags {
		coreMustUnset(t, coreStringArg(cfg, flag), flag)
	}
	if cfg.Coordinator.Etcd.Provided || cfg.Coordinator.EtcdConfig.Provided {
		t.Fatalf("connection options are provided by default: %+v", cfg.Coordinator)
	}
}

func TestCoreStringFlagsBindValues(t *testing.T) {
	argv := []string{
		"--ncpu=4", "--config=/etc/topom.conf", "--log=/tmp/core.log",
		"--log-level=WARN", "--host-admin=:18080", "--pidfile=/tmp/core.pid",
		"--product_name=test-product", "--product_auth=product-secret",
	}
	want := map[string]string{
		"--ncpu": "4", "--config": "/etc/topom.conf", "--log": "/tmp/core.log",
		"--log-level": "WARN", "--host-admin": ":18080", "--pidfile": "/tmp/core.pid",
		"--product_name": "test-product", "--product_auth": "product-secret",
	}
	cfg := parseCoreUsage(t, argv...)
	for flag, value := range want {
		coreMustString(t, coreStringArg(cfg, flag), flag, value)
	}
	coreMustBool(t, cfg.DefaultConfig, "--default-config", false)
	coreMustBool(t, cfg.Version, "--version", false)
}

func TestCoreShortAliases(t *testing.T) {
	cfg := parseCoreUsage(t, "-c", "/etc/topom.conf", "-l", "/tmp/core.log")
	coreMustString(t, cfg.Config, "--config", "/etc/topom.conf")
	coreMustString(t, cfg.Log, "--log", "/tmp/core.log")
}

func TestCoreConnectionFlagsBind(t *testing.T) {
	cfg := parseCoreUsage(t, "--etcd=http://10.0.0.1:2379,http://10.0.0.2:2379")
	if !cfg.Coordinator.Etcd.Provided {
		t.Fatal("--etcd not recorded")
	}
	if got := cfg.Coordinator.Etcd.Value; got != "http://10.0.0.1:2379,http://10.0.0.2:2379" {
		t.Fatalf("--etcd = %q", got)
	}
	if cfg.Coordinator.EtcdConfig.Provided {
		t.Fatal("--etcd-config reported as provided")
	}

	cfg = parseCoreUsage(t, "--etcd-config=/etc/etcd.toml")
	if !cfg.Coordinator.EtcdConfig.Provided {
		t.Fatal("--etcd-config not recorded")
	}
	if got := cfg.Coordinator.EtcdConfig.Value; got != "/etc/etcd.toml" {
		t.Fatalf("--etcd-config = %q", got)
	}
	if cfg.Coordinator.Etcd.Provided {
		t.Fatal("--etcd reported as provided")
	}
}

// TestCoreEtcdOverridesCoordinatorAddr pins the documented precedence:
// an explicit --etcd wins over the core coordinator_addr.
func TestCoreEtcdOverridesCoordinatorAddr(t *testing.T) {
	cfg := parseCoreUsage(t, "--etcd=http://etcd-from-flag:2379")
	built, err := cfg.CoordinatorArg.Build("http://coordinator-addr:2379")
	if err != nil {
		t.Fatalf("Build() failed: %v", err)
	}
	if len(built.Endpoints) != 1 || built.Endpoints[0] != "http://etcd-from-flag:2379" {
		t.Fatalf("endpoints = %v, want the --etcd value", built.Endpoints)
	}
}

// TestCoreCoordinatorAddrFallback pins that coordinator_addr is used when
// neither --etcd nor --etcd-config names endpoints.
func TestCoreCoordinatorAddrFallback(t *testing.T) {
	cfg := parseCoreUsage(t)
	built, err := cfg.CoordinatorArg.Build("http://coordinator-addr:2379")
	if err != nil {
		t.Fatalf("Build() failed: %v", err)
	}
	if len(built.Endpoints) != 1 || built.Endpoints[0] != "http://coordinator-addr:2379" {
		t.Fatalf("endpoints = %v, want coordinator_addr", built.Endpoints)
	}
}

// TestCoreEtcdConfigIsAdopted pins that the connection file is loaded and
// its endpoints take precedence over coordinator_addr.
func TestCoreEtcdConfigIsAdopted(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "etcd.toml")
	content := "endpoints = [\"https://etcd-from-file:2379\"]\n" +
		"username = \"codis\"\npassword = \"file-secret\"\n"
	if err := os.WriteFile(file, []byte(content), 0600); err != nil {
		t.Fatalf("write connection file: %v", err)
	}

	cfg := parseCoreUsage(t, "--etcd-config="+file)
	built, err := cfg.CoordinatorArg.Build("http://coordinator-addr:2379")
	if err != nil {
		t.Fatalf("Build() failed: %v", err)
	}
	if len(built.Endpoints) != 1 || built.Endpoints[0] != "https://etcd-from-file:2379" {
		t.Fatalf("endpoints = %v, want the file endpoints", built.Endpoints)
	}
	if built.Username != "codis" {
		t.Fatalf("username = %q, want the file value", built.Username)
	}
	if strings.Contains(built.String(), "file-secret") {
		t.Fatalf("formatted config leaks the password: %s", built.String())
	}
}

// TestCoreEtcdConfigInvalidIsRejectedBeforeConnect pins that a broken
// connection file is reported by Build, i.e. before any connection attempt.
func TestCoreEtcdConfigInvalidIsRejectedBeforeConnect(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "etcd.toml")
	if err := os.WriteFile(file, []byte("endpoints = [\"127.0.0.1:2379\"]\n"), 0600); err != nil {
		t.Fatalf("write connection file: %v", err)
	}
	cfg := parseCoreUsage(t, "--etcd-config="+file)
	if _, err := cfg.CoordinatorArg.Build("http://coordinator-addr:2379"); err == nil {
		t.Fatal("Build() accepted an invalid connection file")
	}

	cfg = parseCoreUsage(t, "--etcd-config="+filepath.Join(dir, "missing.toml"))
	if _, err := cfg.CoordinatorArg.Build("http://coordinator-addr:2379"); err == nil {
		t.Fatal("Build() accepted a missing connection file")
	}
}

// TestCoreEtcdEmptyIsRejected pins that an explicitly empty --etcd is an
// error instead of a silent fallback to another address.
func TestCoreEtcdEmptyIsRejected(t *testing.T) {
	cfg := parseCoreUsage(t, "--etcd=")
	if !cfg.Coordinator.Etcd.Provided {
		t.Fatal("--etcd= not recorded as provided")
	}
	_, err := cfg.CoordinatorArg.Build("http://coordinator-addr:2379")
	if err == nil {
		t.Fatal("Build() accepted an empty --etcd")
	}
	if !strings.Contains(err.Error(), "endpoints") {
		t.Fatalf("error = %v, want an endpoints error", err)
	}
}

// TestCoreRejectsRemovedCoordinatorFlags pins that the removed backends
// fail with the last supporting commit and never echo the supplied value.
func TestCoreRejectsRemovedCoordinatorFlags(t *testing.T) {
	tests := [][]string{
		{"--zookeeper=127.0.0.1:2181"},
		{"--zookeeper=127.0.0.1:2181", "--zookeeper-auth=user:secret-pass"},
		{"--filesystem=/tmp/codis"},
		{"--consul=127.0.0.1:8500", "--consul-auth=secret-token"},
	}
	for _, argv := range tests {
		err := parseCoreUsageError(t, argv...)
		if err == nil {
			t.Fatalf("argv %v: expected parse error", argv)
		}
		if !strings.Contains(err.Error(), coordarg.DeprecatedCoordinatorSHA) {
			t.Fatalf("argv %v: error %q does not name the deprecated commit", argv, err)
		}
		for _, secret := range []string{"secret-pass", "secret-token"} {
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("argv %v: error echoes the value: %q", argv, err)
			}
		}
	}
}

// TestCoreRemoveLockIsGone pins that the core no longer offers
// --remove-lock; lock recovery is an operator action of kibikv-admin.
func TestCoreRemoveLockIsGone(t *testing.T) {
	err := parseCoreUsageError(t, "--remove-lock")
	if err == nil {
		t.Fatal("--remove-lock is still accepted")
	}
	if !strings.Contains(err.Error(), "remove-lock") {
		t.Fatalf("error = %v, want an unknown flag error", err)
	}
	if strings.Contains(coreUsage, "remove-lock") {
		t.Fatal("core usage still documents --remove-lock")
	}
	for _, removed := range []string{"--zookeeper", "--filesystem", "--consul"} {
		if strings.Contains(coreUsage, removed) {
			t.Fatalf("core usage still documents %s", removed)
		}
	}
	for _, kept := range []string{"--etcd", "--etcd-config", "coordinator_addr"} {
		if !strings.Contains(coreUsage, kept) {
			t.Fatalf("core usage does not document %s", kept)
		}
	}
}

func TestCoreHelp(t *testing.T) {
	cfg, help, err := parseCoreArgs([]string{"-h"})
	if err != nil {
		t.Fatalf("parseCoreArgs(-h) failed: %v", err)
	}
	if !help || cfg != nil {
		t.Fatalf("cfg = %+v, help = %v; want nil, true", cfg, help)
	}
}

// TestCoreDefaultConfigFileLoads pins that the packaged
// config/core.toml is byte-identical to what --default-config prints
// (the Makefile default-configs target regenerates it that way) and that the
// current binary can load and validate it. Validate also rejects a
// coordinator_auth key, so the load proves the shipped file carries none.
func TestCoreDefaultConfigFileLoads(t *testing.T) {
	const path = "../../config/core.toml"
	blob, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if string(blob) != topom.DefaultConfig {
		t.Fatalf("%s is stale: regenerate it with 'kibikv-core --default-config'", path)
	}

	c := topom.NewDefaultConfig()
	if err := c.LoadFromFile(path); err != nil {
		t.Fatalf("load %s: %v", path, err)
	}
	if err := c.Validate(); err != nil {
		t.Fatalf("validate %s: %v", path, err)
	}
	if c.CoordinatorName != topom.CoordinatorNameEtcd {
		t.Fatalf("coordinator_name = %q, want %q", c.CoordinatorName, topom.CoordinatorNameEtcd)
	}
	if c.CoordinatorAddr != "http://127.0.0.1:2379" {
		t.Fatalf("coordinator_addr = %q, want the built-in etcd endpoint", c.CoordinatorAddr)
	}
}

func TestClusterOptionAliases(t *testing.T) {
	cfg := parseCoreUsage(t, "--cluster-name=Alpha", "--product_name", "Alpha", "--cluster-auth=token")
	if cfg.ProductName.Value != "Alpha" || !cfg.ProductAuth.Provided || cfg.ProductAuth.Value != "token" {
		t.Fatal("aliases not mapped")
	}
	for _, opts := range [][]string{{"--product_name=one", "--cluster-name=two"}, {"--cluster-auth=secret1", "--product_auth=secret2"}, {"--clusters=node.json", "--cluster-name=one"}, {"--clusters=node.json", "--cluster-auth=x"}} {
		if _, _, err := parseCoreArgs(opts); err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatal("conflict accepted or leaked")
		}
	}
}
