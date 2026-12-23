package proxy

import (
	"math"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

func sameTagWritesEnabled(c *Config) bool { return c.SameTagWritesEnabled }

// 只枚举真实的键。MSETNX 的值、BITOP 操作名和 RESTORE 的二进制内容不得用于策略匹配。
func guardedWriteKeys(op string, a []*redis.Resp) (requestKeys, bool) {
	switch op {
	case "RENAME", "RENAMENX":
		if len(a) == 3 {
			return requestKeys{args: a[1:], n: 2, stride: 1}, true
		}
	case "SLOTSRESTORE":
		if len(a) >= 4 && (len(a)-1)%3 == 0 {
			return requestKeys{args: a[1:], n: (len(a) - 1) / 3, stride: 3}, true
		}
	case "MSETEX":
		if len(a) >= 4 {
			count, ok := decimalUint(a[1].Value)
			if ok && count > 0 && count <= uint64((len(a)-2)/2) {
				// 只取声明的键值对，剩余条件与 TTL 选项交给内核验证。
				return requestKeys{args: a[2 : 2+int(count)*2], n: int(count), stride: 2}, true
			}
		}
	case "MSETNX":
		if len(a) >= 3 && len(a)%2 == 1 {
			return requestKeys{args: a[1:], n: len(a) / 2, stride: 2}, true
		}
	case "BITOP":
		if len(a) >= 4 && (streamSubcommandSupported(a[1].Value, []string{"AND", "OR", "XOR"}) || len(a) == 4 && streamTokenEqual(a[1].Value, "NOT")) {
			return requestKeys{args: a[2:], n: len(a) - 2, stride: 1}, true
		}
	case "RESTORE":
		if len(a) >= 4 {
			return requestKeys{args: a[1:2], n: 1, stride: 1}, true
		}
	}
	return requestKeys{}, false
}

// TTL、替换和淘汰参数在投递前校验。格式版本、校验和与反序列化由目标主库核对。
func validateRestore(a []*redis.Resp, allowReplace bool) *redis.Resp {
	if ttl, ok := decimalUint(a[2].Value); !ok || ttl > math.MaxInt64 {
		return redis.NewErrorf("ERR invalid RESTORE TTL")
	}
	if len(a[3].Value) > 16<<20 || len(a[3].Value) < 10 {
		return redis.NewErrorf("ERR invalid RESTORE payload length")
	}
	var replace, abs, eviction bool
	for i := 4; i < len(a); i++ {
		arg := a[i].Value
		switch {
		case !replace && streamTokenEqual(arg, "REPLACE"):
			if !allowReplace {
				return redis.NewErrorf("ERR RESTORE REPLACE is disabled")
			}
			replace = true
		case !abs && streamTokenEqual(arg, "ABSTTL"):
			abs = true
		case !eviction && i+1 < len(a) && (streamTokenEqual(arg, "IDLETIME") || streamTokenEqual(arg, "FREQ")):
			i++
			value, ok := decimalUint(a[i].Value)
			if !ok || value > math.MaxInt64 || streamTokenEqual(arg, "FREQ") && value > 255 {
				return redis.NewErrorf("ERR invalid RESTORE eviction parameter")
			}
			eviction = true
		default:
			return redis.NewErrorf("ERR syntax error")
		}
	}
	return nil
}

func (d *Router) guardedWrite(r *Request) error {
	p := r.commandPlan()
	keys, ok := p.keys, p.valid
	switch {
	case !ok:
		r.Resp = redis.NewErrorf("ERR invalid arguments for '%s' command", r.OpStr)
		return nil
	case r.OpStr == "SLOTSRESTORE":
		// 历史恢复工具允许同一物理 slot 的多组记录。只在稳定主库执行，slot 迁移时不能跨 tag。
		slot := Hash(keys.at(0)) % MaxSlotNum
		for i := 1; i < keys.n; i++ {
			if Hash(keys.at(i))%MaxSlotNum != slot {
				r.Resp = redis.NewErrorf("CROSSSLOT SLOTSRESTORE keys must belong to the same slot")
				return nil
			}
		}
	case !keys.sameTag():
		r.Resp = redis.NewErrorf("CROSSSLOT keys in request don't share the same hash tag")
		return nil
	case r.OpStr == "RESTORE":
		if e := validateRestore(r.Multi, d.config.RestoreReplaceEnabled); e != nil {
			r.Resp = e
			return nil
		}
	}
	id := int(Hash(keys.at(0)) % MaxSlotNum)
	q, e := d.primaryQuery(r, id, d.topoVersion.Load())
	if e != nil {
		r.Resp = e
		return nil
	}
	push := func() error {
		// 完整命令只入队一次。由 setResponse 在后端回复或失败时释放 slot 屏障。
		r.SlotStripe = q.stripe
		if r.latency != nil {
			r.latency.slot = id
		}
		r.mirrorRouted = true
		q.backend.PushBack(r)
		return nil
	}
	if !d.hotKeyCacheEnabled() {
		return push()
	}
	count := keys.n
	if r.OpStr == "BITOP" {
		count = 1
	}
	changed := make([][]byte, count)
	for i := range count {
		changed[i] = keys.at(i)
	}
	return d.handleRequestWithHotKeyCacheInvalidationKeys(r, changed, push)
}
