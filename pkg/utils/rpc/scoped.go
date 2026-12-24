package rpc

import (
	"context"
	"crypto/tls"
	"net/http"
	"time"
)

// ProxyTransport 的零值保留单机 Admin 的原有传输。共享 Core 每个集群独占连接池。
type ProxyTransport struct{ httpClient *http.Client }

func NewProxyTransport(cfg *tls.Config) ProxyTransport { return ProxyTransport{managementClient(cfg)} }
func (p ProxyTransport) CloseIdleConnections() {
	if p.httpClient != nil {
		p.httpClient.CloseIdleConnections()
	}
}
func (p ProxyTransport) request(ctx context.Context, method, url string, args, reply any, timeout time.Duration) error {
	c := p.httpClient
	if c == nil {
		c = client
	}
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	return apiRequestJsonContext(ctx, c, method, url, args, reply)
}
func (p ProxyTransport) ApiGetJsonWithContext(ctx context.Context, url string, reply any) error {
	return p.request(ctx, MethodGet, url, nil, reply, 0)
}
func (p ProxyTransport) ApiPutJsonWithContext(ctx context.Context, url string, args, reply any) error {
	return p.request(ctx, MethodPut, url, args, reply, 0)
}
func (p ProxyTransport) ApiGetJsonWithTimeout(url string, reply any, timeout time.Duration) error {
	return p.request(context.Background(), MethodGet, url, nil, reply, timeout)
}
func (p ProxyTransport) ApiPutJsonWithTimeout(url string, args, reply any, timeout time.Duration) error {
	return p.request(context.Background(), MethodPut, url, args, reply, timeout)
}
func (p ProxyTransport) ApiGetJson(url string, reply any) error {
	return p.ApiGetJsonWithTimeout(url, reply, 0)
}
func (p ProxyTransport) ApiPutJson(url string, args, reply any) error {
	return p.ApiPutJsonWithTimeout(url, args, reply, 0)
}
