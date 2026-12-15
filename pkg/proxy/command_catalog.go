package proxy

import (
	"slices"
	"strconv"
	"strings"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

// 命令发现只描述当前实例的协议能力。账号、动态策略和多键约束仍在实际请求上校验。
type commandCatalog struct {
	config  *Config
	acl     bool
	cluster bool
}

func (d *Router) catalog() commandCatalog {
	return commandCatalog{d.config, d.aclAuthEnabled(), !d.clusterNodesDisabled()}
}

func (v commandCatalog) visible(name string) bool {
	if len(name) > 128 {
		return false
	}
	op, sub, child := strings.Cut(upperASCII(name), "|")
	info, ok := opTable[op]
	if !ok {
		if !child && v.config != nil {
			for _, name := range v.config.ProxySingleKeyExtensions {
				if op == upperASCII(name) {
					return true
				}
			}
		}
		return false
	}
	if info.Flag.IsNotAllowed() {
		enabled := conditionalCommands[op]
		if enabled == nil || !enabled(v.config) {
			return false
		}
	}
	if op == "CLUSTER" && !v.cluster || op == "ACL" && !v.acl {
		return false
	}
	if !child {
		return true
	}
	if !slices.Contains(controlledSubs[op], sub) {
		return false
	}
	switch op {
	case "CLIENT":
		switch sub {
		case "INFO", "LIST":
			return true
		case "TRACKING", "TRACKINGINFO", "CACHING", "GETREDIR":
			return v.config.ClientTrackingEnabled && v.config.RESP3Enabled
		case "UNBLOCK":
			return v.config.ClientExtensionsEnabled && v.config.ClientUnblockEnabled && (v.config.BlockingCommandsEnabled || v.config.writeBarriers())
		case "KILL":
			return v.config.ClientExtensionsEnabled && v.config.ClientKillEnabled
		default:
			return v.config.ClientExtensionsEnabled
		}
	case "CLUSTER":
		return sub == "NODES" || v.config.ClusterDiscoveryEnabled
	case "MEMORY":
		return sub == "USAGE" || v.config.MemoryExtensionsEnabled
	case "SCRIPT":
		return sub == "EXISTS" || v.config.ScriptLoadEnabled
	case "INFO":
		return v.config.GlobalInfoEnabled
	}
	return true
}

func (d *Router) commandMetadata(r *Request) error {
	view := d.catalog()
	sub := ""
	if len(r.Multi) > 1 {
		if len(r.Multi[1].Value) > 32 || !view.visible("COMMAND|"+string(r.Multi[1].Value)) {
			r.Resp = redis.NewErrorf("ERR unsupported COMMAND subcommand")
			return nil
		}
		sub = upperASCII(string(r.Multi[1].Value))
	}
	if (sub == "GETKEYS" || sub == "GETKEYSANDFLAGS") && len(r.Multi) > 2 {
		cmd := r.Multi[2].Value
		if len(cmd) > MaxOpStrLen {
			r.Resp = redis.NewErrorf("ERR Invalid command specified")
			return nil
		}
		name := upperASCII(string(cmd))
		if len(controlledSubs[name]) != 0 && name != "INFO" && len(r.Multi) > 3 {
			if len(r.Multi[3].Value) > 64 {
				r.Resp = redis.NewErrorf("ERR Invalid subcommand specified")
				return nil
			}
			name += "|" + upperASCII(string(r.Multi[3].Value))
		}
		if !view.visible(name) {
			r.Resp = redis.NewErrorf("ERR Invalid command specified")
			return nil
		}
	}
	// 原命令在业务身份的连接上执行，包括 COUNT。保留 NOPERM 等错误，不额外要求 LIST 权限。
	r.Coalesce = func() error {
		if r.Err == nil && r.Resp != nil && !r.Resp.IsError() {
			result := view.filter(sub, r.Multi, r.Resp, r.resp3)
			if result == nil {
				result = redis.NewErrorf("ERR invalid backend COMMAND reply")
			}
			r.Resp = result
		}
		return nil
	}
	return d.dispatchSlot(r, 0)
}

var proxyOnlyCommands = []string{"slotsmapping", "sentinel", "sentinel|get-master-addr-by-name", "sentinel|get-primary-addr-by-name"}

func localCommandName(name string) bool {
	return len(name) <= 64 && slices.Contains(proxyOnlyCommands, strings.ToLower(name))
}
func metadataMap(resp3 bool, a []*redis.Resp) *redis.Resp {
	if resp3 {
		return &redis.Resp{Type: redis.TypeMap, Array: a}
	}
	return redis.NewArray(a)
}

func localCommandMetadata(name string, docs, resp3 bool) *redis.Resp {
	name = strings.ToLower(name)
	children := make([]*redis.Resp, 0, 4)
	arity, summary := 3, "Return the current proxy address for a product."
	switch name {
	case "slotsmapping":
		arity, summary = -1, "Return the proxy routing table or one physical slot."
	case "sentinel":
		arity, summary = -2, "Discover a KibiKV proxy endpoint."
		for _, child := range proxyOnlyCommands[2:] {
			if docs {
				children = append(children, redis.NewBulkBytes([]byte(child)))
			}
			children = append(children, localCommandMetadata(child, docs, resp3))
		}
	}
	if docs {
		a := queryArgs("summary", summary, "group", "connection")
		if len(children) != 0 {
			a = append(a, redis.NewBulkBytes([]byte("subcommands")), metadataMap(resp3, children))
		}
		return metadataMap(resp3, a)
	}
	zero := redis.NewInt([]byte("0"))
	flags := redis.NewArray([]*redis.Resp{redis.NewString([]byte("readonly"))})
	cats := redis.NewArray([]*redis.Resp{redis.NewString([]byte("@connection"))})
	if resp3 {
		flags.Type = redis.TypeSet
		cats.Type = redis.TypeSet
	}
	return redis.NewArray([]*redis.Resp{redis.NewBulkBytes([]byte(name)), redis.NewInt([]byte(strconv.Itoa(arity))), flags, zero, zero, zero, cats, redis.NewArray([]*redis.Resp{}), redis.NewArray([]*redis.Resp{}), redis.NewArray(children)})
}

func (v commandCatalog) filter(sub string, argv []*redis.Resp, reply *redis.Resp, resp3 bool) *redis.Resp {
	switch sub {
	case "COUNT":
		if !reply.IsInt() {
			return nil
		}
		total := 0
		for k := range opTable {
			if v.visible(k) {
				total++
			}
		}
		return redis.NewInt([]byte(strconv.Itoa(total)))
	case "LIST":
		if !reply.IsArray() && reply.Type != redis.TypeSet {
			return nil
		}
		out := make([]*redis.Resp, 0, len(reply.Array))
		for _, cmd := range reply.Array {
			name := string(cmd.Value)
			if !localCommandName(name) && v.visible(name) {
				out = append(out, cmd)
			}
		}
		add := func(string) bool { return len(argv) == 2 }
		if len(argv) == 5 && len(argv[4].Value) <= 1024 {
			switch upperASCII(string(argv[3].Value)) {
			case "PATTERN":
				pattern := compileByteGlob([]byte(strings.ToLower(string(argv[4].Value))))
				budget := 65536
				add = func(k string) bool { return pattern.match([]byte(k), &budget) }
			case "ACLCAT":
				add = func(string) bool { return streamTokenEqual(argv[4].Value, "CONNECTION") }
			}
		}
		for _, name := range proxyOnlyCommands {
			if v.visible(name) && add(name) {
				out = append(out, redis.NewBulkBytes([]byte(name)))
			}
		}
		return &redis.Resp{Type: reply.Type, Array: out}
	case "", "INFO":
		var names []*redis.Resp
		if len(argv) > 2 {
			names = argv[2:]
		}
		return v.infoRows(reply, names, "", resp3)
	case "DOCS":
		return v.docsRows(reply, argv[2:], "", resp3)
	default:
		return reply
	}
}

func (v commandCatalog) infoRows(reply *redis.Resp, names []*redis.Resp, parent string, resp3 bool) *redis.Resp {
	if !reply.IsArray() || len(names) > 0 && len(names) != len(reply.Array) {
		return nil
	}
	null := redis.NewBulkBytes(nil)
	if resp3 {
		null = &redis.Resp{Type: redis.TypeNull}
	}
	out := make([]*redis.Resp, 0, len(reply.Array))
	for i, row := range reply.Array {
		if len(names) > 0 {
			name := string(names[i].Value)
			if !v.visible(name) {
				out = append(out, null)
				continue
			}
			if localCommandName(name) {
				out = append(out, localCommandMetadata(name, false, resp3))
				continue
			}
			if row.Type == redis.TypeNull || row.IsBulkBytes() && row.Value == nil {
				out = append(out, null)
				continue
			}
		}
		if !row.IsArray() || len(row.Array) != 10 || !row.Array[0].IsBulkBytes() {
			return nil
		}
		name := string(row.Array[0].Value)
		if len(names) > 0 && !strings.EqualFold(name, string(names[i].Value)) {
			return nil
		}
		if !v.visible(name) || localCommandName(name) {
			continue
		}
		if parent != "" && (!strings.HasPrefix(name, parent+"|") || len(row.Array[9].Array) > 0) {
			return nil
		}
		fields := slices.Clone(row.Array)
		if len(fields[9].Array) > 0 {
			fields[9] = v.infoRows(fields[9], nil, name, resp3)
			if fields[9] == nil {
				return nil
			}
		}
		if name == "slotsinfo" {
			fields[1] = redis.NewInt([]byte("2"))
		}
		if name == "touch" {
			// TOUCH 在代理按写处理，提示客户端不要将它交给只读路由。
			flags := slices.Clone(fields[2].Array)
			for j, x := range flags {
				if string(x.Value) == "readonly" {
					flags[j] = redis.NewString([]byte("write"))
				}
			}
			fields[2] = &redis.Resp{Type: fields[2].Type, Array: flags}
		}
		out = append(out, redis.NewArray(fields))
	}
	if len(names) == 0 && parent == "" {
		for _, key := range proxyOnlyCommands[:2] {
			if v.visible(key) {
				out = append(out, localCommandMetadata(key, false, resp3))
			}
		}
	}
	return redis.NewArray(out)
}

func (v commandCatalog) docsRows(reply *redis.Resp, names []*redis.Resp, parent string, resp3 bool) *redis.Resp {
	if !reply.IsArray() && reply.Type != redis.TypeMap || len(reply.Array)%2 != 0 {
		return nil
	}
	out := make([]*redis.Resp, 0, len(reply.Array))
	for i := 0; i < len(reply.Array); i += 2 {
		key, row := reply.Array[i], reply.Array[i+1]
		name := string(key.Value)
		if !v.visible(name) || localCommandName(name) {
			continue
		}
		if !row.IsArray() && row.Type != redis.TypeMap || len(row.Array)%2 != 0 || parent != "" && !strings.HasPrefix(name, parent+"|") {
			return nil
		}
		fields := slices.Clone(row.Array)
		for j := 0; j < len(fields); j += 2 {
			if string(fields[j].Value) != "subcommands" {
				continue
			}
			if parent != "" {
				return nil
			}
			fields[j+1] = v.docsRows(fields[j+1], nil, name, resp3)
			if fields[j+1] == nil {
				return nil
			}
		}
		out = append(out, key, &redis.Resp{Type: row.Type, Array: fields})
	}
	if parent == "" {
		for _, k := range proxyOnlyCommands {
			if !v.visible(k) {
				continue
			}
			requested := len(names) == 0 && !strings.Contains(k, "|") || slices.ContainsFunc(names, func(x *redis.Resp) bool { return strings.EqualFold(string(x.Value), k) })
			if requested {
				out = append(out, redis.NewBulkBytes([]byte(k)), localCommandMetadata(k, true, resp3))
			}
		}
	}
	return metadataMap(resp3, out)
}
