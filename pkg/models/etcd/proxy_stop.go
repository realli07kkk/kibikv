package etcd

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/ops"
	v3 "go.etcd.io/etcd/client/v3"
)

// 调用方已验证来自当前进程的停服密钥。入库时再检查准入记录、资源归属及持锁身份。
func (e *Election) RecordProxyStop(ctx context.Context, t models.Term, s *Snapshot, p *models.Proxy, op models.OperationReceipt, secret string, valid func() bool) (models.OperationReceipt, error) {
	var empty models.OperationReceipt
	if op.ClusterIdentity != t.ClusterIdentity || op.Actor != consoleauth.Proxy || op.Role != consoleauth.Proxy || len(op.Digest) != 64 {
		return empty, ErrUnsafe
	}
	op.Action = "proxy/stopped"
	id := op.ID
	if s == nil || p == nil || t != s.term || t.ClusterIdentity != e.plan.ClusterIdentity || valid == nil || !valid() {
		return empty, ErrUnsafe
	}
	key := models.ProxyPath(t.Name, p.Token)
	binding := s.Bindings[p.AdminAddr]
	var actual models.Proxy
	sum := sha256.Sum256([]byte(secret))
	if secret == "" || hex.EncodeToString(sum[:]) != p.StopDigest || binding.Target != key || json.Unmarshal(s.data[key], &actual) != nil || !binding.Resource.MatchesProxy(&actual, t.Name) || p.Token != actual.Token || p.StartTime != actual.StartTime || p.AdmissionEpoch != actual.AdmissionEpoch || p.AdmissionDigest != actual.AdmissionDigest || p.StopDigest != actual.StopDigest {
		return empty, ErrConflict
	}
	op.Object = actual.Token
	if old, err := e.Receipt(ctx, id, op.Actor, op.Role); err == nil {
		if actual.StoppedFor(t.ClusterIdentity) && actual.Stopped.Receipt == id && old.Action == op.Action && old.Object == op.Object && old.Digest == op.Digest {
			return old, nil
		}
		return empty, ErrConflict
	} else if !errors.Is(err, ErrNoReceipt) {
		return empty, err
	}
	if actual.Stopped != nil || actual.AdmissionEpoch > t.Epoch {
		return empty, ErrConflict
	}
	actual.Stopped = &models.ProxyStop{ClusterIdentity: t.ClusterIdentity, Receipt: id, Token: p.Token, Boot: p.StartTime, Epoch: p.AdmissionEpoch, Digest: p.AdmissionDigest, Credential: p.StopDigest, At: time.Now().UnixMilli(), Revision: s.versions[key]}
	if !actual.StoppedFor(t.ClusterIdentity) {
		return empty, ErrUnsafe
	}
	cond := append(e.fence(t), absent(models.FailoverPath(t.Name)), sameRevision(key, s.versions[key]))
	var work *ops.Shared
	if e.plan.Work.Enabled {
		var err error
		work, err = s.Work()
		if err != nil {
			return empty, err
		}
		k := workKey(t.ClusterIdentity)
		cond = append(cond, sameRevision(k, s.versions[k]))
	}
	return e.commitReceipt(ctx, t, s, op, valid, work, true, cond, []v3.Op{v3.OpPut(key, string(actual.Encode()))})
}
