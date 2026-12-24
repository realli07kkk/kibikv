// Copyright 2016 CodisLabs. All Rights Reserved.
// Licensed under the MIT (MIT-LICENSE.txt) license.

package main

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/cmd/internal/cli"
	coordarg "github.com/realli07kkk/kibikv/cmd/internal/coordinator"
	"github.com/realli07kkk/kibikv/pkg/models"
	etcdclient "github.com/realli07kkk/kibikv/pkg/models/etcd"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// parseConsoleUsage drives the typed parser, mirroring main() except that argv is
// explicit.
func parseConsoleUsage(t *testing.T, argv ...string) *consoleConfig {
	t.Helper()
	cfg, help, err := parseConsoleArgs(argv)
	if err != nil {
		t.Fatalf("parseConsoleArgs(%v) failed: %v", argv, err)
	}
	if help {
		t.Fatalf("parseConsoleArgs(%v) unexpectedly asked for help", argv)
	}
	return cfg
}

// parseConsoleUsageError parses an argv that is expected to be rejected.
func parseConsoleUsageError(t *testing.T, argv ...string) error {
	t.Helper()
	_, help, err := parseConsoleArgs(argv)
	if help {
		t.Fatalf("parseConsoleArgs(%v) unexpectedly asked for help", argv)
	}
	return err
}

func consoleMustBool(t *testing.T, got cli.Bool, flag string, want bool) {
	t.Helper()
	if got.Value != want {
		t.Fatalf("%s = %v, want %v", flag, got.Value, want)
	}
	if got.Provided != want {
		t.Fatalf("%s: provided = %v, want %v", flag, got.Provided, want)
	}
}

func consoleMustString(t *testing.T, got cli.String, flag string, want string) {
	t.Helper()
	if !got.Provided {
		t.Fatalf("%s: want string(%q), got not provided", flag, want)
	}
	if got.Value != want {
		t.Fatalf("%s = %q, want %q", flag, got.Value, want)
	}
}

func consoleMustUnset(t *testing.T, got cli.String, flag string) {
	t.Helper()
	if got.Provided {
		t.Fatalf("%s = %#v, want not provided", flag, got.Value)
	}
}

func consoleStringArg(cfg *consoleConfig, flag string) cli.String {
	switch flag {
	case "--ncpu":
		return cfg.NCPU
	case "--log":
		return cfg.Log
	case "--log-level":
		return cfg.LogLevel
	case "--assets-dir":
		return cfg.AssetsDir
	case "--pidfile":
		return cfg.Pidfile
	case "--core-list":
		return cfg.CoreList
	case "--listen":
		return cfg.Listen
	default:
		panic("unknown console flag " + flag)
	}
}

var consoleStringFlags = []string{
	"--ncpu", "--log", "--log-level", "--assets-dir", "--pidfile",
	"--core-list", "--listen",
}

// consoleMustEtcd pins the shared connection options selected by the parse.
func consoleMustEtcd(t *testing.T, cfg *consoleConfig, endpoints, configFile string) {
	t.Helper()
	if cfg.Etcd.HasEndpoints != (endpoints != "") || cfg.Etcd.EndpointsFlag != endpoints {
		t.Fatalf("--etcd = %q (set %v), want %q", cfg.Etcd.EndpointsFlag, cfg.Etcd.HasEndpoints, endpoints)
	}
	if cfg.Etcd.HasConfigFile != (configFile != "") || cfg.Etcd.ConfigFile != configFile {
		t.Fatalf("--etcd-config = %q (set %v), want %q", cfg.Etcd.ConfigFile, cfg.Etcd.HasConfigFile, configFile)
	}
}

// TestConsoleParserRequiresListenAndSource pins the usage grammar: both a core
// source and --listen are mandatory in the run form.
func TestConsoleParserRequiresListenAndSource(t *testing.T) {
	tests := [][]string{
		{},
		{"--listen=:8080"},
		{"--etcd=http://127.0.0.1:2379"},
		{"--etcd-config=/tmp/etcd.toml"},
		{"--core-list=/tmp/list.json"},
		{"--etcd=http://127.0.0.1:2379", "--etcd-config=/tmp/etcd.toml"},
	}
	for _, argv := range tests {
		if err := parseConsoleUsageError(t, argv...); err == nil {
			t.Fatalf("argv %v: expected parse error", argv)
		}
	}
}

