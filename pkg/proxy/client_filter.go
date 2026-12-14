package proxy

import (
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
	"github.com/realli07kkk/kibikv/pkg/utils/log"
)

type clientPredicate struct {
	field, value string
	negative     bool
	number       int64
	ip           netip.Addr
}
type clientFilter struct {
	ids      []int64
	exclude  map[int64]bool
	fields   []clientPredicate
	skipSelf bool
}

func parseClientFilters(caller *Session, args []*redis.Resp, kill bool) (clientFilter, *redis.Resp) {
	f := clientFilter{skipSelf: kill}
	bad := func() (clientFilter, *redis.Resp) { return clientFilter{}, redis.NewErrorf("ERR syntax error") }
	seen := map[string]bool{}
	for len(args) > 0 {
		if len(args) < 2 || len(args[0].Value) > 16 {
			return bad()
		}
		token := upperASCII(string(args[0].Value))
		if seen[token] {
			return bad()
		}
		seen[token] = true
		field, negative := strings.CutPrefix(token, "NOT-")
		args = args[1:]
		if field == "ID" {
			var ids []int64
			for len(args) > 0 {
				id, e := redis.Btoi64(args[0].Value)
				if e != nil {
					break
				}
				if kill && id <= 0 {
					return bad()
				}
				ids = append(ids, id)
				args = args[1:]
			}
			if len(ids) == 0 {
				return f, redis.NewErrorf("ERR Invalid client ID")
			}
			if negative {
				f.exclude = make(map[int64]bool, len(ids))
				for _, id := range ids {
					f.exclude[id] = true
				}
			} else {
				f.ids = ids
			}
			continue
		}
		if len(args[0].Value) == 0 || len(args[0].Value) > 512 {
			return bad()
		}
		p := clientPredicate{field: field, negative: negative, value: string(args[0].Value)}
		args = args[1:]
		switch field {
		case "SKIPME":
			if negative {
				return bad()
			}
			switch upperASCII(p.value) {
			case "YES":
				f.skipSelf = true
			case "NO":
				f.skipSelf = kill // 保留 KibiKV 不允许协议自杀的约束。
			default:
				return bad()
			}
			continue
		case "TYPE":
			p.value = strings.ToLower(p.value)
			switch p.value {
			case "normal", "pubsub", "primary", "master", "replica", "slave":
			default:
				return f, redis.NewErrorf("ERR Unknown client type '%s'", errorToken([]byte(p.value)))
			}
		case "USER", "ADDR", "LADDR", "NAME", "LIB-NAME", "LIB-VER":
		case "IP":
			addr, e := netip.ParseAddr(p.value)
			if e != nil || addr.Zone() != "" {
				return bad()
			}
			p.ip = addr.Unmap()
		case "DB", "MAXAGE", "IDLE":
			n, e := strconv.ParseInt(p.value, 10, 64)
			if e != nil || n < 0 {
				return bad()
			}
			if field == "DB" {
				if caller != nil && caller.config != nil && n >= int64(caller.config.BackendNumberDatabases) {
					return bad()
				}
			} else if negative || n == 0 {
				return bad()
			}
			p.number = n
		case "FLAGS", "CAPA":
			allowed := "OSMPxbtRBdcuAUreThIiEHN"
			if field == "CAPA" {
				allowed = "r"
			}
			for _, r := range p.value {
				if !strings.ContainsRune(allowed, r) {
					return bad()
				}
			}
		default:
			return bad()
		}
		f.fields = append(f.fields, p)
	}
	if kill && len(f.ids) == 0 && len(f.exclude) == 0 && len(f.fields) == 0 {
		return bad()
	}
	return f, nil
}

func (p clientPredicate) matches(e *clientListEntry) bool {
	switch p.field {
	case "TYPE":
		pubsub := strings.Contains(e.Flags, "P")
		return p.value == "pubsub" && pubsub || p.value == "normal" && !pubsub
	case "USER":
		return e.User == p.value
	case "ADDR":
		return e.Addr == p.value
	case "LADDR":
		return e.LAddr == p.value
	case "NAME":
		return e.Name == p.value
	case "LIB-NAME":
		return e.Library == p.value
	case "LIB-VER":
		return e.Version == p.value
	case "IP":
		addr, err := netip.ParseAddrPort(e.Addr)
		return err == nil && addr.Port() != 0 && addr.Addr().Unmap() == p.ip
	case "DB":
		return int64(e.DB) == p.number
	case "MAXAGE":
		return e.Age >= p.number
	case "IDLE":
		return e.Idle >= p.number
	case "FLAGS":
		for _, f := range p.value {
			if !strings.ContainsRune(e.Flags, f) {
				return false
			}
		}
		return true
	case "CAPA":
		return false // Proxy 未协商原生集群重定向能力 r。
	}
	return false
}

// 列表和断连共享筛选逻辑。正向 ID 保留请求顺序和重复项，终止请求由 requestDisconnect 去重。
func (r *clientSessionRegistry) visitClients(caller *Session, f clientFilter, visit func(*Session, clientListEntry)) {
	var sessions []*Session
	if len(f.ids) > 0 {
		sessions = r.snapshotByIDs(f.ids)
	} else {
		sessions = r.snapshot()
	}
	now := time.Now()
next:
	for _, s := range sessions {
		if caller != nil && (s.owner != caller.owner || s == caller && f.skipSelf) || f.exclude[s.Id] {
			continue
		}
		entry := s.clientListEntry(now)
		for _, p := range f.fields {
			if p.matches(&entry) == p.negative {
				continue next
			}
		}
		visit(s, entry)
	}
}

func (r *clientSessionRegistry) killClients(s *Session, args []*redis.Resp) *redis.Resp {
	legacy := len(args) == 1
	if legacy {
		args = []*redis.Resp{redis.NewBulkBytes([]byte("ADDR")), args[0]}
	}
	if !s.config.ClientKillFilterEnabled && (len(args) != 2 || !streamTokenEqual(args[0].Value, "ID") && !streamTokenEqual(args[0].Value, "ADDR")) {
		return redis.NewErrorf("NOPERM CLIENT KILL filters disabled")
	}
	f, err := parseClientFilters(s, args, true)
	if err != nil {
		return err
	}
	var count int64
	r.visitClients(s, f, func(other *Session, _ clientListEntry) {
		if other != s && other.requestDisconnect() {
			count++
			log.Warnf("CLIENT KILL caller=%d target=%d", s.Id, other.Id)
		}
	})
	if legacy {
		if count == 0 {
			return redis.NewErrorf("ERR No such client")
		}
		return RespOK
	}
	return redis.NewInt(strconv.AppendInt(nil, count, 10))
}
