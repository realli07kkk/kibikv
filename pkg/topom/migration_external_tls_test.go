package topom

import (
	"bytes"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/realli07kkk/kibikv/internal/testtls"
	"github.com/realli07kkk/kibikv/pkg/migration"
)

func TestExternalMigrationTLS(t *testing.T) {
	c := NewDefaultConfig()
	c.DataMigrationWorkspace = t.TempDir()
	if c.DataMigrationExternalTLSCAFile != "" {
		t.Fatal("external TLS enabled by default")
	}
	ca := testtls.New(t)
	service := testtls.New(t)
	c.BackendTLSCAFile, c.BackendTLSCertFile, c.BackendTLSKeyFile = service.CA, service.Cert, service.Key
	c.DataMigrationExternalTLSCAFile = "system"
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	c.DataMigrationExternalTLSCAFile = filepath.Join(t.TempDir(), "missing.pem")
	if err := c.Validate(); err == nil || strings.Contains(err.Error(), c.DataMigrationExternalTLSCAFile) {
		t.Fatal("missing CA accepted or leaked")
	}
	c.DataMigrationExternalTLSCAFile = ca.CA
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(c.String(), ca.CA) || c.Redacted().DataMigrationExternalTLSCAFile != "" {
		t.Fatal("CA path leaked in config")
	}
	m := newDataMigrationManager(c, nil)
	t.Cleanup(m.Close)
	for _, kind := range []string{"standalone", "cluster", "codis"} {
		r := DataMigrationEndpointRequest{Kind: kind, Address: "node:6379", CodisScope: "manual", Shards: []DataMigrationShardRequest{{Address: "node:6379", SlotEnd: 1023}}}
		ep, err := m.resolveEndpoint("source", r, false)
		if err != nil || ep.TLS || ep.Trust != nil {
			t.Fatal("unexpected plaintext change", err)
		}
		r.TLS = true
		for _, target := range []bool{false, true} {
			ep, err = m.resolveEndpoint("endpoint", r, target)
			if err != nil || !ep.View().TLSVerify || ep.Trust.CA != ca.CA || ep.Trust.Cert != "" || ep.Trust.Key != "" {
				t.Fatal("unexpected external profile", kind, err)
			}
			b, _ := json.Marshal(ep.View())
			if bytes.Contains(b, []byte(ca.CA)) || !bytes.Contains(b, []byte(`"tls_verify":true`)) {
				t.Fatal("unexpected API view")
			}
			legacy, err := (&DataMigrationManager{}).resolveEndpoint("endpoint", r, target)
			if err != nil || !legacy.TLS || legacy.Trust != nil || legacy.View().TLSVerify {
				t.Fatal("legacy TLS changed", err)
			}
		}
	}
}

func TestValkeyExternalMigrationTLS(t *testing.T) {
	if testing.Short() {
		t.Skip("requires worker")
	}
	p := testtls.New(t)
	src, source := startBackendTLS(t, p, "--tls-auth-clients", "no")
	dst, target := startBackendTLS(t, p, "--tls-auth-clients", "no")
	src.do("SET", "protected", "value")
	bin := filepath.Join(t.TempDir(), "kibikv-shake")
	if b, err := exec.Command("go", "build", "-mod=readonly", "-o", bin, "../../cmd/shake").CombinedOutput(); err != nil {
		t.Fatalf("worker: %s %v", b, err)
	}
	manager := func(ca string) *DataMigrationManager {
		c := NewDefaultConfig()
		c.DataMigrationWorkspace, c.DataMigrationShakeBin, c.DataMigrationExternalTLSCAFile = t.TempDir(), bin, ca
		m := newDataMigrationManager(c, nil)
		m.pollInterval = 50 * time.Millisecond
		t.Cleanup(m.Close)
		return m
	}
	req := &DataMigrationCreateRequest{Name: "external", Mode: "scan", Source: standaloneEndpoint(source), Target: standaloneEndpoint(target)}
	req.Source.TLS, req.Target.TLS = true, true
	wrong := manager(testtls.New(t).CA)
	if result, err := wrong.precheck(t.Context(), req); err != nil || result.State != "failed" {
		t.Fatalf("wrong CA: %+v, %v", result, err)
	}
	if dst.do("DBSIZE") != int64(0) {
		t.Fatal("readonly check changed data")
	}
	m := manager(p.CA)
	if result, err := m.precheck(t.Context(), req); err != nil || result.State != "passed" || slices.Contains(result.Warnings, "tls") {
		t.Fatalf("preflight: %+v, %v", result, err)
	}
	j, err := m.Create(req)
	if err != nil {
		t.Fatal(err)
	}
	j = waitForDataMigrationState(t, m, j.ID, true)
	if j.State != DataMigrationStateSucceeded || !j.Source.TLSVerify || !j.Target.TLSVerify || dst.get("protected") != "value" {
		t.Fatalf("transfer: %s %s %s", j.State, j.Error, j.ConsoleTail)
	}
	if _, err = m.verification(j.ID, "start", migration.CheckOptions{}); err != nil {
		t.Fatal(err)
	}
	waitMigrationCheck(t, func() bool {
		v, e := m.verification(j.ID, "get", migration.CheckOptions{})
		if e != nil {
			t.Fatal(e)
		}
		if v.State == "running" {
			return false
		}
		if v.State != "equal" || slices.Contains(v.Warnings, "tls") {
			t.Fatalf("verify: %+v", v)
		}
		return true
	})
}
