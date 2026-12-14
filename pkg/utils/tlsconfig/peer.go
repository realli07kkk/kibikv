package tlsconfig

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"fmt"
	"net"
	"sync/atomic"
	"time"
)

// Outbound 只应用于 Valkey 数据端口和 Sentinel，管理入口的监听证书不会用于外连。
type Outbound struct {
	BackendTLSCAFile    string `toml:"backend_tls_ca_file" json:"-"`
	BackendTLSCertFile  string `toml:"backend_tls_cert_file" json:"-"`
	BackendTLSKeyFile   string `toml:"backend_tls_key_file" json:"-"`
	SentinelTLSCAFile   string `toml:"sentinel_tls_ca_file" json:"-"`
	SentinelTLSCertFile string `toml:"sentinel_tls_cert_file" json:"-"`
	SentinelTLSKeyFile  string `toml:"sentinel_tls_key_file" json:"-"`
	backend, sentinel   Peer
}

type Peer struct {
	root, cert, key string
	current         *atomic.Pointer[loadedPeer]
}

func NewPeer(ca, cert, key string) Peer { return Peer{root: ca, cert: cert, key: key} }
func (p Peer) Enabled() bool            { return p.root != "" || p.cert != "" || p.key != "" }
func (p Peer) Validate() error {
	if p.Enabled() && (p.root == "" || (p.cert == "") != (p.key == "")) {
		return fmt.Errorf("outbound TLS requires a CA or system and an optional complete client key pair")
	}
	return nil
}
func (p Peer) String() string {
	if !p.Enabled() {
		return "disabled"
	}
	if p.cert != "" {
		return "mTLS"
	}
	return "TLS"
}

type loadedPeer struct {
	cfg        *tls.Config
	trust      string
	generation string
}

func (p Peer) load() (*loadedPeer, error) {
	if e := p.Validate(); e != nil {
		return nil, e
	}
	trust := "system"
	cfg, e := readClientConfig("Valkey", p.root, p.cert, p.key, &trust)
	if e != nil {
		return nil, fmt.Errorf("cannot load outbound TLS trust or identity")
	}
	if cfg == nil {
		return nil, fmt.Errorf("outbound TLS disabled")
	}
	h := sha256.New()
	fmt.Fprint(h, trust)
	for _, pair := range cfg.Certificates {
		for _, der := range pair.Certificate {
			fmt.Fprintf(h, "/%x", sha256.Sum256(der))
		}
	}
	return &loadedPeer{cfg: cfg, trust: trust, generation: hex.EncodeToString(h.Sum(nil))}, nil
}

// Ready 在启动时验证并缓存一份只读配置。复制 Peer 仍共享同一代证书。
func (p Peer) Ready() (Peer, error) {
	if !p.Enabled() {
		return Peer{}, nil
	}
	cfg, e := p.load()
	if e != nil {
		return Peer{}, e
	}
	p.current = new(atomic.Pointer[loadedPeer])
	p.current.Store(cfg)
	return p, nil
}
func (p Peer) config() (*tls.Config, error) {
	if p.current != nil {
		return p.current.Load().cfg, nil
	}
	loaded, e := p.load()
	if e != nil {
		return nil, e
	}
	return loaded.cfg, nil
}

// TLSConfig 每次握手使用独立副本，按实际拨号地址验证 DNS 名或 IP SAN。
func (p Peer) TLSConfig(addr string) (*tls.Config, error) {
	if !p.Enabled() {
		return nil, nil
	}
	host, _, e := net.SplitHostPort(addr)
	if e != nil || host == "" {
		return nil, fmt.Errorf("outbound TLS requires a target host")
	}
	cfg, e := p.config()
	if e != nil {
		return nil, e
	}
	c := cfg.Clone()
	c.ServerName = host
	return c, nil
}
func (p Peer) Dial(ctx context.Context, d *net.Dialer, network, addr string) (net.Conn, error) {
	if !p.Enabled() {
		return d.DialContext(ctx, network, addr)
	}
	cfg, e := p.TLSConfig(addr)
	if e != nil {
		return nil, e
	}
	return (&tls.Dialer{NetDialer: d, Config: cfg}).DialContext(ctx, network, addr)
}

// Handshake 供必须先检查真实连接对端的镜像使用，调用方负责失败时关闭底层连接。
func (p Peer) Handshake(ctx context.Context, sock net.Conn, addr string, timeout time.Duration) (net.Conn, error) {
	if !p.Enabled() {
		return sock, nil
	}
	cfg, e := p.TLSConfig(addr)
	if e != nil {
		return nil, e
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	conn := tls.Client(sock, cfg)
	if e = conn.HandshakeContext(ctx); e != nil {
		return nil, e
	}
	return conn, nil
}

// ClientStatus 仅含客户端叶证书信息。单向加密没有客户端叶证书。
func (p Peer) ClientStatus() *Status {
	if !p.Enabled() {
		return nil
	}
	cfg, e := p.config()
	if e != nil {
		return nil
	}
	return certificateStatus(cfg)
}
func certificateStatus(cfg *tls.Config) *Status {
	if len(cfg.Certificates) == 0 {
		return &Status{}
	}
	leaf := cfg.Certificates[0].Leaf
	sum := sha256.Sum256(leaf.Raw)
	return &Status{Mutual: true, ExpiresAt: leaf.NotAfter.UnixMilli(), Fingerprint: hex.EncodeToString(sum[:])}
}

func (p Peer) UsePrepared(ready Peer) Peer {
	if ready.current != nil && ready.root == p.root && ready.cert == p.cert && ready.key == p.key {
		return ready
	}
	return p
}
func (o Outbound) BackendTLS() Peer {
	return NewPeer(o.BackendTLSCAFile, o.BackendTLSCertFile, o.BackendTLSKeyFile).UsePrepared(o.backend)
}
func (o Outbound) SentinelTLS() Peer {
	return NewPeer(o.SentinelTLSCAFile, o.SentinelTLSCertFile, o.SentinelTLSKeyFile).UsePrepared(o.sentinel)
}
func (o Outbound) ValidateOutbound() error {
	if err := o.BackendTLS().Validate(); err != nil {
		return err
	}
	return o.SentinelTLS().Validate()
}
func (o *Outbound) Prepare() error {
	var e error
	if o.backend, e = o.BackendTLS().Ready(); e != nil {
		return fmt.Errorf("backend: %w", e)
	}
	if o.sentinel, e = o.SentinelTLS().Ready(); e != nil {
		return fmt.Errorf("sentinel: %w", e)
	}
	return nil
}
