// Copyright 2016 CodisLabs. All Rights Reserved.
// Licensed under the MIT (MIT-LICENSE.txt) license.

package main

import (
	"strings"
	"testing"

	coordarg "github.com/realli07kkk/kibikv/cmd/internal/coordinator"
	"github.com/realli07kkk/kibikv/internal/compat"
)

// TestAdminShowLockRequiresProductAndBackend pins the two options --show-lock
// needs: a product and one explicit shared connection option.
func TestAdminShowLockRequiresProductAndBackend(t *testing.T) {
	cfg := parseAdminUsage(t, "--show-lock", "--product=demo", "--etcd-config=etcd.toml")
	if cfg.Command != "show-lock" {
		t.Fatalf("command = %q, want show-lock", cfg.Command)
	}
	adminMustEtcdConfig(t, cfg, "etcd.toml")

	tests := []struct {
		name string
		argv []string
		want string
	}{
		{"no product", []string{"--show-lock", "--etcd=http://127.0.0.1:2379"}, "option --product is required"},
		{"no backend", []string{"--show-lock", "--product=demo"}, "at least one of --etcd, --etcd-config is required"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := parseAdminUsageError(t, tt.argv...)
			if err == nil {
				t.Fatalf("argv %v: expected parse error", tt.argv)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("argv %v: error = %v, want %q", tt.argv, err, tt.want)
			}
		})
	}
}

// TestAdminRemoveLockRequiresRevisionConfirmAndProduct pins that the operator
// recovery command refuses to run without all three options.
func TestAdminRemoveLockRequiresRevisionConfirmAndProduct(t *testing.T) {
	cfg := parseAdminUsage(t, "--remove-lock", "--product=demo",
		"--expected-revision=417", "--confirm", "--etcd-config=etcd.toml")
	if cfg.Command != "remove-lock" {
		t.Fatalf("command = %q, want remove-lock", cfg.Command)
	}
	if !cfg.ExpectedRevision.Provided || cfg.ExpectedRevision.Value != 417 {
		t.Fatalf("expected revision = %d (provided %v), want 417", cfg.ExpectedRevision.Value, cfg.ExpectedRevision.Provided)
	}
	adminMustBool(t, adminBoolArg(cfg, "--confirm"), "--confirm", true)

	const wantAll = "option --remove-lock requires --product, --expected-revision and --confirm"
	tests := []struct {
		name string
		argv []string
		want string
	}{
		{"no revision", []string{"--remove-lock", "--product=demo", "--confirm", "--etcd=http://127.0.0.1:2379"}, wantAll},
		{"no confirm", []string{"--remove-lock", "--product=demo", "--expected-revision=417", "--etcd=http://127.0.0.1:2379"}, wantAll},
		{"no product", []string{"--remove-lock", "--expected-revision=417", "--confirm", "--etcd=http://127.0.0.1:2379"}, wantAll},
		{"zero revision", []string{"--remove-lock", "--product=demo", "--expected-revision=0", "--confirm", "--etcd=http://127.0.0.1:2379"}, "invalid --expected-revision: must be a positive integer"},
		{"negative revision", []string{"--remove-lock", "--product=demo", "--expected-revision=-417", "--confirm", "--etcd=http://127.0.0.1:2379"}, "invalid --expected-revision: must be a positive integer"},
		{"no backend", []string{"--remove-lock", "--product=demo", "--expected-revision=417", "--confirm"}, "at least one of --etcd, --etcd-config is required"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := parseAdminUsageError(t, tt.argv...)
			if err == nil {
				t.Fatalf("argv %v: expected parse error", tt.argv)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("argv %v: error = %v, want %q", tt.argv, err, tt.want)
			}
		})
	}
}

