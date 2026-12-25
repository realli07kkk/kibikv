package compat_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/migration"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/topom"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

func TestClusterIdentitySurvivesRename(t *testing.T) {
	if models.MaxSlotNum != 1024 || models.CodisDir != "/codis3" || models.LockPath("a") != "/codis3/a/topom" ||
		models.ACLPath("a") != "/codis3/a/acl" || models.ProxyPath("a", "id") != "/codis3/a/proxy/proxy-id" ||
		models.SlotPath("a", 17) != "/codis3/a/slots/slot-0017" || models.GroupPath("a", 3) != "/codis3/a/group/group-0003" ||
		models.ProxyQPSLimitPath("a") != "/codis3/a/proxy_qps_limit" {
		t.Fatal("metadata key changed")
	}
	if consoleauth.CLI != "codis-admin" || consoleauth.HA != "codis-ha" || consoleauth.Proxy != "codis-proxy" || consoleauth.Header != "X-Codis-Console-Proof" {
		t.Fatal("service identities changed")
	}
	if rpc.NewXAuth("codis-demo") != "95b62887719520f17e312eaa76d28f2b" {
		t.Fatal("legacy XAuth changed")
	}
	for _, key := range []string{"foo{123456789}", "{123456789}:1", "123456789"} {
		// CRC32 IEEE("123456789") == 0xcbf43926
		if migration.CodisSlot(key) != 0x126 || proxy.Hash([]byte(key))%models.MaxSlotNum != 0x126 {
			t.Fatalf("slot changed for %q", key)
		}
	}
}

func TestProductAndConfigCompatibility(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.toml")
	for _, name := range []string{"", "codis-demo", "registered-tenant", "kibikv-demo"} {
		body := ""
		want := name
		if name == "" {
			want = "codis-demo"
		} else {
			body = "product_name = \"" + name + "\"\n"
		}
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		p, d := proxy.NewDefaultConfig(), topom.NewDefaultConfig()
		if err := p.LoadFromFile(path); err != nil {
			t.Fatal(err)
		}
		if err := d.LoadFromFile(path); err != nil {
			t.Fatal(err)
		}
		if p.ProductName != want || d.ProductName != want {
			t.Fatalf("input %q: proxy %q core %q", name, p.ProductName, d.ProductName)
		}
	}
	if !strings.Contains(proxy.DefaultConfig, `product_name = "kibikv-demo"`) || !strings.Contains(topom.DefaultConfig, `product_name = "kibikv-demo"`) {
		t.Fatal("new samples must specify the same product")
	}
	if err := os.WriteFile(path, []byte("codis_acl_enabled = true\ndata_migration_shake_bin = \"bin/codis-shake\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	p, d := proxy.NewDefaultConfig(), topom.NewDefaultConfig()
	if err := p.LoadFromFile(path); err != nil || !p.CodisACLEnabled {
		t.Fatal("ACL key", err)
	}
	if err := d.LoadFromFile(path); err != nil || d.DataMigrationShakeBin != "bin/codis-shake" || d.DataMigrationWorkspace != "/tmp/codis-data-migration" || d.RDBAnalysisWorkspace != "/tmp/codis-rdb-analysis" {
		t.Fatal("legacy workspace or binary changed", err)
	}
	b, err := json.Marshal(p)
	if err != nil || !strings.Contains(string(b), `"codis_acl_enabled":true`) {
		t.Fatal("ACL JSON changed", err)
	}
}

func TestClusterConfigAliases(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cluster.toml")
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, body := range []string{`cluster_name="Case"
cluster_auth="token"`, `cluster_name="Case"
product_name="Case"
cluster_auth="token"
product_auth="token"`} {
		write(body)
		a, b := topom.NewDefaultConfig(), proxy.NewDefaultConfig()
		if a.LoadStrict(path) != nil || b.LoadStrict(path) != nil || a.ProductName != "Case" || b.ProductName != "Case" || a.ProductAuth != "token" || b.ProductAuth != "token" {
			t.Fatal("alias read")
		}
		if strings.Contains(a.String(), "cluster_name =") || strings.Contains(b.String(), "cluster_auth =") {
			t.Fatal("changed legacy output")
		}
	}
	for _, body := range []string{`product_name="a"
cluster_name="b"`, `product_auth=""
cluster_auth="secret"`, `cluster_auth="secret"
product_auth="other"`, `cluster_auth="secret"
unknown=1`} {
		write(body)
		for _, err := range []error{topom.NewDefaultConfig().LoadStrict(path), proxy.NewDefaultConfig().LoadStrict(path)} {
			if err == nil || strings.Contains(err.Error(), "secret") {
				t.Fatal("ambiguous or leaking config")
			}
		}
	}
	write(`backup_restore_source_cluster="source"`)
	c := topom.NewDefaultConfig()
	if err := c.LoadStrict(path); err != nil || c.BackupRestoreSourceProduct != "source" {
		t.Fatal(err)
	}
	write(`backup_restore_source_cluster="new"
backup_restore_source_product="old"`)
	if c.LoadStrict(path) == nil {
		t.Fatal("ambiguous restore")
	}
}
