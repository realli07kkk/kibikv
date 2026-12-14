package proxy

import (
	"bytes"
	"strconv"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

// 明确列出可直接按第一个参数转发的命令。内核元数据变化只触发检查，
// 不会自动让新命令获得业务面权限。
var modernSingleKey = map[string]OpFlag{
	"HEXPIRE": FlagWrite, "HPEXPIRE": FlagWrite,
	"HEXPIREAT": FlagWrite, "HPEXPIREAT": FlagWrite, "HPERSIST": FlagWrite,
	"HSETEX": FlagWrite, "HGETEX": FlagWrite, "HGETDEL": FlagWrite,
	"HEXPIRETIME": 0, "HPEXPIRETIME": 0, "HTTL": 0, "HPTTL": 0, "HRANDFIELD": 0,
	"EXPIRETIME": 0, "PEXPIRETIME": 0, "GETDEL": FlagWrite, "GETEX": FlagWrite, "DELEX": FlagWrite,
	"BITFIELD_RO": 0, "LPOS": 0, "SMISMEMBER": 0,
	"ZPOPMAX": FlagWrite, "ZPOPMIN": FlagWrite, "ZMSCORE": 0, "ZRANDMEMBER": 0,
	"GEOSEARCH": 0, "GEORADIUS_RO": 0, "GEORADIUSBYMEMBER_RO": 0,
}

type keyLayout uint8

const (
	keysFromCount       keyLayout = iota + 1 // numkeys key ...
	keysWithDestination                      // destination numkeys key ...
	keysFromScript                           // script numkeys key ... arg ...
	keysPair                                 // 两个键，后面是普通参数
	keysTail                                 // 余下参数全部是键
	keysMemoryUsage                          // MEMORY USAGE key
	keysObject                               // OBJECT subcommand key
	keysOrdered                              // SORT 与地理半径查询的可选目标
	keysPFDebug                              // PFDEBUG subcommand key
)

type checkedCommand struct {
	layout keyLayout
	flag   OpFlag
}

var checkedCommands = map[string]checkedCommand{
	"SORT": {keysOrdered, FlagWrite}, "SORT_RO": {keysOrdered, 0},
	"GEORADIUS": {keysOrdered, FlagWrite}, "GEORADIUSBYMEMBER": {keysOrdered, FlagWrite},
	"PFDEBUG":    {keysPFDebug, FlagWrite},
	"SINTERCARD": {keysFromCount, 0}, "ZINTER": {keysFromCount, 0}, "ZINTERCARD": {keysFromCount, 0},
	"ZUNION": {keysFromCount, 0}, "ZDIFF": {keysFromCount, 0},
	"LMPOP": {keysFromCount, FlagWrite}, "ZMPOP": {keysFromCount, FlagWrite},
	"ZINTERSTORE": {keysWithDestination, FlagWrite}, "ZUNIONSTORE": {keysWithDestination, FlagWrite}, "ZDIFFSTORE": {keysWithDestination, FlagWrite},
	"FCALL": {keysFromScript, FlagWrite | FlagNotAllow}, "FCALL_RO": {keysFromScript, FlagMasterOnly | FlagNotAllow},
	"EVAL": {keysFromScript, FlagWrite}, "EVALSHA": {keysFromScript, FlagWrite},
	"EVAL_RO": {keysFromScript, FlagMasterOnly}, "EVALSHA_RO": {keysFromScript, FlagMasterOnly},
	"LCS": {keysPair, 0}, "LMOVE": {keysPair, FlagWrite}, "RPOPLPUSH": {keysPair, FlagWrite}, "SMOVE": {keysPair, FlagWrite},
	"ZRANGESTORE": {keysPair, FlagWrite}, "GEOSEARCHSTORE": {keysPair, FlagWrite}, "COPY": {keysPair, FlagWrite},
	"SDIFF": {keysTail, 0}, "SINTER": {keysTail, 0}, "SUNION": {keysTail, 0},
	"SDIFFSTORE": {keysTail, FlagWrite}, "SINTERSTORE": {keysTail, FlagWrite}, "SUNIONSTORE": {keysTail, FlagWrite},
	"PFMERGE": {keysTail, FlagWrite}, "PFCOUNT": {keysTail, 0}, "TOUCH": {keysTail, FlagWrite},
	"MEMORY": {keysMemoryUsage, FlagMasterOnly},
	"OBJECT": {keysObject, FlagMasterOnly | FlagNotAllow},
}

func registerKeyRoutes(table map[string]OpInfo) {
	for n, flag := range modernSingleKey {
		table[n] = OpInfo{n, flag}
	}
	for n, spec := range checkedCommands {
		table[n] = OpInfo{n, spec.flag}
		// 原始帧和 Reactor 都不能跳过完整参数校验。
		rawExcludedOps[n] = struct{}{}
		reactorSlowOps[n] = struct{}{}
	}
	for _, name := range []string{"BLMOVE", "BLMPOP", "BLPOP", "BRPOP", "BRPOPLPUSH", "BZMPOP", "BZPOPMAX", "BZPOPMIN"} {
		table[name] = OpInfo{name, FlagWrite | FlagNotAllow}
		conditionalCommands[name] = func(c *Config) bool { return c.BlockingCommandsEnabled }
		rawExcludedOps[name] = struct{}{}
		reactorSlowOps[name] = struct{}{}
		mirrorDeniedOps = append(mirrorDeniedOps, name)
	}
	table["UNLINK"] = OpInfo{"UNLINK", FlagWrite}
	table["FUNCTION"] = OpInfo{"FUNCTION", FlagNotAllow | FlagMasterOnly}
	rawExcludedOps["FUNCTION"] = struct{}{}
	reactorSlowOps["FUNCTION"] = struct{}{}
	// 仅允许在同一会话持有的写连接上等待，不能进入共享池。
	for _, n := range []string{"WAIT", "WAITAOF"} {
		table[n] = OpInfo{n, FlagNotAllow | FlagMasterOnly}
		rawExcludedOps[n] = struct{}{}
		reactorSlowOps[n] = struct{}{}
	}
	for _, n := range []string{
		"CLUSTERSCAN", "REPLICAOF", "FAILOVER", "SWAPDB", "MODULE", "SENTINEL",
		"COMMANDLOG", "HOTKEYS", "SLOTSMGRTONE-ASYNC-DUMP", "SLOTSMGRTTAGONE-ASYNC-DUMP",
		"SLOTSRESTORE-ASYNC-AUTH2", "SLOTSRESTORE-ASYNC-SELECT",
	} {
		table[n] = OpInfo{n, FlagNotAllow}
	}
}

// checkedKeys 只枚举命令声明的键。是否允许多个迁移单元由 handleChecked 决定。
type checkedKeys struct {
	args []*redis.Resp
	dest *redis.Resp
}

func (k checkedKeys) first() []byte {
	if len(k.args) != 0 {
		return k.args[0].Value
	}
	return nil
}

func (k checkedKeys) policyKeys() requestKeys {
	keys := requestKeys{args: k.args, stride: 1, n: len(k.args), dest: k.dest}
	if k.dest != nil {
		keys.n++
	}
	return keys
}

func (k requestKeys) sameTag() bool {
	if k.n < 2 {
		return true
	}
	tag, has := hashTagOrKeyWithTag(k.at(0))
	for i := 1; i < k.n; i++ {
		t, h := hashTagOrKeyWithTag(k.at(i))
		if has != h || !bytes.Equal(t, tag) {
			return false
		}
	}
	return true
}

func (spec checkedCommand) resolve(name string, a []*redis.Resp) (checkedKeys, *redis.Resp) {
	var keys checkedKeys
	wrong := func() (checkedKeys, *redis.Resp) {
		return checkedKeys{}, redis.NewErrorf("ERR wrong number of arguments for '%s' command", name)
	}
	switch spec.layout {
	case keysFromCount, keysWithDestination, keysFromScript:
		index := 1
		if spec.layout != keysFromCount {
			index = 2
		}
		if len(a) <= index {
			return wrong()
		}
		// 先校验实际帧长，再切片。不能按客户端声明的数量分配。
		count, err := strconv.ParseUint(string(a[index].Value), 10, 31)
		start := index + 1
		if err != nil || count > uint64(len(a)-start) || count == 0 && spec.layout != keysFromScript {
			return checkedKeys{}, redis.NewErrorf("ERR invalid number of keys for '%s' command", name)
		}
		keys.args = a[start : start+int(count)]
		if spec.layout == keysWithDestination {
			keys.dest = a[1]
		}
	case keysPair:
		if len(a) < 3 {
			return wrong()
		}
		if name == "COPY" && len(a) > 3 && (len(a) != 4 || !streamTokenEqual(a[3].Value, "REPLACE")) {
			return checkedKeys{}, redis.NewErrorf("ERR COPY only supports the current database")
		}
		keys.args = a[1:3]
	case keysTail:
		if len(a) < 2 {
			return wrong()
		}
		keys.args = a[1:]
	case keysOrdered:
		return orderedKeys(name, a)
	case keysPFDebug:
		if len(a) != 3 || !streamSubcommandSupported(a[1].Value, []string{"GETREG", "DECODE", "ENCODING", "TODENSE"}) {
			return checkedKeys{}, redis.NewErrorf("ERR unsupported PFDEBUG subcommand")
		}
		keys.args = a[2:3]
	case keysObject:
		if len(a) != 3 {
			return wrong()
		}
		if !streamSubcommandSupported(a[1].Value, []string{"ENCODING", "REFCOUNT", "FREQ", "IDLETIME"}) {
			return checkedKeys{}, redis.NewErrorf("ERR unsupported OBJECT subcommand")
		}
		keys.args = a[2:3]
	case keysMemoryUsage:
		if len(a) < 3 || !streamTokenEqual(a[1].Value, "USAGE") {
			return checkedKeys{}, redis.NewErrorf("ERR only MEMORY USAGE is supported")
		}
		keys.args = a[2:3]
	default:
		return wrong()
	}
	return keys, nil
}

func (s *Session) handleChecked(r *Request, d *Router, spec checkedCommand) error {
	keys, resp := spec.resolve(r.OpStr, r.Multi)
	if resp != nil {
		r.Resp = resp
		return nil
	}
	if !keys.policyKeys().sameTag() {
		if r.tracking != nil || !d.config.crossSlotAllowed(r.OpStr) {
			r.Resp = redis.NewErrorf("CROSSSLOT keys in request don't share the same hash tag")
			return nil
		}
		r.Resp = s.crossSlot(r, d, keys.args)
		return nil
	}
	if r.OpStr == "FCALL" || r.OpStr == "FCALL_RO" {
		return d.callFunction(r, keys)
	}
	if spec.layout == keysFromScript {
		// 保留无键脚本的既有路由，脚本写入仍保守清除整个 DB 缓存。
		return d.handleRequestWithHotKeyCacheInvalidation(r, func() error { return d.dispatch(r) })
	}
	dispatch := func() error { return d.dispatchByHashKey(r, keys.first()) }
	if !d.hotKeyCacheEnabled() || r.OpFlag.IsReadOnly() {
		return dispatch()
	}
	if keys.dest != nil {
		return d.handleRequestWithHotKeyCacheInvalidationKeys(r, [][]byte{keys.dest.Value}, dispatch)
	}
	names := make([][]byte, len(keys.args))
	for i, a := range keys.args {
		names[i] = a.Value
	}
	return d.handleRequestWithHotKeyCacheInvalidationKeys(r, names, dispatch)
}
