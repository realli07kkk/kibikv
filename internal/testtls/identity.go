// Package testtls 只为回环测试生成一次性 CA 和叶证书，不使用外部文件。
package testtls

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type Pair struct{ CA, Cert, Key string }

func New(t testing.TB) Pair {
	t.Helper()
	return WithExpiry(t, time.Now().Add(time.Hour))
}

// WithExpiry 允许回归测试设置叶证书过期时间，不影响签发 CA 的有效期。
func WithExpiry(t testing.TB, expires time.Time) Pair {
	t.Helper()
	dir := t.TempDir()
	check := func(e error) {
		if e != nil {
			t.Fatal(e)
		}
	}
	save := func(file, kind string, data []byte) string {
		name := filepath.Join(dir, file)
		check(os.WriteFile(name, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: data}), 0600))
		return name
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	check(err)
	ca := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "KibiKV test CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageCertSign, IsCA: true, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, ca, ca, &key.PublicKey, key)
	check(err)
	caFile := save("ca.pem", "CERTIFICATE", der)
	leaf, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	check(err)
	cert := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "localhost"},
		NotBefore: ca.NotBefore, NotAfter: expires, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		DNSNames:    []string{"localhost"}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err = x509.CreateCertificate(rand.Reader, cert, ca, &leaf.PublicKey, key)
	check(err)
	secret, err := x509.MarshalPKCS8PrivateKey(leaf)
	check(err)
	return Pair{caFile, save("leaf.pem", "CERTIFICATE", der), save("leaf.key", "PRIVATE KEY", secret)}
}

func (p Pair) Configure(t testing.TB, mutual bool) {
	t.Helper()
	t.Setenv("CODIS_DASHBOARD_TLS_CA_FILE", p.CA)
	var cert, key string
	if mutual {
		cert, key = p.Cert, p.Key
	}
	t.Setenv("CODIS_DASHBOARD_TLS_CERT_FILE", cert)
	t.Setenv("CODIS_DASHBOARD_TLS_KEY_FILE", key)
}
