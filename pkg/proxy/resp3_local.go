package proxy

import (
	"slices"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

// 本地合成的文本报告与主库的 verbatim txt 一致。用户值继续是二进制 bulk。
func textReply3(v *redis.Resp) *redis.Resp {
	return &redis.Resp{Type: redis.TypeVerbatim, Value: append([]byte("txt:"), v.Value...)}
}

func (r *Request) localReply3() *redis.Resp {
	v := r.Resp
	if v.IsBulkBytes() && v.Value == nil || v.IsArray() && v.Array == nil {
		return &redis.Resp{Type: redis.TypeNull}
	}
	if v.IsError() {
		return v
	}
	switch r.OpStr {
	case "INFO":
		if v.IsBulkBytes() {
			return textReply3(v)
		}
	case "CLIENT":
		if len(r.Multi) >= 2 && v.IsBulkBytes() && (streamTokenEqual(r.Multi[1].Value, "LIST") || streamTokenEqual(r.Multi[1].Value, "INFO")) {
			return textReply3(v)
		}
	case "CLUSTER":
		if v.IsBulkBytes() {
			return textReply3(v)
		}
		if len(r.Multi) >= 2 && streamTokenEqual(r.Multi[1].Value, "SHARDS") {
			// 不修改发现服务发布给 RESP2 客户端的原快照。
			shards := make([]*redis.Resp, len(v.Array))
			for i, shard := range v.Array {
				fields := slices.Clone(shard.Array)
				nodes := make([]*redis.Resp, len(fields[3].Array))
				for j, n := range fields[3].Array {
					nodes[j] = &redis.Resp{Type: redis.TypeMap, Array: n.Array}
				}
				fields[3] = redis.NewArray(nodes)
				shards[i] = &redis.Resp{Type: redis.TypeMap, Array: fields}
			}
			return redis.NewArray(shards)
		}
	case "MEMORY":
		if len(r.Multi) == 2 && streamTokenEqual(r.Multi[1].Value, "STATS") && v.IsArray() {
			return &redis.Resp{Type: redis.TypeMap, Array: v.Array}
		}
	}
	return v
}

// 复用不含 RESP2 空值的子树，不改写其他协议的不可变快照。
func typedNulls(v *redis.Resp) *redis.Resp {
	if v.IsBulkBytes() && v.Value == nil || v.IsArray() && v.Array == nil {
		return &redis.Resp{Type: redis.TypeNull}
	}
	if !v.IsArray() {
		return v
	}
	var out []*redis.Resp
	for i, x := range v.Array {
		next := typedNulls(x)
		if next != x {
			if out == nil {
				out = slices.Clone(v.Array)
			}
			out[i] = next
		}
	}
	if out != nil {
		return redis.NewArray(out)
	}
	return v
}

func (e *slotsMappingCacheEntry) forRESP3() *slotsMappingCacheEntry {
	e.once3.Do(func() {
		v := typedNulls(e.resp)
		raw, _ := redis.EncodeToBytes(v)
		e.proto3 = &slotsMappingCacheEntry{version: e.version, resp: v, rawBytes: raw}
	})
	return e.proto3
}
