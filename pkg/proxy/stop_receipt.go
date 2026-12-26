package proxy

import (
	"crypto/sha256"
	"encoding/hex"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/utils/log"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

type StopReceipt struct {
	Epoch  int64  `json:"admission_epoch,omitempty"`
	Digest string `json:"admission_digest,omitempty"`
	Token  string `json:"token"`
	Start  string `json:"start_time"`
	Proof  string `json:"proof"`
}

func stopDigest(proof string) string {
	sum := sha256.Sum256([]byte(proof))
	return hex.EncodeToString(sum[:])
}

// Token 可能在原地址复用。公开模型或上一进程的回执都不能证明当前进程已退出。
func (r StopReceipt) Matches(p *models.Proxy) bool {
	return p != nil && r.Token != "" && r.Token == p.Token && r.Start != "" && r.Start == p.StartTime &&
		r.Proof != "" && p.StopDigest == stopDigest(r.Proof)
}

func (s *Proxy) reportStopped(addr string, deadline time.Time) bool {
	url := rpc.EncodeURL(addr, "/api/topom/proxy/stopped/%s", rpc.NewXAuth(s.config.ProductName))
	r := StopReceipt{Token: s.model.Token, Start: s.model.StartTime, Proof: s.stopProof}
	if g := s.control; g != nil {
		g.mu.Lock()
		r.Epoch, r.Digest = g.installed.Epoch, g.applied
		g.mu.Unlock()
	}
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return false
	}
	var ack string
	if err := rpc.ApiPutJsonWithTimeout(url, &r, &ack, min(remaining, time.Second)); err != nil {
		log.WarnErrorf(err, "proxy shutdown receipt unconfirmed")
		return false
	}
	if ack != "OK" {
		log.Warnf("proxy shutdown receipt invalid")
		return false
	}
	return true
}
