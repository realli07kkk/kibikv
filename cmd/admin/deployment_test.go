package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/internal/testtls"
	"github.com/realli07kkk/kibikv/pkg/consoleauth"
)

func TestDeploymentPreflightArgs(t *testing.T) {
	for _, args := range [][]string{
		{"--deployment-preflight=prod", "--proxy-config=c"},
		{"--deployment-preflight=production"},
		{"--deployment-preflight=staging", "--proxy-config=a", "--dashboard-config=b"},
		{"--deployment-preflight=production", "--proxy-config=a", "--force"},
		{"--deployment-preflight=production", "--proxy-config=a", "--admin-cidr=0.0.0.0/0"},
		{"--deployment-preflight=development", "--proxy-config=a", "--admin-cidr=bad"},
		{"--deployment-preflight=development", "--proxy-config=a", "--proxy=127.0.0.1:1", "--shutdown"},
		{"--deployment-preflight=development", "--dashboard-config=a", "--config-restore=x", "--confirm"},
		{"--deployment-preflight=staging", "--dashboard-config=a", "--etcd-preflight"},
		{"--proxy-config=a", "--config-convert=b"},
	} {
		if parseAdminUsageError(t, args...) == nil {
			t.Fatalf("接受冲突参数 %q", args)
		}
	}
}

func cleanDeploymentEnv(t *testing.T) {
	t.Helper()
	for _, prefix := range []string{"KIBIKV_DASHBOARD_", "CODIS_DASHBOARD_", "KIBIKV_PROXY_ADMIN_"} {
		for _, field := range []string{"KEY_FILE", "TLS_CA_FILE", "TLS_CERT_FILE", "TLS_KEY_FILE"} {
			t.Setenv(prefix+field, "")
		}
	}
}

func deploymentFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "private-source.toml")
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func checkDeployment(t *testing.T, pass bool, profile string, args ...string) map[string]string {
	t.Helper()
	c := parseAdminUsage(t, append([]string{"--deployment-preflight=" + profile}, args...)...)
	var out bytes.Buffer
	rc := runDeploymentPreflight(c, &out)
	var report deploymentReport
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if (rc == 0) != pass || report.Passed != pass || report.Profile != profile || strings.Contains(out.String(), "private-") {
		t.Fatalf("预检或脱敏错误 rc=%d %s", rc, out.String())
	}
	checks := map[string]string{}
	for _, finding := range report.Findings {
		checks[finding.Check] = finding.Level
	}
	return checks
}

func TestDeploymentPreflightSamples(t *testing.T) {
	cleanDeploymentEnv(t)
	for _, role := range []string{"proxy", "dashboard"} {
		file := "--" + role + "-config=../../config/" + role + ".toml"
		for _, level := range []string{development, staging, production} {
			want := "error"
			if level == development {
				want = "warning"
			}
			findings := checkDeployment(t, level == development, level, file)
			for _, key := range []string{"admin_addr", "product_auth", "tls", "backend_tls"} {
				if findings[key] != want {
					t.Fatal(role, level, key, findings)
				}
			}
		}
	}
	for _, invalid := range []string{"product_auth=\"private-invalid", "proxy_max_clients=\"private-invalid\"", "private-field=1"} {
		if checkDeployment(t, false, production, "--proxy-config="+deploymentFile(t, invalid))["config"] != "error" {
			t.Fatal("错误配置未拦截")
		}
	}
	checkDeployment(t, true, development, "--proxy-config="+deploymentFile(t, "extra_legacy_key=1"))
}

func deploymentCredentials(t *testing.T) (testtls.Pair, string, string) {
	t.Helper()
	cleanDeploymentEnv(t)
	pair := testtls.New(t)
	key := filepath.Join(t.TempDir(), "private-gateway.key")
	root := consoleauth.NewKey()
	if err := root.Save(key); err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(t.TempDir(), "private-proxy.key")
	if err := root.Derive(consoleauth.Proxy).Save(child); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KIBIKV_DASHBOARD_KEY_FILE", child)
	t.Setenv("KIBIKV_DASHBOARD_TLS_CA_FILE", pair.CA)
	t.Setenv("KIBIKV_PROXY_ADMIN_TLS_CA_FILE", pair.CA)
	t.Setenv("KIBIKV_PROXY_ADMIN_TLS_CERT_FILE", pair.Cert)
	t.Setenv("KIBIKV_PROXY_ADMIN_TLS_KEY_FILE", pair.Key)
	common := fmt.Sprintf(`product_name = "orders"
product_auth = "private-product-pass"
admin_addr = "127.0.0.1:11080"
backend_tls_ca_file = %q
tls_cert_file = %q
tls_key_file = %q
`, pair.CA, pair.Cert, pair.Key)
	return pair, key, common
}

