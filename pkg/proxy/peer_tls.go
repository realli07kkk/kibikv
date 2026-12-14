package proxy

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/realli07kkk/kibikv/pkg/utils/httpx"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
	"github.com/realli07kkk/kibikv/pkg/utils/tlsconfig"
)

func (p *Proxy) peerTargets(scope string) []string {
	if p.IsClosed() {
		return nil
	}
	switch scope {
	case "backend":
		var result []string
		for _, s := range p.Slots() {
			if s == nil {
				continue
			}
			result = append(result, s.BackendAddr, s.MigrateFrom)
			for _, group := range s.ReplicaGroups {
				result = append(result, group...)
			}
		}
		return result
	case "sentinel":
		addrs, _ := p.GetSentinels()
		return addrs
	case "mirror":
		if p.config.MirrorEnabled {
			return []string{p.config.MirrorAddr}
		}
	}
	return nil
}

func (a *apiServer) PeerTLS(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if e := a.verifyXAuth(r); e != nil {
		a.writeError(w, e)
		return
	}
	p := a.proxy
	var q *tlsconfig.Rotation
	if r.Method == http.MethodPut {
		b, e := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
		q = &tlsconfig.Rotation{}
		if e != nil || httpx.DecodeStrictJSON(b, q) != nil {
			a.writeError(w, fmt.Errorf("invalid TLS request"))
			return
		}
	}
	if !p.peerTLSMu.TryLock() {
		a.writeError(w, fmt.Errorf("TLS operation busy"))
		return
	}
	defer p.peerTLSMu.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	peers := p.config.Peers()
	peers["mirror"] = p.config.mirrorTLS()
	v, e := peers.Rotate(ctx, q, p.peerTargets)
	if e != nil {
		a.writeError(w, e)
		return
	}
	a.writeJSON(w, v)
}

func (c *ApiClient) PeerTLS(q *tlsconfig.Rotation) (*tlsconfig.RotationResult, error) {
	url := c.encodeURL("/api/proxy/peer-tls/%s", c.xauth)
	v := &tlsconfig.RotationResult{}
	if q == nil {
		return v, rpc.ApiGetJsonWithTimeout(url, v, c.timeout)
	}
	return v, rpc.ApiPutJsonWithTimeout(url, q, v, c.timeout)
}
