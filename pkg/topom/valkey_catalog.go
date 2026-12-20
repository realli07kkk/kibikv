package topom

import (
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/realli07kkk/kibikv/internal/identifier"
	"github.com/realli07kkk/kibikv/pkg/utils/redis"
)

// CONFIG INFO 不包含默认值。这里的基线取自内置 9.2.2 的 config.c 和 server.c，
// 不能当成节点的启动值。只有同时出现在目录和节点元数据中的设置才可下发。
type valkeySetting struct {
	Type     string `json:"type"`
	Default  string `json:"default"`
	Unit     string `json:"unit"`
	Category string `json:"category"`
}

var valkeySettings = map[string]valkeySetting{
	"maxmemory":                            {"numeric", "0", "B", "内存"},
	"maxmemory-policy":                     {"enum", "noeviction", "", "内存"},
	"maxmemory-samples":                    {"numeric", "5", "", "内存"},
	"maxmemory-eviction-tenacity":          {"numeric", "10", "", "内存"},
	"maxmemory-scripts":                    {"numeric", "0", "B 或 %", "内存"},
	"maxmemory-clients":                    {"numeric", "0", "B 或 %", "内存"},
	"activedefrag":                         {"bool", "no", "", "内存"},
	"lazyfree-lazy-eviction":               {"bool", "yes", "", "内存"},
	"lazyfree-lazy-expire":                 {"bool", "yes", "", "内存"},
	"lazyfree-lazy-server-del":             {"bool", "yes", "", "内存"},
	"lazyfree-lazy-user-del":               {"bool", "yes", "", "内存"},
	"lazyfree-lazy-user-flush":             {"bool", "yes", "", "内存"},
	"maxclients":                           {"numeric", "10000", "", "连接"},
	"maxclients-reserved":                  {"numeric", "0", "", "连接"},
	"priority-subnets":                     {"string", "", "IP 或 CIDR", "连接"},
	"priority-preemptive-poll-interval-us": {"numeric", "2000", "μs", "连接"},
	"io-threads":                           {"numeric", "1", "", "调度"},
	"hz":                                   {"numeric", "10", "Hz", "调度"},
	"repl-compression":                     {"enum", "no", "", "复制"},
	"repl-backlog-size":                    {"numeric", "10485760", "B", "复制"},
	"min-replicas-to-write":                {"numeric", "0", "", "复制"},
	"min-replicas-max-lag":                 {"numeric", "10", "s", "复制"},
	"hotkeys-top-k":                        {"numeric", "0", "", "热点"},
	"hotkeys-window-seconds":               {"numeric", "1", "s", "热点"},
	"hotkeys-sampling-percentage":          {"numeric", "1", "%", "热点"},
	"latency-monitor-threshold":            {"numeric", "0", "ms", "诊断"},
	"commandlog-execution-slower-than":     {"numeric", "10000", "μs", "诊断"},
	"commandlog-request-larger-than":       {"numeric", "1048576", "B", "诊断"},
	"commandlog-reply-larger-than":         {"numeric", "1048576", "B", "诊断"},
	"commandlog-slow-execution-max-len":    {"numeric", "128", "", "诊断"},
	"commandlog-large-request-max-len":     {"numeric", "128", "", "诊断"},
	"commandlog-large-reply-max-len":       {"numeric", "128", "", "诊断"},
	"save":                                 {"special", "3600 1 300 100 60 10000", "秒 变更数", "持久化"},
	"appendonly":                           {"bool", "no", "", "持久化"},
	"appendfsync":                          {"enum", "everysec", "", "持久化"},
	"auto-aof-rewrite-percentage":          {"numeric", "100", "%", "持久化"},
	"auto-aof-rewrite-min-size":            {"numeric", "67108864", "B", "持久化"},
	"codis-rdb-export-rate-limit":          {"numeric", "0", "B/s", "备份"},
}

type valkeyMeta struct {
	Type   string   `json:"type"`
	Flags  []string `json:"flags"`
	Range  []string `json:"range,omitempty"`
	Values []string `json:"values,omitempty"`
}

var metadataToken = identifier.MustCompile(1, 64, "[a-z0-9-]+")

func metaStrings(v any, numeric bool) ([]string, bool) {
	a, ok := v.([]any)
	if !ok || len(a) > 64 {
		return nil, false
	}
	out := make([]string, 0, len(a))
	for _, raw := range a {
		s, ok := raw.(string)
		if !ok || !metadataToken.MatchString(s) {
			return nil, false
		}
		if numeric {
			if _, e := strconv.ParseInt(s, 10, 64); e != nil {
				if _, e = strconv.ParseUint(s, 10, 64); e != nil {
					return nil, false
				}
			}
		}
		out = append(out, s)
	}
	return out, true
}

