package migration

import (
	"encoding/json"
	"fmt"
	"path/filepath"

	"github.com/realli07kkk/kibikv/pkg/shake/client"
	"github.com/realli07kkk/kibikv/pkg/utils/tlsconfig"
)

// EndpointTLS 仅写入工作进程的私有 spec，控制台请求不允许指定这些路径。
type EndpointTLS struct {
	CA   string `json:"ca_file"`
	Cert string `json:"cert_file,omitempty"`
	Key  string `json:"key_file,omitempty"`
}

func NewEndpointTLS(ca, cert, key string) (*EndpointTLS, error) {
	t := &EndpointTLS{ca, cert, key}
	for _, file := range []*string{&t.CA, &t.Cert, &t.Key} {
		if *file == "" || file == &t.CA && *file == "system" {
			continue
		}
		full, e := filepath.Abs(*file)
		if e != nil {
			return nil, fmt.Errorf("cannot resolve migration TLS files")
		}
		*file = full
	}
	if !t.valid() {
		return nil, fmt.Errorf("invalid migration TLS files")
	}
	return t, nil
}
func (t EndpointTLS) peer() tlsconfig.Peer { return tlsconfig.NewPeer(t.CA, t.Cert, t.Key) }
func (t EndpointTLS) valid() bool {
	return (t.CA == "system" || filepath.IsAbs(t.CA)) && (t.Cert == "" && t.Key == "" || filepath.IsAbs(t.Cert) && filepath.IsAbs(t.Key)) && t.peer().Validate() == nil
}
func (e Endpoint) clientTLS() client.TlsConfig {
	if e.Trust == nil {
		return client.TlsConfig{}
	}
	return client.TlsConfig{Verified: true, CACertFilePath: e.Trust.CA, CertFilePath: e.Trust.Cert, KeyFilePath: e.Trust.Key}
}

// 保留旧 spec 的布尔 tls。启用显式信任时改用对象，旧工作进程会拒绝解析，
// 避免忽略新增字段后继续不验证服务端身份。
type plainEndpoint Endpoint

func (e Endpoint) MarshalJSON() ([]byte, error) {
	if e.Trust == nil {
		return json.Marshal(plainEndpoint(e))
	}
	if !e.TLS || !e.Trust.valid() {
		return nil, fmt.Errorf("invalid migration TLS profile")
	}
	return json.Marshal(struct {
		plainEndpoint
		TLS *EndpointTLS `json:"tls"`
	}{plainEndpoint(e), e.Trust})
}
func (e *Endpoint) UnmarshalJSON(b []byte) error {
	var raw struct {
		plainEndpoint
		TLS json.RawMessage `json:"tls"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	value := Endpoint(raw.plainEndpoint)
	if len(raw.TLS) != 0 {
		if raw.TLS[0] == '{' {
			if err := json.Unmarshal(raw.TLS, &value.Trust); err != nil || value.Trust == nil || !value.Trust.valid() {
				return fmt.Errorf("invalid migration TLS profile")
			}
			value.TLS = true
		} else if err := json.Unmarshal(raw.TLS, &value.TLS); err != nil {
			return err
		}
	}
	*e = value
	return nil
}
