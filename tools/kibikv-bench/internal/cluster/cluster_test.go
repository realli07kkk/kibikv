package cluster

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestProxyOnlineArgsMatchSetupCluster(t *testing.T) {
	const core = "--core=127.0.0.1:18080"
	const endpoints = "--etcd=http://localhost:2379,http://localhost:2381"
	for _, tc := range []struct {
		name string
		args []string
		want []string
	}{
		{"legacy", nil, []string{core, "--etcd-config", "options.toml"}},
		{"config", []string{"--etcd-config", "options.toml"}, []string{core, "--etcd-config", "options.toml"}},
		{"explicit", []string{"--etcd-config", "options.toml", endpoints}, []string{"--etcd-config", "options.toml", endpoints}},
		{"different-config", []string{"--etcd-config", "other.toml"}, nil},
		{"different-endpoints", []string{"--etcd-config", "options.toml", "--etcd=http://localhost:9999"}, nil},
		{"unexpected-option", []string{"--etcd-config", "options.toml", "--fillslots=other"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var spec Spec
			if err := json.Unmarshal([]byte(`{"core":{"port":18080},"features":{"proxy_online":true},
				"coordinator":{"config_file":"options.toml","endpoints":["http://localhost:2379","http://localhost:2381"]}}`), &spec); err != nil {
				t.Fatal(err)
			}
			spec.Coordinator.ConnectionArgs = tc.args
			got, err := spec.proxyOnlineArgs()
			if !spec.Features.ProxyOnline || (err != nil) != (tc.want == nil) || !slices.Equal(got, tc.want) {
				t.Fatalf("proxy startup arguments = %v, err=%v, want %v", got, err, tc.want)
			}
		})
	}
}

func TestLoadClusterAndTOMLRewrite(t *testing.T) {
	dir := t.TempDir()
	clusterFile := filepath.Join(dir, "cluster.json")
	content := `{
  "status": "ready",
  "product": "codis-demo",
  "bin_dir": "/tmp/codis/bin",
  "core": {"addr": "0.0.0.0:18080", "port": 18080},
  "groups": [
    {"gid": 1, "servers": [{"addr": "127.0.0.1:6379", "role": "master"}, {"addr": "127.0.0.1:6380", "role": "replica"}]},
    {"gid": 2, "servers": [{"addr": "127.0.0.1:6381", "role": "master"}]}
  ],
  "proxies": [
    {"index": 0, "addr": "0.0.0.0:19000", "admin_addr": "0.0.0.0:11080", "pid": 12345}
  ]
}`
	if err := os.WriteFile(clusterFile, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	spec, err := Load(clusterFile)
	if err != nil {
		t.Fatal(err)
	}
	if spec.XAuth != XAuthFor("codis-demo") || len(spec.XAuth) != 32 {
		t.Fatalf("unexpected xauth: %q", spec.XAuth)
	}
	masters := spec.GroupMasters()
	if len(masters) != 2 || masters[0].Addr != "127.0.0.1:6379" || masters[1].Addr != "127.0.0.1:6381" {
		t.Fatalf("unexpected masters: %+v", masters)
	}
	if got := spec.Proxies[0].ConnectAddr(); got != "127.0.0.1:19000" {
		t.Fatalf("ConnectAddr=%q want 127.0.0.1:19000", got)
	}

	tomlPath := filepath.Join(dir, "proxy.toml")
	if err := os.WriteFile(tomlPath, []byte("hot_key_cache_enabled = false\nproduct_name = \"codis-demo\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := RewriteTOML(tomlPath, map[string]any{
		"hot_key_cache_enabled": true,
		"hot_key_cache_keys":    []string{"k1", "k2"},
	}); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(tomlPath)
	txt := string(raw)
	if !strings.Contains(txt, "hot_key_cache_enabled = true") || !strings.Contains(txt, `hot_key_cache_keys = ["k1", "k2"]`) {
		t.Fatalf("unexpected rewritten TOML:\n%s", txt)
	}
}

func TestMirrorTargetRejectsStaleBinary(t *testing.T) {
	dir := t.TempDir()
	script := "#!/bin/sh\nif [ \"$1\" = --version ]; then echo 'Other server v=9.2.2'; fi\n"
	if err := os.WriteFile(filepath.Join(dir, "codis-server"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := StartMirrorTarget(dir, dir); err == nil || !strings.Contains(err.Error(), "Valkey 9.2.2") {
		t.Fatalf("旧引擎未被预检拒绝: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "mirror-target")); !os.IsNotExist(err) {
		t.Fatalf("预检失败不应创建压测目标目录")
	}
}

func TestLoadLegacyCore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cluster.json")
	if err := os.WriteFile(path, []byte(`{"dashboard":{"addr":"localhost:18080"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := Load(path)
	if err != nil || s.Core == nil || s.Core.Addr != "localhost:18080" || s.Raw["dashboard"] == nil || s.Raw["core"] != nil {
		t.Fatal(s, err)
	}
}
