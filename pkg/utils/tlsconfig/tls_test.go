package tlsconfig

import (
	"crypto/tls"
	"os"
	"testing"

	"github.com/realli07kkk/kibikv/internal/testtls"
)

func TestTLSFiles(t *testing.T) {
	p := testtls.New(t)
	other := testtls.New(t)
	f := Files{p.Cert, p.Key, p.CA}
	cfg, status, e := f.Server()
	if e != nil || cfg.MinVersion != tls.VersionTLS12 || cfg.ClientAuth != tls.RequireAndVerifyClientCert || status == nil || !status.Mutual || len(status.Fingerprint) != 64 || status.ExpiresAt == 0 {
		t.Fatal(status, e)
	}
	if cfg, s, e := (Files{}).Server(); e != nil || cfg != nil || s != nil {
		t.Fatal("default TLS unexpectedly enabled")
	}
	for _, bad := range []Files{{CertFile: p.Cert}, {KeyFile: p.Key}, {ClientCAFile: p.CA}, {p.Cert, other.Key, ""}, {p.Cert, p.Key, p.Key}} {
		if _, _, e := bad.Server(); e == nil {
			t.Fatal("invalid configuration accepted")
		}
	}
	p.Configure(t, true)
	if cfg, e := CoreClient(); e != nil || cfg.InsecureSkipVerify || cfg.RootCAs == nil || len(cfg.Certificates) != 1 {
		t.Fatal("client config", e)
	}
	t.Setenv("CODIS_DASHBOARD_TLS_CERT_FILE", "")
	if _, e := CoreClient(); e == nil {
		t.Fatal("partial core identity")
	}
	t.Setenv(DashboardKeyEnv, "")
	t.Setenv(DashboardTLSKeyEnv, "")
	t.Setenv(CoreTLSKeyEnv, "")
	t.Setenv("CODIS_DASHBOARD_TLS_CA_FILE", "system")
	if cfg, e := CoreClient(); e != nil || cfg == nil || cfg.InsecureSkipVerify || cfg.RootCAs != nil {
		t.Fatal("system roots")
	}
	if e := os.Chmod(p.Key, 0644); e != nil {
		t.Fatal(e)
	}
	if _, _, e := f.Server(); e == nil {
		t.Fatal("public key file mode")
	}
}

func TestCoreClientUsesNewNames(t *testing.T) {
	p := testtls.New(t)
	for name, v := range map[string]string{"CA": p.CA, "CERT": p.Cert, "KEY": p.Key} {
		t.Setenv("KIBIKV_CORE_TLS_"+name+"_FILE", v)
		t.Setenv("CODIS_DASHBOARD_TLS_"+name+"_FILE", "/absent")
	}
	if cfg, e := CoreClient(); e != nil || cfg == nil || cfg.RootCAs == nil || len(cfg.Certificates) != 1 || cfg.InsecureSkipVerify {
		t.Fatal("client identity", e)
	}
}