func TestAdminNativeCoreArgs(t *testing.T) {
	core := "--core=a:18080,b:18080"
	move := []string{"--move-slot", "--sid=0", "--gid-from=1", "--gid-to=2", "--record-epoch=4", "--confirm"}
	for i, bad := range []string{"--leadership", "--sid=-1", "--gid-from=2", "--gid-to=0", "--record-epoch=0", "--shutdown"} {
		for _, replacement := range []string{"", bad} {
			args := append([]string{core, "--cluster=orders"}, move[:i]...)
			if replacement != "" {
				args = append(args, replacement)
			}
			args = append(args, move[i+1:]...)
			if _, _, err := parseAdminArgs(args); err == nil {
				t.Fatal("accepted invalid move", args)
			}
		}
	}
	for _, argv := range [][]string{move, {"--tasks"}, {"--task-change=tasks.json"}, {"--task-audit"}, {"--task-check=aaaaaaaa-1234-7890-abcd-000000000001"}, {"--leadership"}, {"--step-down", "--confirm", "--record-epoch=10"}, {"--operation=aaaaaaaa-1234-7890-abcd-000000000001"}, {"--list-group"}, {"--create-group", "--gid=2"}} {
		cfg := parseAdminUsage(t, append([]string{core, "--cluster=orders"}, argv...)...)
		if cfg.Core.Value != "a:18080,b:18080/clusters/orders" {
			t.Fatal(cfg.Core.Value)
		}
	}
	for _, argv := range [][]string{{core, "--list-group"}, {core, "--cluster=orders", "--step-down", "--record-epoch=4"}, {core, "--cluster=orders", "--step-down", "--confirm"}, {core, "--cluster=orders", "--leadership", "--shutdown"}} {
		if _, _, err := parseAdminArgs(argv); err == nil {
			t.Fatal("accepted", argv)
		}
	}
}

// TestAdminConfigDumpV1IsGone pins that the removed zookeeper tree dump is no
// longer accepted.
func TestAdminConfigDumpV1IsGone(t *testing.T) {
	err := parseAdminUsageError(t, "--config-dump", "--product=p",
		"--etcd=http://127.0.0.1:2379", "-1")
	if err == nil {
		t.Fatal("-1 is still accepted by --config-dump")
	}
	if strings.Contains(adminUsage, "-1]") {
		t.Fatal("usage still documents --config-dump -1")
	}
	if strings.Contains(adminUsage, "/zk/codis") {
		t.Fatal("usage still documents the zookeeper tree")
	}
}

// TestAdminConfigConvertNeedsNoBackend pins that the file-only converter keeps
// working without any connection option.
func TestAdminConfigConvertNeedsNoBackend(t *testing.T) {
	cfg := parseAdminUsage(t, "--config-convert=/tmp/config.json")
	if cfg.Command != "config-convert" {
		t.Fatalf("command = %q, want config-convert", cfg.Command)
	}
	if cfg.CoordinatorArg.HasEndpoints || cfg.CoordinatorArg.HasConfigFile {
		t.Fatal("config-convert recorded a connection option")
	}
}

// TestAdminRemovedBackendsNameTheCommit pins that the removed coordinator
// options fail with the last supporting commit and never echo their values.
func TestAdminRemovedBackendsNameTheCommit(t *testing.T) {
	tests := [][]string{
		{"--show-lock", "--product=p", "--zookeeper=zk-host:2181"},
		{"--config-dump", "--product=p", "--filesystem=/tmp/codis"},
		{"--core-list", "--consul=consul-host:8500"},
		{"--show-lock", "--product=p", "--zookeeper=zk-host:2181", "--zookeeper-auth=user:zk-secret"},
		{"--core-list", "--consul=consul-host:8500", "--consul-auth=consul-secret"},
	}
	for _, argv := range tests {
		err := parseAdminUsageError(t, argv...)
		if err == nil {
			t.Fatalf("argv %v: expected parse error", argv)
		}
		if !strings.Contains(err.Error(), coordarg.DeprecatedCoordinatorSHA) {
			t.Fatalf("argv %v: error %q does not name the deprecated commit", argv, err)
		}
		for _, secret := range []string{"zk-host:2181", "consul-host:8500", "zk-secret", "consul-secret"} {
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("argv %v: error echoes the value: %q", argv, err)
			}
		}
	}
}

