package cluster

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net/http"
	"os"
	"time"
)

// ClientTLS 分开校验业务端、后端和两个管理端的信任链，禁止握手失败后转明文。
func ClientTLS(ca, cert, key string) (*tls.Config, error) {
	if ca == "" && cert == "" && key == "" {
		return nil, nil
	}
	if ca == "" || (cert == "") != (key == "") {
		return nil, fmt.Errorf("TLS requires a CA file or system, and either both or neither client cert and key")
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if ca != "system" {
		data, err := os.ReadFile(ca)
		if err != nil {
			return nil, err
		}
		cfg.RootCAs = x509.NewCertPool()
		if !cfg.RootCAs.AppendCertsFromPEM(data) {
			return nil, fmt.Errorf("no CA certificate in %s", ca)
		}
	}
	if cert != "" {
		pair, err := tls.LoadX509KeyPair(cert, key)
		if err != nil {
			return nil, err
		}
		cfg.Certificates = []tls.Certificate{pair}
	}
	return cfg, nil
}

func managementClient(cfg *tls.Config) *http.Client {
	return &http.Client{
		Timeout:       15 * time.Second,
		Transport:     &http.Transport{TLSClientConfig: cfg, IdleConnTimeout: 30 * time.Second},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func (c *Control) ConfigureTLS() error {
	load := func(prefix string) (*tls.Config, error) {
		value := func(suffix string) string {
			v := os.Getenv("KIBIKV_" + prefix + "_TLS_" + suffix + "_FILE")
			if v == "" && prefix == "CORE" {
				v = os.Getenv("KIBIKV_DASHBOARD_TLS_" + suffix + "_FILE")
				if v == "" {
					v = os.Getenv("CODIS_DASHBOARD_TLS_" + suffix + "_FILE")
				}
			}
			return v
		}
		return ClientTLS(value("CA"), value("CERT"), value("KEY"))
	}
	if c.Spec.Core != nil {
		cfg, err := load("CORE")
		if err != nil {
			return fmt.Errorf("core TLS: %w", err)
		}
		if cfg != nil {
			c.HTTP = managementClient(cfg)
			c.coreScheme = "https"
		}
	}
	if len(c.Spec.Proxies) > 0 {
		cfg, err := load("PROXY_ADMIN")
		if err != nil {
			return fmt.Errorf("proxy admin TLS: %w", err)
		}
		if cfg != nil {
			if len(cfg.Certificates) == 0 {
				return fmt.Errorf("proxy admin TLS requires a client certificate and key")
			}
			c.ProxyHTTP = managementClient(cfg)
			c.proxyScheme = "https"
		}
	}
	return nil
}
