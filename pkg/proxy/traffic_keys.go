package proxy

import "github.com/realli07kkk/kibikv/pkg/proxy/redis"

// requestKeys 借用当前命令帧，供流量统计和准入策略复用相同口径。
// 只枚举已知语法声明的键，不把未知命令、AUTH、脚本正文、值或管理员参数当成键。
type requestKeys struct {
	raw    []byte
	args   []*redis.Resp
	stride int
	dest   *redis.Resp
	stream [][]byte
	n      int
}

func (k requestKeys) at(i int) []byte {
	switch {
	case k.stream != nil:
		return k.stream[i]
	case k.dest != nil && i == len(k.args):
		return k.dest.Value
	case k.args != nil:
		return k.args[i*k.stride].Value
	default:
		return k.raw
	}
}

func (r *Request) keysForPolicy() requestKeys {
	if _, known := opTable[r.OpStr]; !known {
		return requestKeys{}
	}
	switch r.OpStr {
	case "MULTI", "DISCARD", "UNWATCH":
		return requestKeys{}
	case "EXEC":
		keys, _ := execConditions(r.Multi)
		return keys
	case "PUBLISH", "SPUBLISH", "SUBSCRIBE", "UNSUBSCRIBE", "PSUBSCRIBE", "PUNSUBSCRIBE", "SSUBSCRIBE", "SUNSUBSCRIBE":
		return requestKeys{}
	case "HELLO", "AUTH", "QUIT", "RESET", "WAIT", "WAITAOF", "SELECT", "PING", "INFO", "ECHO", "CLIENT", "CLUSTER", "READONLY", "READWRITE", "SENTINEL", "ACL", "COMMAND", "PUBSUB", "ROLE",
		"FUNCTION", "SCRIPT", "TIME", "RANDOMKEY", "DBSIZE", "SCAN", "SLOTSINFO", "SLOTSSCAN", "SLOTSMAPPING", "SLOTSHASHKEY", "PFSELFTEST", "LOLWUT":
		return requestKeys{}
	}
	if r.rawRequest {
		if r.RawKey == nil {
			return requestKeys{}
		}
		return requestKeys{raw: r.RawKey, n: 1}
	}
	if len(r.Multi) < 2 {
		return requestKeys{}
	}
	switch r.OpStr {
	case "BLMOVE", "BLMPOP", "BLPOP", "BRPOP", "BRPOPLPUSH", "BZMPOP", "BZPOPMAX", "BZPOPMIN", "XREAD", "XREADGROUP":
		plan, _ := parseWaiting(r.OpStr, r.Multi)
		return plan.keys
	case "RENAME", "RENAMENX", "MSETNX", "MSETEX", "SLOTSRESTORE", "BITOP", "RESTORE":
		k, _ := guardedWriteKeys(r.OpStr, r.Multi)
		return k
	case "MSET":
		if len(r.Multi)%2 == 0 {
			return requestKeys{}
		}
		return requestKeys{args: r.Multi[1:], stride: 2, n: len(r.Multi) / 2}
	case "WATCH", "MGET", "UNLINK", "DEL", "EXISTS":
		return requestKeys{args: r.Multi[1:], stride: 1, n: len(r.Multi) - 1}
	}
	if spec, ok := checkedCommands[r.OpStr]; ok {
		k, err := spec.resolve(r.OpStr, r.Multi)
		if err != nil {
			return requestKeys{}
		}
		return k.policyKeys()
	}
	if isStreamCommand(r.OpStr) {
		route, err := resolveStreamRoute(r.Multi, r.OpStr)
		if err != nil {
			return requestKeys{}
		}
		return requestKeys{stream: route.keys, n: len(route.keys)}
	}
	return requestKeys{args: r.Multi[1:2], stride: 1, n: 1}
}

func (r *Request) inputSize() int64 {
	if rb := r.RawReq.Load(); rb != nil {
		return int64(len(rb.Bytes()))
	}
	return mirrorEstimateSize(r.Multi)
}

func (r *Request) trafficUser() string {
	if r.ACLIdentity == nil {
		return "(shared)"
	}
	return r.ACLIdentity.Username
}
