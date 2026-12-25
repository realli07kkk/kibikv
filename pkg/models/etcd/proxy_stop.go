package etcd

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	v3 "go.etcd.io/etcd/client/v3"
)

// 调用方已验证来自当前进程的停服密钥。入库时再检查准入记录、资源归属及持锁身份。
func (e *Election) RecordProxyStop(ctx context.Context, t models.Term, s *Snapshot, p *models.Proxy, id, secret string, valid func() bool) (string, error) {
	if s == nil || p == nil || t != s.term || t.ClusterIdentity != e.plan.ClusterIdentity || valid == nil || !valid() {
		return "", ErrUnsafe
	}
	key := models.ProxyPath(t.Name, p.Token)
	binding := s.Bindings[p.AdminAddr]
	var actual models.Proxy
	sum := sha256.Sum256([]byte(secret))
	if secret == "" || hex.EncodeToString(sum[:]) != p.StopDigest || binding.Target != key || json.Unmarshal(s.data[key], &actual) != nil || !binding.Resource.MatchesProxy(&actual, t.Name) || p.Token != actual.Token || p.StartTime != actual.StartTime || p.AdmissionEpoch != actual.AdmissionEpoch || p.AdmissionDigest != actual.AdmissionDigest || p.StopDigest != actual.StopDigest {
		return "", ErrConflict
	}
	if actual.Stopped != nil {
		if actual.StoppedFor(t.ClusterIdentity) {
			return actual.Stopped.Receipt, nil
		}
		return "", ErrUnsafe
	}
	if validOperationID(id, time.Now()) != nil || actual.AdmissionEpoch > t.Epoch {
		return "", ErrConflict
	}
	actual.Stopped = &models.ProxyStop{ClusterIdentity: t.ClusterIdentity, Receipt: id, Token: p.Token, Boot: p.StartTime, Epoch: p.AdmissionEpoch, Digest: p.AdmissionDigest, Credential: p.StopDigest, At: time.Now().UnixMilli(), Revision: s.versions[key]}
	if !actual.StoppedFor(t.ClusterIdentity) {
		return "", ErrUnsafe
	}
	cond := append(e.fence(t), absent(models.FailoverPath(t.Name)), sameRevision(key, s.versions[key]))
	if !valid() {
		return "", ErrNotLeader
	}
	resp, err := e.c.client.Txn(ctx).If(cond...).Then(v3.OpPut(key, string(actual.Encode()))).Commit()
	if err != nil {
		return "", models.ErrResultUnknown
	}
	if !resp.Succeeded {
		return "", ErrConflict
	}
	return id, nil
}