func TestDeploymentPreflightProxy(t *testing.T) {
	_, _, common := deploymentCredentials(t)
	mgmt := testtls.New(t)
	base := common + fmt.Sprintf(`admin_tls_client_ca_file = %q
admin_tls_cert_file = %q
admin_tls_key_file = %q
`, mgmt.CA, mgmt.Cert, mgmt.Key)
	secured := base + "session_auth = \"private-client\"\n"
	valid := "--proxy-config=" + deploymentFile(t, secured)
	checkDeployment(t, true, production, valid, "--admin-cidr=127.0.0.0/8", "--product=orders")
	unused := "--etcd-config=" + filepath.Join(t.TempDir(), "missing.toml")
	checkDeployment(t, true, production, valid, unused)
	for _, args := range [][]string{
		{valid, unused, "--etcd=https://etcd.invalid:2379"},
		{"--proxy-config=" + deploymentFile(t, secured+"etcd_register_online=true"), unused},
	} {
		if checkDeployment(t, false, production, args...)["etcd.config"] != "error" {
			t.Fatal("注册或发现应检查实际连接文件")
		}
	}
	checkDeployment(t, true, production, "--proxy-config="+deploymentFile(t, base+fmt.Sprintf("tls_client_ca_file=%q", mgmt.CA)))
	legacy := "--proxy-config=" + deploymentFile(t, strings.Replace(secured, "product_name = \"orders\"", "", 1))
	checkDeployment(t, false, production, legacy)
	checkDeployment(t, true, production, legacy, "--product=codis-demo")
	for _, tc := range []struct{ body, name string }{
		{base + "codis_acl_enabled = true", "client_identity"},
		{base + fmt.Sprintf("tls_client_ca_file=%q\nsession_auth=\"test\"", mgmt.CA), "client_identity"},
		{secured + "codis_acl_enabled = true", "acl_backend_max_connections"},
		{base + "session_auth = \"private-product-pass\"", "session_auth"},
		{secured + "etcd_register_online = true", "etcd.tls"},
		{strings.Replace(secured, "127.0.0.1", "[::]", 1), "admin_addr"},
		{strings.Replace(secured, "127.0.0.1", "198.51.100.1", 1), "admin_addr"},
		{secured + "backend_recv_timeout = \"0\"", "timeouts"},
		{secured + "proxy_pipeline_bytes = \"0\"", "pipeline_bytes"},
	} {
		findings := checkDeployment(t, false, production, "--proxy-config="+deploymentFile(t, tc.body))
		if findings[tc.name] != "error" {
			t.Fatal(tc.name, findings)
		}
	}
	checkDeployment(t, false, staging, valid, "--admin-cidr=10.0.0.0/8")
	checkDeployment(t, false, staging, valid, "--product=other")
	if err := os.Chmod(strings.TrimPrefix(valid, "--proxy-config="), 0644); err != nil {
		t.Fatal(err)
	}
	if checkDeployment(t, false, production, valid)["config.permissions"] != "error" {
		t.Fatal("未拒绝宽松权限")
	}
	if err := os.Chmod(mgmt.Key, 0644); err != nil {
		t.Fatal(err)
	}
	if checkDeployment(t, false, staging, "--proxy-config="+deploymentFile(t, secured))["admin_tls"] != "error" {
		t.Fatal("未拒绝宽松私钥权限")
	}
	expired := testtls.WithExpiry(t, time.Now().Add(-time.Minute))
	invalid := strings.Replace(strings.Replace(secured, mgmt.Cert, expired.Cert, 1), mgmt.Key, expired.Key, 1)
	if checkDeployment(t, false, development, "--proxy-config="+deploymentFile(t, invalid))["admin_tls"] != "error" {
		t.Fatal("未拒绝过期证书")
	}
}

