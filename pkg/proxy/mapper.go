// Copyright 2016 CodisLabs. All Rights Reserved.
// Licensed under the MIT (MIT-LICENSE.txt) license.

package proxy

import (
	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
	"github.com/realli07kkk/kibikv/pkg/sharding"
	"github.com/realli07kkk/kibikv/pkg/utils/errors"
)

var charmap [256]byte

func init() {
	for i := range charmap {
		c := byte(i)
		switch {
		case c >= 'A' && c <= 'Z':
			charmap[i] = c
		case c >= 'a' && c <= 'z':
			charmap[i] = c - 'a' + 'A'
		case c == ':' || c == '_' || c == '-' || (c >= '0' && c <= '9'):
			charmap[i] = c
		}
	}
}

type OpFlag uint32

func (f OpFlag) IsNotAllowed() bool {
	return (f & FlagNotAllow) != 0
}

func (f OpFlag) IsReadOnly() bool {
	const mask = FlagWrite | FlagMayWrite
	return (f & mask) == 0
}

func (f OpFlag) IsMasterOnly() bool {
	const mask = FlagWrite | FlagMayWrite | FlagMasterOnly
	return (f & mask) != 0
}

type OpInfo struct {
	Name string
	Flag OpFlag
}

const (
	FlagWrite = 1 << iota
	FlagMasterOnly
	FlagMayWrite
	FlagNotAllow
	// FlagMirrorDeny marks the known commands that the command mirror must
	// never forward (see mirrorDeniedOps). It lets the mirror decide a known
	// command with a single bit test instead of a name lookup.
	FlagMirrorDeny
)

//go:generate go run ./internal/commandgen

var opTable = make(map[string]OpInfo, 256)
var rawOps map[string]OpInfo

func init() {
	for _, i := range []OpInfo{
		{"ACL", 0},
		{"ASKING", FlagNotAllow},
		{"AUTH", 0},
		{"BGREWRITEAOF", FlagNotAllow},
		{"BGSAVE", FlagNotAllow},
		{"BITOP", FlagWrite | FlagNotAllow},
		{"CLIENT", 0},
		{"CLUSTER", 0},
		{"COMMAND", 0},
		{"CONFIG", FlagNotAllow},
		{"DBSIZE", FlagMasterOnly | FlagNotAllow},
		{"DEBUG", FlagNotAllow},
		{"DEL", FlagWrite},
		{"ECHO", 0},
		{"EXISTS", 0},
		{"FLUSHALL", FlagWrite | FlagNotAllow},
		{"FLUSHDB", FlagWrite | FlagNotAllow},
		{"HELLO", FlagNotAllow},
		{"HOST:", FlagNotAllow},
		{"INFO", 0},
		{"KEYS", FlagNotAllow},
		{"LASTSAVE", FlagNotAllow},
		{"LATENCY", FlagNotAllow},
		{"LOLWUT", FlagMasterOnly},
		{"MGET", 0},
		{"MIGRATE", FlagWrite | FlagNotAllow},
		{"MONITOR", FlagNotAllow},
		{"MOVE", FlagWrite | FlagNotAllow},
		{"MSET", FlagWrite},
		{"MSETNX", FlagWrite | FlagNotAllow},
		{"MSETEX", FlagWrite | FlagNotAllow},
		{"PFSELFTEST", 0},
		{"PING", 0},
		{"POST", FlagNotAllow},
		{"PSYNC", FlagNotAllow},
		{"PUBSUB", 0},
		{"QUIT", 0},
		{"RANDOMKEY", FlagNotAllow | FlagMasterOnly},
		{"READONLY", FlagNotAllow},
		{"READWRITE", FlagNotAllow},
		{"RENAME", FlagWrite | FlagNotAllow},
		{"RENAMENX", FlagWrite | FlagNotAllow},
		{"REPLCONF", FlagNotAllow},
		{"RESET", FlagNotAllow},
		{"RESTORE", FlagWrite | FlagNotAllow},
		{"RESTORE-ASKING", FlagWrite | FlagNotAllow},
		{"ROLE", 0},
		{"SAVE", FlagNotAllow},
		{"SCAN", FlagMasterOnly | FlagNotAllow},
		{"SCRIPT", FlagWrite | FlagNotAllow},
		{"SELECT", 0},
		{"SHUTDOWN", FlagNotAllow},
		{"SLAVEOF", FlagNotAllow},
		{"SLOTSCHECK", FlagNotAllow},
		{"SLOTSDEL", FlagWrite | FlagNotAllow},
		{"SLOTSHASHKEY", 0},
		{"SLOTSINFO", FlagMasterOnly},
		{"SLOTSMAPPING", 0},
		{"SLOTSMGRTONE", FlagWrite | FlagNotAllow},
		{"SLOTSMGRTSLOT", FlagWrite | FlagNotAllow},
		{"SLOTSMGRTTAGONE", FlagWrite | FlagNotAllow},
		{"SLOTSMGRTTAGSLOT", FlagWrite | FlagNotAllow},
		{"SLOTSRESTORE", FlagWrite},
		{"SLOTSMGRTONE-ASYNC", FlagWrite | FlagNotAllow},
		{"SLOTSMGRTSLOT-ASYNC", FlagWrite | FlagNotAllow},
		{"SLOTSMGRTTAGONE-ASYNC", FlagWrite | FlagNotAllow},
		{"SLOTSMGRTTAGSLOT-ASYNC", FlagWrite | FlagNotAllow},
		{"SLOTSMGRT-ASYNC-FENCE", FlagNotAllow},
		{"SLOTSMGRT-ASYNC-CANCEL", FlagNotAllow},
		{"SLOTSMGRT-ASYNC-STATUS", FlagNotAllow},
		{"SLOTSMGRT-EXEC-WRAPPER", FlagWrite | FlagNotAllow},
		{"SLOTSRESTORE-ASYNC", FlagWrite | FlagNotAllow},
		{"SLOTSRESTORE-ASYNC-AUTH", FlagWrite | FlagNotAllow},
		{"SLOTSRESTORE-ASYNC-ACK", FlagWrite | FlagNotAllow},
		{"SLOTSSCAN", FlagMasterOnly},
		{"SLOWLOG", FlagNotAllow},
		{"SYNC", FlagNotAllow},
		{"TIME", FlagNotAllow},
		{"WAIT", FlagNotAllow},
	} {
		opTable[i.Name] = i
	}
	for name, flag := range classicSingleKey {
		opTable[name] = OpInfo{name, flag}
	}
	registerStreamCommandOps(opTable)
	registerValkeyCommandOps(opTable)
	registerKeyRoutes(opTable)
	registerPubSub(opTable)
	registerTransactions(opTable)
	// Freeze the mirror's per-command tables once opTable is complete: the
	// FlagMirrorDeny bits and the fixed stats-counter slots.
	initMirrorOpTables()

	// 所有动态布局、连接状态和镜像标记登记完毕后，再冻结两套引擎共用的原始帧资格。
	// 热路径只查询一次。运行期仍逐请求检查协议、事务、缓存和镜像等条件。
	rawOps = make(map[string]OpInfo, len(opTable))
	for name, info := range opTable {
		if _, slow := rawExcludedOps[name]; !slow && !info.Flag.IsNotAllowed() && !isStreamCommand(name) {
			rawOps[name] = info
		}
	}
}

