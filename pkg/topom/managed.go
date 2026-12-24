package topom

import (
	"crypto/sha256"
	"crypto/tls"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/proxy"
	"github.com/realli07kkk/kibikv/pkg/telemetry"
	"github.com/realli07kkk/kibikv/pkg/utils/tlsconfig"
)

type ManagedClient interface {
	models.Client
	PrepareCluster(models.ClusterIdentity, string, []models.Resource, func(models.Resource) error) error
	ReserveServer(int, string, string) error
}

type ManagedOptions struct {
	models.ClusterIdentity
	Resources     []models.Resource
	NodeTelemetry *telemetry.Provider
	AdminAddr     string
	TLS           *tlsconfig.Status
	ProxyTLS      *tls.Config
}

type managedRuntime struct {
	lease bool
	ManagedOptions
	client    ManagedClient
	resources map[string]models.Resource
}

// NewManaged 不创建监听器。完整核对已有资源后才允许 Start 获取持久锁。
func NewManaged(client ManagedClient, config *Config, opts ManagedOptions) (*Topom, http.Handler, error) {
	if opts.Validate() != nil || opts.Name != config.ProductName || config.ConsoleGatewayKeyFile == "" || opts.AdminAddr == "" {
		return nil, nil, fmt.Errorf("managed Core requires a matching cluster identity and console key")
	}
	m := &managedRuntime{ManagedOptions: opts, client: client, resources: map[string]models.Resource{}}
	for _, r := range opts.Resources {
		m.resources[r.Address] = r
	}
	s, err := newTopom(client, config, m)
	if err != nil {
		return nil, nil, err
	}
	authority := fmt.Sprintf("%x", sha256.Sum256(s.verifier.Root[:]))
	if err := client.PrepareCluster(opts.ClusterIdentity, authority, opts.Resources, s.verifyExistingResource); err != nil {
		s.Close()
		return nil, nil, err
	}
	return s, s.otel.HTTP(newApiServer(s)), nil
}

func (s *Topom) verifyExistingResource(r models.Resource) error {
	if r.Kind == "server" {
		return s.admitValkeySlotServer(s.stats.redisp, r.Address, true)
	}
	c := proxy.NewApiClient(r.Address)
	c.ProxyTransport = s.proxyTransport
	c.SetTimeout(3 * time.Second)
	p, err := c.Model()
	if err != nil {
		return err
	}
	if !r.MatchesProxy(p, s.managed.Name) {
		return fmt.Errorf("proxy identity mismatch")
	}
	return s.newProxyClient(p).XPing()
}

// 仅在完整路径和签名都通过核验后拆掉外层路由。共享实例禁止进程级操作、
// 外部端点、自动提升和跨集群恢复，避免绕过资源清单。
func (s *Topom) managedRequest(r *http.Request, role string) (*http.Request, bool) {
	name, inner := consoleauth.SplitClusterPath(r.URL.Path)
	if name != s.managed.Name || role == consoleauth.HA {
		return nil, false
	}
	for _, p := range []string{"loglevel", "pitr", "data-migration", "sentinels", "rdb-analysis", "group/failover", "tasks/rollout"} {
		if strings.HasPrefix(inner, "/api/topom/"+p+"/") {
			return nil, false
		}
	}
	out := r.Clone(r.Context())
	out.URL.Path = inner
	out.URL.RawPath = ""
	out.RequestURI = out.URL.RequestURI()
	return out, true
}