func TestDeploymentPreflightDashboard(t *testing.T) {
	pair, key, common := deploymentCredentials(t)
	base := common + fmt.Sprintf("console_gateway_key_file=%q\ndata_migration_enabled=false\n", key)
	etcd := "--etcd-config=" + deploymentFile(t, fmt.Sprintf("endpoints=[\"https://etcd.invalid:2379\"]\nca_file=%q\ncert_file=%q\nkey_file=%q\n", pair.CA, pair.Cert, pair.Key))
	src, dest := t.TempDir(), t.TempDir()
	if err := os.Chmod(dest, 0700); err != nil {
		t.Fatal(err)
	}
	configured := base + fmt.Sprintf("backup_enabled=true\nbackup_directory=%q\nbackup_source_directory=%q\nbackup_interval=\"24h\"\n", dest, src)
	valid := "--dashboard-config=" + deploymentFile(t, configured)
	checkDeployment(t, true, production, valid, etcd)
	s3 := deploymentFile(t, `{"endpoint":"https://storage.invalid","bucket":"orders","region":"local","access_key_id":"private-test","secret_access_key":"private-value"}`)
	withS3 := "--dashboard-config=" + deploymentFile(t, configured+fmt.Sprintf("backup_s3_config_file=%q\n", s3))
	checkDeployment(t, true, production, withS3, etcd)
	if err := os.Chmod(s3, 0644); err != nil {
		t.Fatal(err)
	}
	if got := checkDeployment(t, false, production, withS3, etcd); got["backup_s3_config_file"] != "error" {
		t.Fatal(got)
	}
	worker := filepath.Join(t.TempDir(), "kibikv-shake")
	if err := os.WriteFile(worker, []byte("#!/bin/sh\nexit 99\n"), 0700); err != nil {
		t.Fatal(err)
	}
	jobs := strings.Replace(configured, "data_migration_enabled=false", "data_migration_enabled=true", 1)
	jobs += fmt.Sprintf("data_migration_workspace=%q\ndata_migration_shake_bin=%q\n", filepath.Dir(worker), worker)
	if err := os.Chmod(filepath.Dir(worker), 0700); err != nil {
		t.Fatal(err)
	}
	checkDeployment(t, true, production, "--dashboard-config="+deploymentFile(t, jobs), etcd)
	if err := os.Rename(worker, filepath.Join(filepath.Dir(worker), "codis-shake")); err != nil {
		t.Fatal(err)
	}
	checkDeployment(t, true, production, "--dashboard-config="+deploymentFile(t, jobs), etcd)
	checkDeployment(t, false, production, valid, etcd, "--etcd=http://etcd.invalid:2379")
	if checkDeployment(t, true, staging, "--dashboard-config="+deploymentFile(t, base), etcd)["backup_enabled"] != "warning" {
		t.Fatal("预发未提醒备份")
	}
	for _, tc := range []struct{ body, name string }{
		{base, "backup_enabled"},
		{strings.Replace(configured, "24h", "0", 1), "backup_interval"},
		{strings.Replace(configured, src, "", 1), "backup_source"},
		{configured + "backup_s3_config_file=\"/private-missing\"", "backup_s3_config_file"},
		{configured + "history_enabled=true", "history_directory"},
		{configured + "pitr_enabled=true", "pitr_redis_check_aof_bin"},
		{strings.Replace(configured, "data_migration_enabled=false", "", 1), "data_migration_workspace.default"},
		{strings.Replace(jobs, worker, worker+"-missing", 1), "data_migration_shake_bin"},
		{configured + "backup_retention_days=0", "config"},
		{configured + "backup_allow_legacy_download=true", "backup_allow_legacy_download"},
	} {
		if issues := checkDeployment(t, false, production, "--dashboard-config="+deploymentFile(t, tc.body), etcd); issues[tc.name] != "error" {
			t.Fatal(tc.name, issues)
		}
	}
	if err := os.Chmod(dest, 0755); err != nil {
		t.Fatal(err)
	}
	if checkDeployment(t, false, production, valid, etcd)["backup_directory"] != "error" {
		t.Fatal("未拒绝非私有归档目录")
	}
}

func TestDeploymentPreflightEtcdFiles(t *testing.T) {
	pair, key, common := deploymentCredentials(t)
	cfg := "--dashboard-config=" + deploymentFile(t, common+fmt.Sprintf("console_gateway_key_file=%q\n", key))
	dir := filepath.Dir(pair.Key)
	path := filepath.Join(dir, "etcd.toml")
	leaf, err := filepath.Rel(dir, pair.Cert)
	if err != nil {
		t.Fatal(err)
	}
	files := fmt.Sprintf("endpoints=[\"https://unreachable.invalid:2379\"]\ncert_file=%q\nkey_file=%q\n", leaf, filepath.Base(pair.Key))
	if err := os.WriteFile(path, []byte(files), 0600); err != nil {
		t.Fatal(err)
	}
	checkDeployment(t, true, staging, cfg, "--etcd-config="+path)
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if got := checkDeployment(t, false, staging, cfg, "--etcd-config="+path); got["etcd.permissions"] != "error" {
		t.Fatal(got)
	}
	if err := os.Symlink(path, path+".link"); err != nil {
		t.Fatal(err)
	}
	if got := checkDeployment(t, false, staging, cfg, "--etcd-config="+path+".link"); got["etcd.config"] != "error" {
		t.Fatal(got)
	}
}

func TestDeploymentOfflineCLI(t *testing.T) {
	if mode := os.Getenv("KIBIKV_TEST_PREFLIGHT_CHILD"); mode != "" {
		os.Args = []string{"kibikv-admin", "--deployment-preflight=" + mode, "--proxy-config=../../config/proxy.toml"}
		main()
		t.Fatal("预检没有退出")
	}
	cleanDeploymentEnv(t)
	t.Setenv("KIBIKV_OTEL_ENABLED", "invalid")
	for _, mode := range []string{development, production} {
		t.Setenv("KIBIKV_TEST_PREFLIGHT_CHILD", mode)
		cmd := exec.Command(os.Args[0], "-test.run=^TestDeploymentOfflineCLI$")
		out, err := cmd.CombinedOutput()
		var report deploymentReport
		if json.Unmarshal(out, &report) != nil || report.Profile != mode || report.Component != "proxy" {
			t.Fatalf("预检输出无效，可能初始化了遥测 %v %q", err, out)
		}
		want := 0
		if mode == production {
			want = 1
		}
		if cmd.ProcessState.ExitCode() != want || report.Passed != (want == 0) {
			t.Fatalf("档位 %s 退出码 %d", mode, cmd.ProcessState.ExitCode())
		}
	}
}