// TestConsoleSourceChoices covers the static core list and the dynamic etcd
// source, including --etcd with --etcd-config being one single source.
func TestConsoleSourceChoices(t *testing.T) {
	tests := []struct {
		name       string
		argv       []string
		endpoints  string
		configFile string
	}{
		{"core-list", []string{"--core-list=/tmp/list.json"}, "", ""},
		{"etcd", []string{"--etcd=http://127.0.0.1:2379"}, "http://127.0.0.1:2379", ""},
		{"etcd list", []string{"--etcd=http://a:2379,http://b:2379"}, "http://a:2379,http://b:2379", ""},
		{"etcd config", []string{"--etcd-config=/etc/codis/etcd.toml"}, "", "/etc/codis/etcd.toml"},
		{"etcd with config", []string{"--etcd=http://127.0.0.1:2379", "--etcd-config=/etc/codis/etcd.toml"}, "http://127.0.0.1:2379", "/etc/codis/etcd.toml"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			argv := append([]string{"--listen=:8080"}, tt.argv...)
			cfg := parseConsoleUsage(t, argv...)
			consoleMustString(t, cfg.Listen, "--listen", ":8080")
			consoleMustEtcd(t, cfg, tt.endpoints, tt.configFile)
			if wantStatic := tt.endpoints == "" && tt.configFile == ""; cfg.CoreList.Provided != wantStatic {
				t.Fatalf("--core-list provided = %v, want %v", cfg.CoreList.Provided, wantStatic)
			}
		})
	}
}

// TestConsoleSourceChoicesRejectStaticWithDynamic pins that the static list and the
// etcd source are mutually exclusive, whether the etcd side is spelled with
// --etcd, --etcd-config or both.
func TestConsoleSourceChoicesRejectStaticWithDynamic(t *testing.T) {
	tests := [][]string{
		{"--core-list=/tmp/list.json", "--etcd=http://127.0.0.1:2379"},
		{"--core-list=/tmp/list.json", "--etcd-config=/etc/codis/etcd.toml"},
		{"--core-list=/tmp/list.json", "--etcd=http://127.0.0.1:2379", "--etcd-config=/etc/codis/etcd.toml"},
	}
	for _, argv := range tests {
		argv = append([]string{"--listen=:8080"}, argv...)
		err := parseConsoleUsageError(t, argv...)
		if err == nil {
			t.Fatalf("argv %v: expected parse error for conflicting sources", argv)
		}
		if !strings.Contains(err.Error(), "--core-list") || !strings.Contains(err.Error(), "--etcd") {
			t.Fatalf("argv %v: error %q does not name both sources", argv, err)
		}
	}
}

// TestConsoleLegacyCoordinatorFlagsAreRejected pins that the removed coordinator
// options fail with the flag name and the last supporting commit, and that
// their values never reach the error text.
func TestConsoleLegacyCoordinatorFlagsAreRejected(t *testing.T) {
	tests := []struct {
		name   string
		argv   []string
		flag   string
		secret string
	}{
		{"zookeeper", []string{"--zookeeper=zk.example:2181"}, "zookeeper", "zk.example"},
		{"zookeeper auth", []string{"--zookeeper=zk.example:2181", "--zookeeper-auth=user:zk-secret"}, "zookeeper", "zk-secret"},
		{"filesystem", []string{"--filesystem=/tmp/codis-fs"}, "filesystem", "/tmp/codis-fs"},
		{"consul", []string{"--consul=consul.example:8500"}, "consul", "consul.example"},
		{"consul auth", []string{"--consul=consul.example:8500", "--consul-auth=consul-secret"}, "consul", "consul-secret"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			argv := append([]string{"--listen=:8080"}, tt.argv...)
			err := parseConsoleUsageError(t, argv...)
			if err == nil {
				t.Fatalf("argv %v: expected parse error", argv)
			}
			if !strings.Contains(err.Error(), coordarg.DeprecatedCoordinatorSHA) {
				t.Fatalf("error %q does not point at %s", err, coordarg.DeprecatedCoordinatorSHA)
			}
			if !strings.Contains(err.Error(), "--"+tt.flag) {
				t.Fatalf("error %q does not name --%s", err, tt.flag)
			}
			if strings.Contains(err.Error(), tt.secret) {
				t.Fatalf("error %q echoes the option value", err)
			}
		})
	}
}

