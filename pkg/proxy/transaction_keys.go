package proxy

import (
	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

const (
	dedicatedTransaction   = "transaction"
	maxTransactionKeys     = 16384
	maxTransactionCommands = 1024
	maxTransactionBytes    = 8 << 20
)

func registerTransactions(table map[string]OpInfo) {
	for _, op := range []string{"MULTI", "EXEC", "DISCARD", "WATCH", "UNWATCH"} {
		flag := OpFlag(FlagMasterOnly)
		if op == "EXEC" {
			flag = FlagWrite
		}
		table[op] = OpInfo{op, flag | FlagNotAllow}
		conditionalCommands[op] = func(c *Config) bool { return c.TransactionsEnabled }
		rawExcludedOps[op] = struct{}{}
		reactorSlowOps[op] = struct{}{}
		mirrorDeniedOps = append(mirrorDeniedOps, op)
	}
}

func transactionControl(op string) bool {
	switch op {
	case "MULTI", "EXEC", "DISCARD", "WATCH", "UNWATCH":
		return true
	}
	return false
}

// Valkey 9.2 的条件 EXEC 允许混合多组条件。策略、路由和事务边界只使用条件键。
func execConditions(a []*redis.Resp) (requestKeys, bool) {
	var keys [][]byte
	for i := 1; i < len(a); {
		size := 0
		switch {
		case streamTokenEqual(a[i].Value, "NX"), streamTokenEqual(a[i].Value, "XX"):
			size = 2
		case streamTokenEqual(a[i].Value, "IFEQ"), streamTokenEqual(a[i].Value, "IFNE"):
			size = 3
		default:
			return requestKeys{}, false
		}
		if i+size > len(a) || len(keys) >= maxTransactionKeys {
			return requestKeys{}, false
		}
		keys = append(keys, a[i+1].Value)
		i += size
	}
	return requestKeys{stream: keys, n: len(keys)}, true
}

func transactionKeys(c *Config, r *Request) (requestKeys, *redis.Resp) {
	op, a := r.OpStr, r.Multi
	invalid := func() (requestKeys, *redis.Resp) {
		return requestKeys{}, redis.NewErrorf("ERR invalid transaction command or arguments")
	}
	switch op {
	case "PING", "ECHO", "UNWATCH":
		if op == "PING" && len(a) <= 2 || op == "ECHO" && len(a) == 2 || op == "UNWATCH" && len(a) == 1 {
			return requestKeys{}, nil
		}
		return invalid()
	case "WATCH", "MGET", "MSET", "DEL", "EXISTS", "UNLINK":
		k := r.keysForPolicy()
		if k.n == 0 {
			return invalid()
		}
		return k, nil
	case "EXEC":
		k, ok := execConditions(a)
		if !ok {
			return requestKeys{}, redis.NewErrorf("EXECABORT invalid check condition syntax")
		}
		return k, nil
	case "RENAME", "RENAMENX", "BITOP", "MSETNX", "MSETEX", "RESTORE":
		k, ok := guardedWriteKeys(op, a)
		if !ok {
			return invalid()
		}
		if op == "RESTORE" {
			return k, validateRestore(a, c.RestoreReplaceEnabled)
		}
		return k, nil
	}
	if spec, ok := checkedCommands[op]; ok && spec.layout != keysFromScript && spec.layout != keysPFDebug && spec.layout != keysOrdered {
		k, e := spec.resolve(op, a)
		return k.policyKeys(), e
	}
	if isStreamCommand(op) {
		route, e := resolveStreamRoute(a, op)
		return requestKeys{stream: route.keys, n: len(route.keys)}, e
	}
	// 只使用已经过内核 key_specs 合同测试的单键路由。禁止未知、脚本、管理、
	// 动态取键及需要特殊连接的命令借事务绕过原权限或键位置校验。
	if len(a) > 1 && CommandRouting(op) == "key" {
		if _, known := opTable[op]; known {
			return requestKeys{args: a[1:2], stride: 1, n: 1}, nil
		}
	}
	return invalid()
}