// TestAdminUsageDocumentsTheRecoveryFlow pins the two documented operator
// commands and that no removed flag or credential placeholder remains.
func TestAdminUsageDocumentsTheRecoveryFlow(t *testing.T) {
	for _, line := range []string{
		"kibikv-admin --etcd-config=etcd.toml --product=demo --show-lock",
		"kibikv-admin --etcd-config=etcd.toml --product=demo --remove-lock --expected-revision=417 --confirm",
	} {
		if !strings.Contains(adminUsage, line) {
			t.Fatalf("usage does not document %q", line)
		}
	}
	for _, removed := range []string{"--zookeeper", "--filesystem", "--consul", "--zookeeper-auth", "--consul-auth"} {
		if strings.Contains(adminUsage, removed) {
			t.Fatalf("usage still documents %s", removed)
		}
	}
	for _, secret := range []string{"USR:PWD", "password", "PASSWORD"} {
		if strings.Contains(adminUsage, secret) {
			t.Fatalf("usage contains a credential placeholder %q", secret)
		}
	}
}

func TestPreflightCredentialDiagnostic(t *testing.T) {
	cfg := parseAdminUsage(t, "--etcd-preflight", "--etcd=http://127.0.0.1:1")
	admin := &cmdAdmin{coordinator: cfg.CoordinatorArg}
	const current, legacy = "KIBIKV_ETCDCTL_USER", "CODIS_ETCDCTL_USER"
	t.Setenv(legacy, "invalid-legacy")
	for _, tc := range []struct{ value, want string }{{"", legacy}, {"invalid-current", current}} {
		t.Setenv(current, tc.value)
		_, err := admin.preflightEtcd(compat.NamedEnv(current, legacy))
		if err == nil || err.Error() != "invalid "+tc.want {
			t.Fatalf("unexpected diagnostic for %s", tc.want)
		}
	}
}

func TestAdminClusterAliasOffline(t *testing.T) {
	for _, flag := range []string{"--etcd-preflight", "--show-lock", "--config-dump", "--config-restore=file.json", "--deployment-preflight=development"} {
		args := []string{flag, "--etcd-config=etcd.toml", "--cluster=alpha", "--product=alpha"}
		if strings.HasPrefix(flag, "--deployment-") {
			args = append(args, "--core-config=core.toml")
		}
		cfg := parseAdminUsage(t, args...)
		if cfg.Product.Value != "alpha" {
			t.Fatal(flag)
		}
	}
	if _, _, err := parseAdminArgs([]string{"--cluster=alpha", "--product=beta", "--show-lock", "--etcd-config=etcd.toml"}); err == nil {
		t.Fatal("conflict")
	}
}

func TestSwitchMasterCompatibility(t *testing.T) {
	for _, flag := range []string{"--switch-master", "--step-down"} {
		common := []string{"--core=a:18080,b:18080", "--cluster=orders", flag}
		cfg := parseAdminUsage(t, append(common, "--record-epoch=42", "--confirm")...)
		if cfg.Command != "step-down" || !cfg.StepDown.Value || cfg.RecordEpoch.Value != 42 || !cfg.Confirm.Value {
			t.Fatal("invalid switch contract")
		}
		for _, bad := range [][]string{{"--confirm"}, {"--record-epoch=42"}, {"--record-epoch=0", "--confirm"}, {"--record-epoch=42", "--confirm", "--leadership"}} {
			if _, _, err := parseAdminArgs(append(common, bad...)); err == nil {
				t.Fatal("unsafe switch accepted", flag, bad)
			}
		}
	}
	if _, _, err := parseAdminArgs([]string{"--core=a:18080", "--cluster=orders", "--step-down", "--switch-master", "--record-epoch=3", "--confirm"}); err == nil {
		t.Fatal("duplicate switch")
	}
}