func TestConsoleVersionFlagIsBool(t *testing.T) {
	cfg := parseConsoleUsage(t, "--version")
	consoleMustBool(t, cfg.Version, "--version", true)
	for _, flag := range consoleStringFlags {
		consoleMustUnset(t, consoleStringArg(cfg, flag), flag)
	}
	consoleMustEtcd(t, cfg, "", "")

	cfg = parseConsoleUsage(t, "--listen=:8080", "--etcd=http://127.0.0.1:2379")
	consoleMustBool(t, cfg.Version, "--version", false)
}

func TestConsoleVersionIsExclusiveWithRunFlags(t *testing.T) {
	tests := [][]string{
		{"--version", "--listen=:8080"},
		{"--version", "--etcd=http://127.0.0.1:2379"},
		{"--version", "--core-list=/tmp/list.json", "--listen=:8080"},
	}
	for _, argv := range tests {
		if err := parseConsoleUsageError(t, argv...); err == nil {
			t.Fatalf("argv %v: expected parse error", argv)
		}
	}
}

func TestConsoleStringFlagsBindValues(t *testing.T) {
	argv := []string{
		"--ncpu=4", "--log=/tmp/console.log", "--log-level=WARN",
		"--assets-dir=/opt/codis/assets", "--pidfile=/tmp/console.pid",
		"--core-list=/tmp/list.json", "--listen=0.0.0.0:8080",
	}
	want := map[string]string{
		"--ncpu": "4", "--log": "/tmp/console.log", "--log-level": "WARN",
		"--assets-dir": "/opt/codis/assets", "--pidfile": "/tmp/console.pid",
		"--core-list": "/tmp/list.json", "--listen": "0.0.0.0:8080",
	}
	cfg := parseConsoleUsage(t, argv...)
	for flag, value := range want {
		consoleMustString(t, consoleStringArg(cfg, flag), flag, value)
	}
	consoleMustBool(t, cfg.Version, "--version", false)
	consoleMustEtcd(t, cfg, "", "")
}

// TestConsoleStringFlagsAbsentExceptRequired covers the optional value flags. The
// required --listen and the required source are verified separately because an
// absent value is a parse error, not a silently empty value.
func TestConsoleStringFlagsAbsentExceptRequired(t *testing.T) {
	cfg := parseConsoleUsage(t, "--listen=:8080", "--etcd=http://127.0.0.1:2379")
	for _, flag := range []string{"--ncpu", "--log", "--log-level", "--assets-dir", "--pidfile", "--core-list"} {
		consoleMustUnset(t, consoleStringArg(cfg, flag), flag)
	}
}

func TestConsoleShortAliases(t *testing.T) {
	cfg := parseConsoleUsage(t, "-d", "/tmp/list.json", "-l", "/tmp/console.log", "--listen=:8080")
	consoleMustString(t, cfg.CoreList, "--core-list", "/tmp/list.json")
	consoleMustString(t, cfg.Log, "--log", "/tmp/console.log")
}

func TestConsoleHelp(t *testing.T) {
	cfg, help, err := parseConsoleArgs([]string{"--help"})
	if err != nil {
		t.Fatalf("parseConsoleArgs(--help) failed: %v", err)
	}
	if !help || cfg != nil {
		t.Fatalf("cfg = %+v, help = %v; want nil, true", cfg, help)
	}
}

// TestConsoleUsageHasNoLegacyCoordinator pins the help text: the removed backends
// are gone and the mutual exclusion of the two remaining sources is stated.
func TestConsoleUsageHasNoLegacyCoordinator(t *testing.T) {
	for _, legacy := range []string{"zookeeper", "filesystem", "consul"} {
		if strings.Contains(consoleUsage, legacy) {
			t.Fatalf("usage still mentions %q:\n%s", legacy, consoleUsage)
		}
	}
	for _, want := range []string{"--core-list", "--etcd-config", "Mutually exclusive"} {
		if !strings.Contains(consoleUsage, want) {
			t.Fatalf("usage does not mention %q:\n%s", want, consoleUsage)
		}
	}
}

// consoleScriptedLoader counts Reload calls and fails the first `failures` of them
// (-1 fails forever) before returning routes.
type consoleScriptedLoader struct {
	mu       sync.Mutex
	calls    int
	failures int
	routes   map[string]string
	err      error
}

func (l *consoleScriptedLoader) Reload() (map[string]string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls++
	if l.failures != 0 {
		if l.failures > 0 {
			l.failures--
		}
		return nil, l.err
	}
	return l.routes, nil
}

