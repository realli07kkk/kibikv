// Package tlsconfig 管理 KibiKV 监听、管理请求和后端连接使用的 TLS 配置。
package tlsconfig

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"time"

	"github.com/realli07kkk/kibikv/internal/compat"
)

// Files 是进程启动时读取的一套证书。禁止在配置 API 返回私钥位置。
type Files struct {
	CertFile     string `toml:"tls_cert_file" json:"-"`
	KeyFile      string `toml:"tls_key_file" json:"-"`
	ClientCAFile string `toml:"tls_client_ca_file" json:"-"`
}

type Status struct {
	Mutual      bool   `json:"mutual"`
	ExpiresAt   int64  `json:"expires_at_ms"`
	Fingerprint string `json:"sha256"`
}

func (f Files) Enabled() bool { return f != (Files{}) }
func (f Files) Validate() error {
	if f.Enabled() && (f.CertFile == "" || f.KeyFile == "") {
		return fmt.Errorf("TLS requires both certificate and private key")
	}
	return nil
}

func loadPair(cert, key string) (tls.Certificate, error) {
	fi, err := os.Stat(key)
	if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0077 != 0 {
		return tls.Certificate{}, fmt.Errorf("TLS private key requires a private regular file")
	}
	pair, err := tls.LoadX509KeyPair(cert, key)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("invalid TLS key pair: %w", err)
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	now := time.Now()
	if err != nil || now.Before(leaf.NotBefore) || !now.Before(leaf.NotAfter) {
		return tls.Certificate{}, fmt.Errorf("TLS leaf certificate not valid at current time")
	}
	pair.Leaf = leaf
	return pair, nil
}
func pool(file string) (*x509.CertPool, error) {
	return trustPool(file, nil)
}
func trustPool(file string, digest *string) (*x509.CertPool, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("cannot read TLS CA bundle: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(data) {
		return nil, fmt.Errorf("invalid TLS CA bundle")
	}
	if digest != nil {
		sum := sha256.Sum256(data)
		*digest = hex.EncodeToString(sum[:])
	}
	return roots, nil
}

func (f Files) Server() (*tls.Config, *Status, error) {
	if !f.Enabled() {
		return nil, nil, nil
	}
	if err := f.Validate(); err != nil {
		return nil, nil, err
	}
	pair, err := loadPair(f.CertFile, f.KeyFile)
	if err != nil {
		return nil, nil, err
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{pair}}
	if f.ClientCAFile != "" {
		cfg.ClientCAs, err = pool(f.ClientCAFile)
		if err != nil {
			return nil, nil, err
		}
		cfg.ClientAuth = tls.RequireAndVerifyClientCert
	}
	sum := sha256.Sum256(pair.Leaf.Raw)
	return cfg, &Status{Mutual: f.ClientCAFile != "", ExpiresAt: pair.Leaf.NotAfter.UnixMilli(), Fingerprint: hex.EncodeToString(sum[:])}, nil
}

func Listener(l net.Listener, cfg *tls.Config) net.Listener {
	if cfg == nil {
		return l
	}
	return tls.NewListener(l, cfg)
}

const (
	CoreTLSKeyEnv      = "KIBIKV_CORE_TLS_KEY_FILE"
	DashboardTLSKeyEnv = "KIBIKV_DASHBOARD_TLS_KEY_FILE"
	DashboardKeyEnv    = "CODIS_DASHBOARD_TLS_KEY_FILE"
)

// CoreClient 仅作用于到 Core 的链路。保留正常主机名校验。
// CA 指定 system 时使用系统信任根，其他情况只信任指定 PEM。
func CoreClient() (*tls.Config, error) {
	root := compat.CoreEnv("TLS_CA_FILE")
	cert, key := compat.CoreEnv("TLS_CERT_FILE"), compat.CoreEnv("TLS_KEY_FILE")
	return clientConfig("Core", root, cert, key)
}

// Deprecated: use CoreClient.
func DashboardClient() (*tls.Config, error) { return CoreClient() }

// ProxyAdminClient 与 Core 的信任根、身份和传输配置独立，管理端仅开放双向 TLS。
func ProxyAdminClient() (*tls.Config, error) {
	root, cert, key := os.Getenv("KIBIKV_PROXY_ADMIN_TLS_CA_FILE"), os.Getenv("KIBIKV_PROXY_ADMIN_TLS_CERT_FILE"), os.Getenv("KIBIKV_PROXY_ADMIN_TLS_KEY_FILE")
	if (root != "" || cert != "" || key != "") && (root == "" || cert == "" || key == "") {
		return nil, fmt.Errorf("proxy admin TLS requires a CA, client certificate and private key")
	}
	return clientConfig("Proxy admin", root, cert, key)
}

// ProxyClient 使用集群清单指定的信任域，不回退到进程环境。
func ProxyClient(ca, cert, key string) (*tls.Config, error) {
	return clientConfig("Proxy admin", ca, cert, key)
}

func clientConfig(name, root, cert, key string) (*tls.Config, error) {
	return readClientConfig(name, root, cert, key, nil)
}

func readClientConfig(name, root, cert, key string, digest *string) (*tls.Config, error) {
	if root == "" && cert == "" && key == "" {
		return nil, nil
	}
	if root == "" || (cert == "") != (key == "") {
		return nil, fmt.Errorf("%s TLS requires a CA or system and an optional complete client key pair", name)
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if root != "system" {
		p, err := trustPool(root, digest)
		if err != nil {
			return nil, err
		}
		cfg.RootCAs = p
	}
	if cert != "" {
		pair, err := loadPair(cert, key)
		if err != nil {
			return nil, err
		}
		cfg.Certificates = []tls.Certificate{pair}
	}
	return cfg, nil
}
