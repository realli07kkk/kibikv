package proxy

import (
	"bytes"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

// orderedKeys 按内核语法消费选项，成员、模式或目标本身都可能叫 STORE。
// 只接受完整标记，避免含 NUL 的选项在内核按 C 字符串解析时改变键位置。
func orderedKeys(name string, a []*redis.Resp) (checkedKeys, *redis.Resp) {
	start := 2
	switch name {
	case "GEORADIUS":
		start = 6
	case "GEORADIUSBYMEMBER":
		start = 5
	}
	syntax := func() (checkedKeys, *redis.Resp) { return checkedKeys{}, redis.NewErrorf("ERR syntax error") }
	if len(a) < start {
		return syntax()
	}
	keys := checkedKeys{args: a[1:2]}
	geo := start != 2
	source, tagged := hashTagOrKeyWithTag(keys.first())
	for i := start; i < len(a); i++ {
		opt := a[i].Value
		switch {
		case streamTokenEqual(opt, "ASC"), streamTokenEqual(opt, "DESC"):
		case !geo && streamTokenEqual(opt, "ALPHA"):
		case geo && streamSubcommandSupported(opt, []string{"WITHDIST", "WITHCOORD", "WITHHASH", "ANY"}):
		case geo && streamTokenEqual(opt, "COUNT") && i+1 < len(a):
			i++
		case !geo && streamTokenEqual(opt, "LIMIT") && i+2 < len(a):
			i += 2
		case !geo && (streamTokenEqual(opt, "GET") || streamTokenEqual(opt, "BY")) && i+1 < len(a):
			i++
			// 内核替换第一个星号。仅在替换点之前已闭合同一标签时，
			// 任意二进制成员（含花括号）都不会改变迁移单元。
			pattern := a[i].Value
			if pos := bytes.IndexByte(pattern, '*'); pos >= 0 {
				tag, fixed := hashTagOrKeyWithTag(pattern[:pos])
				if !fixed || !tagged || !bytes.Equal(tag, source) {
					return checkedKeys{}, redis.NewErrorf("CROSSSLOT SORT patterns must include the source hash tag before '*'")
				}
			}
		case name != "SORT_RO" && (streamTokenEqual(opt, "STORE") || geo && streamTokenEqual(opt, "STOREDIST")) && keys.dest == nil && i+1 < len(a):
			i++
			keys.dest = a[i]
		default:
			return syntax()
		}
	}
	return keys, nil
}