func parseConfigInfo(reply any) (map[string]valkeyMeta, error) {
	rows, ok := reply.([]any)
	bad := fmt.Errorf("invalid CONFIG INFO")
	if !ok || len(rows) > len(valkeySettings) {
		return nil, bad
	}
	out := map[string]valkeyMeta{}
	for _, row := range rows {
		a, ok := row.([]any)
		if !ok || len(a)%2 != 0 || len(a) > 16 {
			return nil, bad
		}
		fields := map[string]any{}
		for i := 0; i < len(a); i += 2 {
			k, ok := a[i].(string)
			if _, dup := fields[k]; !ok || dup {
				return nil, bad
			}
			fields[k] = a[i+1]
		}
		name, _ := fields["name"].(string)
		kind, _ := fields["type"].(string)
		if _, dup := out[name]; dup || kind == "" || valkeySettings[name].Type != kind {
			return nil, bad
		}
		m := valkeyMeta{Type: kind}
		if m.Flags, ok = metaStrings(fields["flags"], false); !ok {
			return nil, bad
		}
		switch kind {
		case "enum":
			if m.Values, ok = metaStrings(fields["values"], false); !ok || len(m.Values) == 0 {
				return nil, bad
			}
		case "numeric":
			if m.Range, ok = metaStrings(fields["range"], true); !ok || len(m.Range) != 2 {
				return nil, bad
			}
		}
		// 新标记默认拒绝，不能绕过 protected、sensitive、immutable 或隐藏参数。
		if !slices.ContainsFunc(m.Flags, func(f string) bool { return f != "multi-arg" && f != "deny-loading" && f != "debug" }) {
			out[name] = m
		}
	}
	return out, nil
}

func validValkeyValue(name, v string, m valkeyMeta) bool {
	if len(v) > 1024 || strings.ContainsAny(v, "\x00\n\r") || m.Type == "" || m.Type != valkeySettings[name].Type {
		return false
	}
	switch m.Type {
	case "bool":
		return v == "yes" || v == "no"
	case "enum":
		return slices.Contains(m.Values, v)
	case "numeric":
		if len(m.Range) != 2 {
			return false
		}
		percent := name == "maxmemory-scripts" || name == "maxmemory-clients"
		if percent && strings.HasSuffix(v, "%") {
			x, e := strconv.Atoi(strings.TrimSuffix(v, "%"))
			return e == nil && x > 0 && x <= 100 && strconv.Itoa(x)+"%" == v
		}
		n, e := strconv.ParseInt(v, 10, 64)
		lo, el := strconv.ParseInt(m.Range[0], 10, 64)
		hi, eh := strconv.ParseUint(m.Range[1], 10, 64)
		if e != nil || el != nil || eh != nil || n < lo || n >= 0 && uint64(n) > hi || percent && n < 0 || strconv.FormatInt(n, 10) != v {
			return false
		}
		// 两个设置在内核回调中会被截断，拒绝不可能原样回读的目标。
		return (name != "hz" || n >= 1 && n <= 500) && (name != "repl-backlog-size" || n >= 16384)
	case "special":
		if name != "save" {
			return false
		}
		if v == "" {
			return true
		}
		fields := strings.Split(v, " ")
		if len(fields)%2 != 0 {
			return false
		}
		for i, f := range fields {
			x, e := strconv.ParseUint(f, 10, 31)
			if e != nil || i%2 == 0 && x == 0 || strconv.FormatUint(x, 10) != f {
				return false
			}
		}
		return true
	case "string":
		if name != "priority-subnets" {
			return false
		}
		if v == "" {
			return true
		}
		a := strings.FieldsFunc(v, func(r rune) bool { return r == ' ' || r == ',' || r == '\t' })
		if len(a) == 0 || strings.Contains(v, "%") {
			return false
		}
		for _, f := range a {
			if _, e := netip.ParseAddr(f); e != nil {
				if _, e = netip.ParsePrefix(f); e != nil {
					return false
				}
			}
		}
		return true
	}
	return false
}

func valkeyConfig(c *redis.Client) (map[string]valkeyMeta, map[string]string, error) {
	args := []any{"INFO"}
	for _, name := range slices.Sorted(maps.Keys(valkeySettings)) {
		args = append(args, name)
	}
	reply, e := c.Do("CONFIG", args...)
	if e != nil {
		return nil, nil, e
	}
	meta, e := parseConfigInfo(reply)
	if e != nil || len(meta) == 0 {
		return nil, nil, fmt.Errorf("unsupported CONFIG INFO")
	}
	args = []any{"GET"}
	for _, name := range slices.Sorted(maps.Keys(meta)) {
		args = append(args, name)
	}
	reply, e = c.Do("CONFIG", args...)
	if e != nil {
		return nil, nil, e
	}
	a, ok := reply.([]any)
	if !ok || len(a) != len(meta)*2 {
		return nil, nil, fmt.Errorf("incomplete CONFIG GET")
	}
	current := map[string]string{}
	for i := 0; i < len(a); i += 2 {
		name, _ := a[i].(string)
		value, ok := a[i+1].(string)
		if _, dup := current[name]; dup || !ok || meta[name].Type == "" {
			return nil, nil, fmt.Errorf("invalid CONFIG GET")
		}
		// 不把未知格式或不能作为回滚值的内容发给调用者。
		if validValkeyValue(name, value, meta[name]) {
			current[name] = value
		}
	}
	return meta, current, nil
}
