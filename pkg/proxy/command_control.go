package proxy

import (
	"cmp"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/realli07kkk/kibikv/pkg/utils/httpx"
)

const CommandControlPolicy = "command-control"
const commandDenied = "NOPERM command denied by proxy policy"

type CommandRule struct {
	RuleScope
	Action   string       `json:"action"`
	Commands []string     `json:"commands,omitempty"`
	Match    RequestMatch `json:"match"`
}

type commandRule struct {
	CommandRule
	matcher requestMatcher
	names   map[string]bool
	subs    map[string][]string
	hits    atomic.Uint64
}
type commandPolicy struct{ rules []*commandRule }

// 只有下列命令会解析子命令。不要将普通键或值当作命令名。
var controlledSubs = map[string][]string{
	"CLIENT":   {"KILL", "UNBLOCK", "TRACKING", "TRACKINGINFO", "CACHING", "GETREDIR", "LIST", "ID", "INFO", "GETNAME", "SETNAME", "SETINFO"},
	"ACL":      {"WHOAMI"},
	"CLUSTER":  {"NODES", "SLOTS", "INFO", "KEYSLOT", "SHARDS"},
	"SENTINEL": {"GET-MASTER-ADDR-BY-NAME", "GET-PRIMARY-ADDR-BY-NAME"},
	"PUBSUB":   {"CHANNELS", "NUMSUB", "NUMPAT", "SHARDCHANNELS", "SHARDNUMSUB", "HELP"},
	"COMMAND":  {"COUNT", "LIST", "INFO", "DOCS", "GETKEYS", "GETKEYSANDFLAGS", "HELP"},
	"SCRIPT":   {"LOAD", "EXISTS"},
	"FUNCTION": {"LIST", "STATS"},
	"XGROUP":   {"CREATE", "CREATECONSUMER", "DELCONSUMER", "DESTROY", "SETID"},
	"XINFO":    {"STREAM", "GROUPS", "CONSUMERS"},
	"MEMORY":   {"USAGE", "STATS", "DOCTOR", "HELP"},
	"OBJECT":   {"ENCODING", "REFCOUNT", "IDLETIME", "FREQ", "HELP"},
	"INFO":     {"AGGREGATE"},
}

func (r *commandRule) add(selector string) error {
	name := upperASCII(selector)
	if r.names[name] {
		return fmt.Errorf("duplicate command")
	}
	switch name {
	case "@WRITE", "@READ", "@ALL", "@SCRIPT", "@UNKNOWN":
		if name == "@UNKNOWN" && r.matcher.keyed {
			return fmt.Errorf("unknown commands have no declared keys")
		}
	default:
		op, sub, has := strings.Cut(name, "|")
		info, ok := opTable[op]
		if !ok || op == "AUTH" || op == "QUIT" || info.Flag.IsNotAllowed() && conditionalCommands[op] == nil {
			return fmt.Errorf("command unavailable for dynamic control")
		}
		if has {
			if !slices.Contains(controlledSubs[op], sub) {
				return fmt.Errorf("unsupported subcommand")
			}
			if op == "SENTINEL" {
				r.subs[op] = controlledSubs[op]
			} else {
				r.subs[op] = append(r.subs[op], sub)
			}
		}
	}
	r.names[name] = true
	return nil
}
func compileCommandPolicy(data []byte) (*commandPolicy, error) {
	var specs []CommandRule
	if e := httpx.DecodeStrictJSON(data, &specs); e != nil {
		return nil, e
	}
	if len(specs) > maxPolicyRules {
		return nil, fmt.Errorf("too many command rules")
	}
	ids := map[string]bool{}
	p := new(commandPolicy)
	for i, s := range specs {
		if e := s.validate(ids); e != nil {
			return nil, fmt.Errorf("rule %d: %w", i+1, e)
		}
		if s.Action != "allow" && s.Action != "deny" {
			return nil, fmt.Errorf("expected allow or deny")
		}
		matcher, e := compileMatch(s.Match)
		if e != nil {
			return nil, fmt.Errorf("rule %d: %w", i+1, e)
		}
		// 多键命令只命中一个键时，不能用它为其他键申请豁免。
		if s.Action == "allow" && matcher.keyed {
			return nil, fmt.Errorf("command exceptions cannot match key, slot or group")
		}
		selectors := s.Commands
		if s.Match.Command != "" {
			if len(selectors) > 0 {
				return nil, fmt.Errorf("choose match.command or commands")
			}
			selectors = []string{s.Match.Command}
		}
		if len(selectors) == 0 || len(selectors) > 64 {
			return nil, fmt.Errorf("command rule requires 1-64 selectors")
		}
		r := &commandRule{CommandRule: s, matcher: matcher, names: make(map[string]bool), subs: make(map[string][]string)}
		for _, name := range selectors {
			if e := r.add(name); e != nil {
				return nil, fmt.Errorf("rule %d: %w", i+1, e)
			}
		}
		p.rules = append(p.rules, r)
	}
	slices.SortStableFunc(p.rules, func(a, b *commandRule) int { return cmp.Compare(b.Priority, a.Priority) })
	return p, nil
}
func (p *commandPolicy) install(d *Router, token string) {
	old := map[string]*commandRule{}
	if prev := d.commands.Load(); prev != nil {
		for _, r := range prev.rules {
			old[r.ID] = r
		}
	}
	active := p.rules[:0]
	for _, r := range p.rules {
		if !r.applies(token) {
			continue
		}
		if prev := old[r.ID]; prev != nil && reflect.DeepEqual(prev.CommandRule, r.CommandRule) {
			r = prev
		}
		active = append(active, r)
	}
	p.rules = active
	if len(active) == 0 {
		d.commands.Store(nil)
	} else {
		d.commands.Store(p)
	}
}
func (p *commandPolicy) counters() []RuleCounters {
	v := make([]RuleCounters, 0, len(p.rules))
	for _, r := range p.rules {
		x := RuleCounters{ID: r.ID, Matched: r.hits.Load()}
		if r.Action == "deny" {
			if r.Mode == "observe" {
				x.WouldReject = x.Matched
			} else {
				x.Rejected = x.Matched
			}
		}
		v = append(v, x)
	}
	return v
}
func (c *commandRule) selected(r *Request) bool {
	op := r.OpStr
	_, known := opTable[op]
	if known && c.names[op] || c.names["@ALL"] || c.names["@WRITE"] && !r.IsReadOnly() || c.names["@READ"] && r.IsReadOnly() {
		return true
	}
	if !known && c.names["@UNKNOWN"] {
		return true
	}
	if c.names["@SCRIPT"] && (op == "SCRIPT" || op == "FUNCTION" || checkedCommands[op].layout == keysFromScript) {
		return true
	}
	for _, sub := range c.subs[op] {
		if len(r.Multi) > 1 && streamTokenEqual(r.Multi[1].Value, sub) {
			return true
		}
	}
	return false
}
func (p *commandPolicy) allow(f *requestFacts, now int64) bool {
	var observed, enforced bool
	allowed := true
	for _, r := range p.rules {
		hit := &enforced
		if r.Mode == "observe" {
			hit = &observed
		}
		if *hit || !r.active(now) || !r.selected(f.r) || !r.matcher.matches(f) {
			continue
		}
		*hit = true
		r.hits.Add(1)
		if r.Mode == "enforce" {
			allowed = r.Action == "allow"
		}
		if observed && enforced {
			break
		}
	}
	return allowed
}