func (l *consoleScriptedLoader) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.calls
}

func consoleShrinkFirstRefresh(t *testing.T, attempts int, interval time.Duration) {
	t.Helper()
	oldAttempts, oldInterval := firstRefreshAttempts, firstRefreshInterval
	firstRefreshAttempts, firstRefreshInterval = attempts, interval
	t.Cleanup(func() { firstRefreshAttempts, firstRefreshInterval = oldAttempts, oldInterval })
}

// TestConsoleRefreshCoresSucceeds pins the happy path of the startup refresh.
func TestConsoleRefreshCoresSucceeds(t *testing.T) {
	loader := &consoleScriptedLoader{routes: map[string]string{"alpha": "127.0.0.1:18080"}}
	if err := refreshCores(loader); err != nil {
		t.Fatalf("refreshCores() failed: %v", err)
	}
	if n := loader.count(); n != 1 {
		t.Fatalf("reload calls = %d, want 1", n)
	}
}

// TestConsoleRefreshCoresReportsRejectionWithoutRetry pins that a refused
// first read fails with the reason instead of retrying until a timeout.
func TestConsoleRefreshCoresReportsRejectionWithoutRetry(t *testing.T) {
	consoleShrinkFirstRefresh(t, 3, time.Millisecond)
	loader := &consoleScriptedLoader{
		failures: -1,
		err: &etcdclient.OpError{
			Op: "list", Key: "/codis3", Err: errors.New("etcdserver: permission denied"), Kind: etcdclient.KindRejected,
		},
	}
	err := refreshCores(loader)
	if err == nil {
		t.Fatal("refreshCores() succeeded, want a rejection error")
	}
	if !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("error %q does not carry the reason", err)
	}
	if !strings.Contains(err.Error(), "refused") {
		t.Fatalf("error %q does not say the request was refused", err)
	}
	if n := loader.count(); n != 1 {
		t.Fatalf("reload calls = %d, want 1 (no retry for a rejection)", n)
	}
}

// TestConsoleRefreshCoresRetriesConnectivityErrors pins the bounded retry of
// connection and unknown errors.
func TestConsoleRefreshCoresRetriesConnectivityErrors(t *testing.T) {
	consoleShrinkFirstRefresh(t, 3, time.Millisecond)
	loader := &consoleScriptedLoader{
		failures: -1,
		err:      errors.New("etcd list /codis3: context deadline exceeded"),
	}
	err := refreshCores(loader)
	if err == nil {
		t.Fatal("refreshCores() succeeded, want an error")
	}
	if !strings.Contains(err.Error(), "deadline exceeded") {
		t.Fatalf("error %q does not carry the reason", err)
	}
	if n := loader.count(); n != 3 {
		t.Fatalf("reload calls = %d, want 3", n)
	}
}

// TestConsoleRefreshCoresStopsRetryingOnSuccess pins that a later successful
// attempt ends the preflight instead of exhausting the attempts.
func TestConsoleRefreshCoresStopsRetryingOnSuccess(t *testing.T) {
	consoleShrinkFirstRefresh(t, 5, time.Millisecond)
	loader := &consoleScriptedLoader{
		failures: 2,
		err:      errors.New("etcd list /codis3: connection refused"),
		routes:   map[string]string{"alpha": "127.0.0.1:18080"},
	}
	if err := refreshCores(loader); err != nil {
		t.Fatalf("refreshCores() failed: %v", err)
	}
	if n := loader.count(); n != 3 {
		t.Fatalf("reload calls = %d, want 3 (two failures then success)", n)
	}
}

// TestConsoleIsRejectedCoversEtcdErrors pins the refusal predicate for both the
// driver's OpError and a raw gRPC status error.
func TestConsoleIsRejectedCoversEtcdErrors(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"permission denied", &etcdclient.OpError{
			Op: "list", Key: "/codis3", Err: errors.New("etcdserver: permission denied"), Kind: etcdclient.KindRejected,
		}, true},
		{"deadline", &etcdclient.OpError{
			Op: "list", Key: "/codis3", Err: errors.New("context deadline exceeded"), Kind: etcdclient.KindUnknown,
		}, false},
		{"wrapped permission denied", fmt.Errorf("trace: %w", &etcdclient.OpError{
			Op: "read", Key: "/codis3/a/topom", Err: errors.New("etcdserver: permission denied"), Kind: etcdclient.KindRejected,
		}), true},
		{"grpc permission denied", status.Error(codes.PermissionDenied, "etcdserver: permission denied"), true},
		{"grpc unauthenticated", status.Error(codes.Unauthenticated, "auth"), true},
		{"grpc unavailable", status.Error(codes.Unavailable, "connection refused"), false},
		{"plain error", errors.New("boom"), false},
	}
	for _, tt := range tests {
		if got := isRejected(tt.err); got != tt.want {
			t.Fatalf("%s: isRejected() = %v, want %v", tt.name, got, tt.want)
		}
	}
}

