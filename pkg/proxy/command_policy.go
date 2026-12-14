package proxy

import (
	"slices"
	"strings"
)

// CommandRouting 返回顶层命令或命令|子命令的路由范围。迁移预检只能据此筛选，仍需检查参数和权限。
func CommandRouting(command string) string {
	name, sub, child := strings.Cut(upperASCII(command), "|")
	if child {
		if _, ok := opTable[name]; !ok {
			return "unknown"
		}
		if !slices.Contains(controlledSubs[name], sub) {
			return "denied"
		}
		return "restricted"
	}
	switch name {
	case "BLMOVE", "BLMPOP", "BLPOP", "BRPOP", "BRPOPLPUSH", "BZMPOP", "BZPOPMAX", "BZPOPMIN":
		return "same_tag"
	case "MSETEX":
		return "same_tag"
	case "RENAME", "RENAMENX", "MSETNX", "BITOP", "RESTORE":
		return "restricted"
	case "PUBLISH", "SPUBLISH", "SUBSCRIBE", "UNSUBSCRIBE", "PSUBSCRIBE", "PUNSUBSCRIBE", "SSUBSCRIBE", "SUNSUBSCRIBE":
		return "restricted"
	case "FCALL", "FCALL_RO":
		return "script"
	case "FUNCTION", "SCRIPT", "SENTINEL", "READONLY", "READWRITE", "OBJECT", "TIME", "RANDOMKEY", "DBSIZE", "SCAN", "ACL", "CLIENT", "CLUSTER", "MEMORY", "INFO", "PING", "SLOTSINFO", "SLOTSSCAN", "SLOTSRESTORE", "SLOTSHASHKEY", "SLOTSMAPPING", "SORT_RO", "LOLWUT", "SORT", "GEORADIUS", "GEORADIUSBYMEMBER", "COMMAND", "ROLE", "PUBSUB", "PFDEBUG", "PFSELFTEST":
		return "restricted"
	case "MULTI", "EXEC", "DISCARD", "WATCH", "UNWATCH":
		return "restricted"
	case "HELLO", "SELECT", "AUTH", "QUIT", "ECHO", "RESET", "WAIT", "WAITAOF":
		return "session"
	case "MGET", "MSET", "DEL", "EXISTS", "UNLINK":
		return "split"
	}
	info, ok := opTable[name]
	if !ok {
		return "unknown"
	}
	if info.Flag.IsNotAllowed() {
		return "denied"
	}
	if spec, ok := checkedCommands[name]; ok {
		if spec.layout == keysFromScript {
			return "script"
		}
		return "same_tag"
	}
	if s, ok := streamCommandSpecs[name]; ok && s.kind != streamRouteSingleKey {
		return "restricted"
	}
	return "key"
}
