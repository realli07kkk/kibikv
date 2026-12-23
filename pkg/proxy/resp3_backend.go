package proxy

import (
	"errors"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

// 两种协议走独立连接，随原连接一起关闭，不在已有流水线中发 HELLO 切换协议。
func (bc *BackendConn) protocol3() *BackendConn { return bc.forProtocol(true) }

// 服务池仍从 RESP2 开始。ACL 连接配额按首次实际请求建连，只有混用两种协议时才占第二份额度。
func (bc *BackendConn) forProtocol(resp3 bool) *BackendConn {
	if bc.resp3 == resp3 {
		return bc
	}
	if child := bc.twin.Load(); child != nil {
		return child
	}
	bc.twinMu.Lock()
	defer bc.twinMu.Unlock()
	if child := bc.twin.Load(); child != nil {
		return child
	}
	if bc.isClosed() {
		return nil
	}
	if bc.lane != nil && !bc.lane.quota.reserve(bc.config, bc.auth.Username, bc.addr) {
		return nil
	}
	child := newLeasedBackend(bc.ctx, bc.addr, bc.database, bc.config, bc.auth, bc.mirror, resp3, bc.lane, bc.metrics)
	bc.twin.Store(child)
	return child
}

func negotiateRESP3(enc *redis.Encoder, dec *redis.Decoder) error {
	if e := enc.EncodeMultiBulk(queryArgs("HELLO", "3"), true); e != nil {
		return e
	}
	budget := 256 << 10
	v, e := dec.DecodeRESP3(&budget)
	if e != nil {
		return e
	}
	if v.Type == redis.TypeMap {
		for i := 0; i+1 < len(v.Array); i += 2 {
			if string(v.Array[i].Value) == "proto" && v.Array[i+1].IsInt() && string(v.Array[i+1].Value) == "3" {
				return nil
			}
		}
	}
	return errors.New("backend HELLO 3 did not confirm RESP3")
}

// 普通连接不允许异步推送。发现意外 push 时关闭连接，不能错配给下一位客户端。
func decodeRESP3Reply(dec *redis.Decoder, budget *int) (*redis.Resp, error) {
	v, e := dec.DecodeRESP3(budget)
	payload := v
	for payload != nil && payload.Type == redis.TypeAttribute {
		payload = payload.Array[len(payload.Array)-1]
	}
	if e == nil && payload.Type == redis.TypePush {
		return nil, errors.New("unexpected push on request connection")
	}
	return v, e
}