// consoleEtcdStub is a minimal models.Client serving a product list and per-product
// topom answers; the remaining methods are never called.
type consoleEtcdStub struct {
	models.Client
	products []string
	failing  map[string]bool
	admins   map[string]string
}

func (c *consoleEtcdStub) List(path string, must bool) ([]string, error) {
	paths := make([]string, 0, len(c.products))
	for _, product := range c.products {
		paths = append(paths, models.CodisDir+"/"+product)
	}
	return paths, nil
}

func (c *consoleEtcdStub) Read(path string, must bool) ([]byte, error) {
	for _, product := range c.products {
		if path != models.LockPath(product) {
			continue
		}
		if c.failing[product] {
			return nil, &etcdclient.OpError{
				Op: "read", Key: path, Err: errors.New("etcdserver: permission denied"), Kind: etcdclient.KindRejected,
			}
		}
		return []byte(`{"admin_addr":"` + c.admins[product] + `"}`), nil
	}
	return nil, nil
}

// TestConsoleDynamicLoaderKeepsLastAddressOnReadFailure pins that a failed topom
// read keeps the previous core address instead of shrinking the list.
func TestConsoleDynamicLoaderKeepsLastAddressOnReadFailure(t *testing.T) {
	client := &consoleEtcdStub{
		products: []string{"alpha", "beta"},
		failing:  map[string]bool{},
		admins:   map[string]string{"alpha": "127.0.0.1:18080", "beta": "127.0.0.1:18081"},
	}
	loader := &DynamicLoader{client: client}

	routes, err := loader.Reload()
	if err != nil {
		t.Fatalf("Reload() failed: %v", err)
	}
	if len(routes) != 2 || routes["alpha"] != "127.0.0.1:18080" || routes["beta"] != "127.0.0.1:18081" {
		t.Fatalf("routes = %v", routes)
	}

	client.failing["alpha"] = true
	routes, err = loader.Reload()
	if err != nil {
		t.Fatalf("Reload() failed: %v", err)
	}
	if len(routes) != 2 || routes["alpha"] != "127.0.0.1:18080" {
		t.Fatalf("routes after a failed read = %v, want the previous alpha address", routes)
	}

	// A product that disappears from the listing must drop out even though an
	// address was remembered for it.
	client.products = []string{"alpha"}
	routes, err = loader.Reload()
	if err != nil {
		t.Fatalf("Reload() failed: %v", err)
	}
	if _, ok := routes["beta"]; ok || routes["alpha"] != "127.0.0.1:18080" {
		t.Fatalf("routes after a product was removed = %v", routes)
	}
}

// TestConsoleReverseProxyKeepsLastSnapshotOnReloadFailure pins that a failed
// periodic refresh keeps the last successful core list instead of
// answering an empty one.
func TestConsoleReverseProxyKeepsLastSnapshotOnReloadFailure(t *testing.T) {
	loader := &consoleScriptedLoader{routes: map[string]string{"alpha": "127.0.0.1:18080"}}
	r := NewReverseProxy(loader)
	t.Cleanup(func() { _ = r.Close() })

	consoleWaitFor(t, "the first published snapshot", func() bool { return r.GetProxy("alpha") != nil })

	loader.mu.Lock()
	loader.failures, loader.err = -1, errors.New("etcd list /codis3: context deadline exceeded")
	loader.mu.Unlock()
	// One explicit refresh stands in for the ticker firing; the 5s timer is
	// exercised by TestConsoleReverseProxyRefreshesInTheBackground.
	r.refresh()

	names := r.GetNames()
	if len(names) != 1 || names[0] != "alpha" {
		t.Fatalf("names after a failed reload = %v, want the previous [alpha]", names)
	}
	if p := r.GetProxy("alpha"); p == nil {
		t.Fatal("alpha route disappeared after a failed reload")
	}
}
