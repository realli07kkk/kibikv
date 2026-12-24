package main

import (
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/coreclient"
	"github.com/realli07kkk/kibikv/pkg/models"
)

// 目录发现只给出受信任的身份，不能改变运维配置的候选地址。浏览器仍经过账号授权。
type nativeLoader struct {
	pool      *coreclient.Transport
	transport *http.Transport
	url       string
}

func newNativeLoader(raw string, root consoleauth.Key, cfg *tls.Config) (*nativeLoader, error) {
	base := roundTripper.Clone()
	scheme := "http"
	if cfg != nil {
		scheme = "https"
		base.TLSClientConfig = cfg
		base.TLSHandshakeTimeout = 5 * time.Second
	}
	pool, err := coreclient.New(base, raw, func(r *http.Request) error {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/clusters" {
			return fmt.Errorf("missing cluster identity")
		}
		root.SignDirectory(r, time.Now())
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &nativeLoader{pool: pool, transport: base, url: scheme + "://" + pool.Hosts[0] + "/api/v1/clusters"}, nil
}

func (l *nativeLoader) Reload() (map[string]string, error) {
	r, err := http.NewRequest(http.MethodGet, l.url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := l.pool.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("Core directory status %d", resp.StatusCode)
	}
	var list []models.ClusterIdentity
	body, err := io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
	if err != nil || len(body) > 1<<20 || json.Unmarshal(body, &list) != nil {
		return nil, fmt.Errorf("invalid Core directory")
	}
	out, seen := map[string]string{}, map[string]bool{}
	for _, c := range list {
		route, err := coreRoute(c.Name, l.pool.Hosts[0]+"/clusters/"+c.Name, c.ID, c.Generation)
		if err != nil || seen[c.ID] || out[c.Name] != "" {
			return nil, fmt.Errorf("ambiguous Core directory")
		}
		seen[c.ID] = true
		out[c.Name] = route
	}
	return out, nil
}
