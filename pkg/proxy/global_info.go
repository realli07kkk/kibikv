package proxy

import (
	"bytes"
	"fmt"
	"math"
	"math/big"
	"slices"
	"strconv"
	"strings"

	"github.com/realli07kkk/kibikv/pkg/proxy/redis"
)

// 只汇总可相加的指标，排除地址、进程、复制 ID、两端口令以及含义不同的百分比和峰值。
var infoSections = [...]struct {
	name   string
	fields []string
}{
	{"Clients", []string{"connected_clients", "maxclients", "blocked_clients"}},
	{"Memory", []string{"used_memory", "used_memory_rss", "used_memory_dataset", "maxmemory"}},
	{"Stats", []string{"total_connections_received", "total_commands_processed", "instantaneous_ops_per_sec", "total_net_input_bytes", "total_net_output_bytes", "rejected_connections", "expired_keys", "evicted_keys", "keyspace_hits", "keyspace_misses"}},
	{"Keyspace", nil},
}

type infoSelection struct {
	args     []*redis.Resp
	sections []int
	db       string
}

func selectInfo(r *Request) (infoSelection, bool) {
	x := infoSelection{db: "db" + strconv.Itoa(int(r.Database))}
	opts := r.Multi[2:]
	if len(opts) > len(infoSections) {
		return x, false
	}
	all := len(opts) == 0 || len(opts) == 1 && bytes.EqualFold(opts[0].Value, []byte("all"))
	args := []string{"INFO"}
	for i, s := range infoSections {
		if all || slices.ContainsFunc(opts, func(a *redis.Resp) bool { return bytes.EqualFold(a.Value, []byte(s.name)) }) {
			x.sections = append(x.sections, i)
			args = append(args, strings.ToLower(s.name))
		}
	}
	x.args = queryArgs(args...)
	return x, all || len(opts) == len(x.sections)
}

type primaryInfo struct {
	metrics            map[string]uint64
	keys, expires, ttl uint64
}

func (p *primaryInfo) keyspace(raw string) bool {
	got := map[string]bool{}
	for pair := range strings.SplitSeq(raw, ",") {
		name, value, ok := strings.Cut(pair, "=")
		if !ok || got[name] {
			return false
		}
		var field *uint64
		switch name {
		case "keys":
			field = &p.keys
		case "expires":
			field = &p.expires
		case "avg_ttl":
			field = &p.ttl
		default:
			continue
		}
		n, err := strconv.ParseUint(value, 10, 63)
		if err != nil {
			return false
		}
		*field = n
		got[name] = true
	}
	return len(got) == 3 && p.expires <= p.keys
}

func (x infoSelection) parse(b []byte) (primaryInfo, bool) {
	p := primaryInfo{metrics: map[string]uint64{}}
	if len(b) == 0 || len(b) > 512<<10 {
		return p, false
	}
	var headers [len(infoSections)]bool
	cur := -1
	foundKeys := false
	for line := range strings.SplitSeq(string(b), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if line == "" {
			continue
		}
		if name, ok := strings.CutPrefix(line, "# "); ok {
			cur = -1
			for _, i := range x.sections {
				if infoSections[i].name == name {
					if headers[i] {
						return p, false
					}
					headers[i] = true
					cur = i
				}
			}
			continue
		}
		if cur < 0 {
			continue
		}
		name, v, ok := strings.Cut(line, ":")
		if !ok {
			return p, false
		}
		if infoSections[cur].name == "Keyspace" {
			if name == x.db {
				if foundKeys || !p.keyspace(v) {
					return p, false
				}
				foundKeys = true
			}
		} else if idx := slices.Index(infoSections[cur].fields, name); idx >= 0 {
			// 使用静态字段名，不能因保留短子串而意外持有整份后端回复。
			name = infoSections[cur].fields[idx]
			if _, found := p.metrics[name]; found {
				return p, false
			}
			n, e := strconv.ParseUint(v, 10, 63)
			if e != nil {
				return p, false
			}
			p.metrics[name] = n
		}
	}
	for _, i := range x.sections {
		if !headers[i] {
			return p, false
		}
		for _, name := range infoSections[i].fields {
			if _, ok := p.metrics[name]; !ok {
				return p, false
			}
		}
	}
	return p, true
}

func (x infoSelection) combine(nodes []primaryInfo) *redis.Resp {
	var b bytes.Buffer
	fmt.Fprintf(&b, "# Aggregate\r\nprimary_count:%d\r\nslot_count:%d\r\n", len(nodes), MaxSlotNum)
	overflow := func() *redis.Resp { return redis.NewErrorf("ERR aggregated INFO counter overflow") }
	for _, i := range x.sections {
		s := infoSections[i]
		fmt.Fprintf(&b, "\r\n# %s\r\n", s.name)
		for _, name := range s.fields {
			var total uint64
			var unlimited int
			for _, p := range nodes {
				v := p.metrics[name]
				if v > math.MaxInt64-total {
					return overflow()
				}
				total += v
				if name == "maxmemory" && v == 0 {
					unlimited++
				}
			}
			// 只要一台未设上限，部分主库的上限之和就不是整个集群的上限。
			if name == "maxmemory" {
				if unlimited > 0 {
					total = 0
				}
				fmt.Fprintf(&b, "unlimited_primaries:%d\r\n", unlimited)
			}
			fmt.Fprintf(&b, "%s:%d\r\n", name, total)
		}
		if s.name == "Keyspace" {
			var weighted, tmp, n big.Int
			var keys, expires uint64
			for _, p := range nodes {
				if p.keys > math.MaxInt64-keys {
					return overflow()
				}
				keys += p.keys
				expires += p.expires
				tmp.SetUint64(p.ttl)
				tmp.Mul(&tmp, n.SetUint64(p.expires))
				weighted.Add(&weighted, &tmp)
			}
			if expires > 0 {
				weighted.Quo(&weighted, n.SetUint64(expires))
			}
			fmt.Fprintf(&b, "%s:keys=%d,expires=%d,avg_ttl=%d\r\n", x.db, keys, expires, weighted.Uint64())
		}
	}
	return redis.NewBulkBytes(b.Bytes())
}

func (d *Router) globalInfo(r *Request) *redis.Resp {
	x, ok := selectInfo(r)
	if !ok {
		return redis.NewErrorf("ERR INFO AGGREGATE expects ALL or a list of CLIENTS MEMORY STATS KEYSPACE")
	}
	if !d.beginGlobal() {
		return redis.NewErrorf("BUSY global query limit reached")
	}
	defer d.globalActive.Add(-1)
	plan, e := d.planPrimaries()
	if e != nil {
		return e
	}
	nodes := make([]primaryInfo, len(plan.nodes))
	if err := plan.each(d, r, func(i int, q *primaryQuery) *redis.Resp {
		v := q.call(x.args)
		if v.IsError() {
			return v
		}
		if v.IsBulkBytes() {
			if n, ok := x.parse(v.Value); ok {
				nodes[i] = n
				return nil
			}
		}
		return redis.NewErrorf("ERR incomplete or invalid primary INFO")
	}); err != nil {
		return err
	}
	return x.combine(nodes)
}
