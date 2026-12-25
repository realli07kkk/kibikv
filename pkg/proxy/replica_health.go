package proxy

import (
	"hash/crc32"
	"sync/atomic"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

// 同一主库和副本组合共享最近故障时间。旧连接迟到的错误不会影响新副本。
type replicaHealth struct {
	failedAt atomic.Int64
	failures atomic.Uint64
	reads    atomic.Uint64
}
type replicaPoint struct{ at, lag int64 }

func (h *replicaHealth) fail(now int64) {
	h.failures.Add(1)
	for at := h.failedAt.Load(); now > at; at = h.failedAt.Load() {
		if h.failedAt.CompareAndSwap(at, now) {
			break
		}
	}
}

func (r *Request) observeReplica(resp *redis.Resp, raw *redis.RawBuffer, err error) {
	h := r.readHealth
	if h == nil || err == ErrRequestIsBroken {
		return
	}
	if err != nil {
		// ACL 专用池认证失败不代表其他用户的共享后端网络异常。
		if r.ACLIdentity == nil {
			h.fail(time.Now().UnixMilli())
		}
		return
	}
	if readLua(r.OpStr) || r.OpStr == "FCALL_RO" {
		return
	}
	var frame []byte
	if raw != nil && raw.Type == redis.TypeError {
		frame = raw.Bytes()
	} else if resp == nil || !resp.IsError() {
		return
	}
	switch diagnosticErrorCode(resp, frame) {
	case "MASTERDOWN", "LOADING", "CLUSTERDOWN":
		h.fail(time.Now().UnixMilli())
	}
}

func newReplicaCandidate(v ReplicaSample, old, next *replicaSet) *replicaCandidate {
	n := &replicaCandidate{ReplicaSample: v, health: new(replicaHealth), salt: crc32.ChecksumIEEE([]byte(v.Address))}
	var prev *replicaCandidate
	if old != nil {
		prev = old.nodes[v.Address]
	}
	point := replicaPoint{v.Sampled, v.Lag}
	if prev == nil {
		// 首次收到有效证据，沿用已有选路。后续曾被移除的节点需要重新预热。
		if v.State == "ready" && old == nil {
			for i := range n.points {
				n.points[i] = point
			}
		}
		return n
	}
	if prev.Group != v.Group || prev.Primary != v.Primary || prev.Identity != "" && v.Identity != "" && prev.Identity != v.Identity {
		return n
	}
	n.health = prev.health
	if v.State != "ready" || v.Sampled < prev.Sampled {
		return n
	}
	if v.Sampled == prev.Sampled {
		if prev.State == "ready" && old.until > next.at && prev.Until > next.at {
			n.points = prev.points
			if n.points[0].at != 0 {
				n.points[0].lag = max(n.points[0].lag, v.Lag)
			}
		}
		return n
	}
	n.points[0] = point
	if prev.State == "ready" && old.epoch == next.epoch && old.until > next.at && prev.Until > next.at {
		copy(n.points[1:], prev.points[:len(n.points)-1])
	}
	return n
}

// 只接受独立的新 INFO 样本。不同规则的复制差距上限各自独立，
// 在最近四个样本上回看即可，不需要为每个规则和副本创建一组计时器。
func (n *replicaCandidate) weight(rule *readRule) int {
	if n.State != "ready" || rule != nil && n.Lag > rule.MaxLag {
		return 0
	}
	failure := n.health.failedAt.Load()
	// 为采集时钟偏差预留一秒。
	if failure > 0 {
		failure += 1000
	}
	score := 0
	for _, p := range n.points {
		if p.at <= failure || rule != nil && p.lag > rule.MaxLag {
			break
		}
		if score > 0 && rule != nil && rule.SoftLag > 0 && p.lag > rule.SoftLag && n.Lag <= rule.SoftLag {
			break
		}
		score += 25
	}
	if rule != nil && rule.SoftLag > 0 && n.Lag > rule.SoftLag {
		// 在软阈值至硬上限之间，按偏移差逐渐降低流量。
		score = min(score, int(100*(rule.MaxLag-n.Lag)/(rule.MaxLag-rule.SoftLag)))
	}
	return score
}

func (n *replicaCandidate) accepts(seed uint, weight int) bool {
	// 与主库和副本的读权重、分组轮询的种子分布解耦。地址不同的候选各自分流。
	return weight >= 100 || weight > 0 && int((uint32(seed)*40503+n.salt)&65535)*100 < weight*65536
}