var (
	ErrBadMultiBulk = errors.New("bad multi-bulk for command")
	ErrBadOpStrLen  = errors.New("bad command length, too short or too long")
)

const MaxOpStrLen = 64

// 命令及子命令只折叠 ASCII 字母，保留模块命令的其他原始字节。
func upperASCII(value string) string {
	b := []byte(value)
	for i, c := range b {
		if c >= 'a' && c <= 'z' {
			b[i] = c - 'a' + 'A'
		}
	}
	return string(b)
}

func getOpInfo(multi []*redis.Resp) (string, OpFlag, error) {
	if len(multi) < 1 {
		return "", 0, ErrBadMultiBulk
	}

	var upper [MaxOpStrLen]byte

	var op = multi[0].Value
	if len(op) == 0 || len(op) > len(upper) {
		return "", 0, ErrBadOpStrLen
	}
	for i := range op {
		if c := charmap[op[i]]; c != 0 {
			upper[i] = c
		} else {
			return upperASCII(string(op)), FlagMayWrite, nil
		}
	}
	op = upper[:len(op)]
	if r, ok := opTable[string(op)]; ok {
		return r.Name, r.Flag, nil
	}
	return string(op), FlagMayWrite, nil
}

// Hash 保留对外 API，CRC32 和标签语义由分片包统一维护。
func Hash(key []byte) uint32 { return sharding.Hash(key) }

func hashTagOrKey(key []byte) []byte {
	part, _ := sharding.Tag(key)
	return part
}

func hashTagOrKeyWithTag(key []byte) ([]byte, bool) { return sharding.Tag(key) }

func getHashKey(multi []*redis.Resp, opstr string) []byte {
	var index = 1
	switch opstr {
	case "SINTERCARD", "ZINTER", "ZINTERCARD", "ZDIFF", "ZUNION", "LMPOP", "ZMPOP", "MEMORY", "OBJECT", "BITOP", "PFDEBUG", "MSETEX":
		index = 2
	case "FCALL", "FCALL_RO":
		keys, e := checkedCommands[opstr].resolve(opstr, multi)
		if e != nil {
			return nil
		}
		return keys.first()
	case "BLMPOP", "BZMPOP", "ZINTERSTORE", "ZUNIONSTORE", "ZDIFFSTORE", "EVAL", "EVALSHA", "EVAL_RO", "EVALSHA_RO":
		index = 3
	}
	if index < len(multi) {
		return multi[index].Value
	}
	return nil
}

// DiagnosticCommand 只返回注册表中的固定名称，不回显未知命令文本或脚本内容。
func DiagnosticCommand(name string) string {
	if len(name) <= 64 {
		if op, ok := opTable[upperASCII(name)]; ok {
			return op.Name
		}
	}
	return "(unknown)"
}
