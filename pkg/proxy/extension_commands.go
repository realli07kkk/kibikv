package proxy

import (
	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
	"github.com/realli07kkk/kibikv/pkg/utils/errors"
)

// 扩展声明只授权一个 argv[1] 键。规则按实例持有，不改变全局内核表和已有 @UNKNOWN 策略。
// 未审核扩展保留 MayWrite、主库、完整 AST、禁用事务和跟踪的保守约束。
func (c *Config) extensionTable() (map[string]struct{}, error) {
	switch c.ProxyUnknownCommands {
	case "", "legacy", "reject":
	default:
		return nil, errors.New("proxy_unknown_commands must be legacy or reject")
	}
	if len(c.ProxySingleKeyExtensions) == 0 {
		return nil, nil
	}
	if len(c.ProxySingleKeyExtensions) > 256 {
		return nil, errors.New("too many single-key extensions")
	}
	out := make(map[string]struct{}, len(c.ProxySingleKeyExtensions))
	for _, v := range c.ProxySingleKeyExtensions {
		if len(v) == 0 || len(v) > MaxOpStrLen {
			return nil, errors.New("invalid single-key extension name")
		}
		for i := range len(v) {
			if charmap[v[i]] == 0 && v[i] != '.' {
				return nil, errors.New("invalid single-key extension name")
			}
		}
		name := upperASCII(v)
		if _, builtin := opTable[name]; builtin {
			return nil, errors.Errorf("extension %s shadows a built-in command", name)
		}
		if _, exists := out[name]; exists {
			return nil, errors.Errorf("duplicate single-key extension %s", name)
		}
		out[name] = struct{}{}
	}
	return out, nil
}

func (d *Router) checkExtension(r *Request) *redis.Resp {
	_, r.extension = d.extensions[r.OpStr]
	if r.extension {
		if len(r.Multi) < 2 {
			return redis.NewErrorf("ERR extension requires one routing key")
		}
		return nil
	}
	if d.config.ProxyUnknownCommands == "reject" {
		return redis.NewErrorf("ERR unregistered extension command")
	}
	return nil
}
