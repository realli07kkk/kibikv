package topom

import (
	stdcontext "context"
	"fmt"
	"maps"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/utils/redis"
)

// 所有地址取自同一个拓扑快照。保留刚刚核过 run_id 的连接，消除校验后再拨号的窗口。
type failoverInspection struct {
	primary     string
	offset      int64
	ids         map[string]string
	info        map[string]map[string]string
	clients     map[string]*redis.Client
	sentinel    *redis.Client
	sentinelIDs []string
	epoch       int64
	wait        int64
	cascaded    map[string]bool
}

func (v *failoverInspection) matchesPlan(p *models.PlannedFailover, sentinelIDs []string) bool {
	return slices.Equal(v.sentinelIDs, sentinelIDs) && v.primary == p.Source && v.epoch == p.Epoch && v.info[v.primary]["master_replid"] == p.ReplID && v.offset >= p.Offset && maps.Equal(v.ids, p.RunIDs)
}

func (v *failoverInspection) close() {
	for _, c := range v.clients {
		c.Close()
	}
	if v.sentinel != nil {
		v.sentinel.Close()
	}
}

func (c *context) hasPlannedFailover() bool {
	for _, g := range c.group {
		if g != nil && g.Promoting.Planned != nil {
			return true
		}
	}
	return false
}

func checkFailoverGroup(ctx *context, gid int, pending bool) (*models.Group, error) {
	g, e := ctx.getGroup(gid)
	if e != nil {
		return nil, e
	}
	if len(g.Servers) < 2 || g.PitrJobID != "" || g.OutOfSync || !pending && g.Promoting.State != "" ||
		pending && (g.Promoting.Planned == nil || g.Promoting.State != models.ActionPrepared && g.Promoting.State != models.ActionFinished) {
		return nil, fmt.Errorf("group unavailable, check membership, sync, maintenance and promotion")
	}
	// 其他组的变更可能使全局标记变脏，已锁组仍逐台复核本组的真实监控状态。
	if !pending && len(ctx.sentinel.Servers) > 0 && ctx.sentinel.OutOfSync {
		return nil, fmt.Errorf("Sentinel configuration is out of sync")
	}
	if e := ctx.checkProxyRouting(); e != nil {
		return nil, e
	}
	seen := map[string]bool{}
	for _, x := range g.Servers {
		if x == nil || x.Addr == "" || seen[x.Addr] || x.Action.State == models.ActionPending || x.Action.State == models.ActionSyncing {
			return nil, fmt.Errorf("invalid membership or active replication action")
		}
		seen[x.Addr] = true
	}
	for _, m := range ctx.getSlotMappingsByGroupId(gid) {
		if m.Action.State != "" {
			return nil, fmt.Errorf("group has pending slot changes")
		}
	}
	return g, nil
}

func (s *Topom) inspectFailover(ctx stdcontext.Context, g *models.Group, sentinels []string, issuing bool) (*failoverInspection, error) {
	v := &failoverInspection{ids: map[string]string{}, info: map[string]map[string]string{}, clients: map[string]*redis.Client{}, cascaded: map[string]bool{}, wait: 15}
	ok := false
	defer func() {
		if !ok {
			v.close()
		}
	}()
	type sample struct {
		c *redis.Client
		m map[string]string
	}
	rows := make([]sample, len(g.Servers))
	engineParallel(ctx, len(rows), 8, func(i int) {
		c, e := s.engineClient(ctx, g.Servers[i].Addr, 2*time.Second)
		if e != nil {
			return
		}
		m, e := c.Info()
		if e != nil {
			c.Close()
			return
		}
		rows[i] = sample{c, m}
	})
	for i, row := range rows {
		if row.c != nil {
			v.clients[g.Servers[i].Addr] = row.c
		}
	}
	runs := map[string]bool{}
	for i, row := range rows {
		addr, m := g.Servers[i].Addr, row.m
		id := m["run_id"]
		if m["server_name"] != valkeyServerName || id == "" || runs[id] || m["loading"] != "0" || m["master_failover_state"] != "no-failover" || strings.Trim(m["master_replid"], "0") == "" {
			return nil, fmt.Errorf("node %d unavailable, loading, changing role or missing replication identity", i)
		}
		runs[id] = true
		v.ids[addr] = id
		v.info[addr] = m
		if capacityPrimary(m) {
			if v.primary != "" {
				return nil, fmt.Errorf("multiple primaries reported")
			}
			v.primary = addr
		}
	}
	if v.primary == "" {
		return nil, fmt.Errorf("no active primary")
	}
	m := v.info[v.primary]
	var err error
	v.offset, err = strconv.ParseInt(m["master_repl_offset"], 10, 64)
	if err != nil || v.offset < 0 {
		return nil, fmt.Errorf("invalid primary offset")
	}
	p := g.Promoting.Planned
	if issuing {
		raw, e := v.clients[v.primary].Do("COMMAND", "INFO", "FAILOVER")
		rows, _ := raw.([]any)
		if e != nil || len(rows) != 1 || rows[0] == nil {
			return nil, fmt.Errorf("primary does not report FAILOVER")
		}
	}
	if p != nil && (!maps.Equal(v.ids, p.RunIDs) || !slices.Equal(sentinels, p.Sentinels)) {
		return nil, fmt.Errorf("failover membership or process identity changed")
	}
	// 原生 FAILOVER 只改变目标与旧主。其余副本可能已从旧主接收新主的复制历史。
	// 仅在确认同一历史和上游后将它们交给带保护的 Sync Action。
	upstreams := map[string][]string{}
	for i, x := range g.Servers {
		addr := x.Addr
		if addr == v.primary {
			continue
		}
		n := v.info[addr]
		right, e := strconv.ParseInt(n["slave_repl_offset"], 10, 64)
		if e == nil && right < v.offset {
			n, e = v.clients[addr].Info()
			if e == nil && n["run_id"] == v.ids[addr] && n["master_failover_state"] == "no-failover" {
				right, e = strconv.ParseInt(n["slave_repl_offset"], 10, 64)
			} else {
				return nil, fmt.Errorf("replica %d changed identity or role", i)
			}
		}
		if e != nil || right < v.offset || n["loading"] != "0" || n["role"] != "slave" && n["role"] != "replica" || n["master_sync_in_progress"] != "0" || n["master_link_status"] != "up" || n["master_replid"] != m["master_replid"] {
			return nil, fmt.Errorf("replica %d not ready or behind primary watermark", i)
		}
		up := net.JoinHostPort(n["master_host"], n["master_port"])
		if up != v.primary {
			if p == nil || len(sentinels) > 0 || up != p.Source || addr == p.Source || v.primary != p.Target {
				return nil, fmt.Errorf("replica %d has unexpected upstream", i)
			}
			v.cascaded[addr] = true
		}
		upstreams[up] = append(upstreams[up], addr)
	}
	for addr, n := range v.info {
		if !matchReplicaSet(n, upstreams[addr]) {
			return nil, fmt.Errorf("unregistered, offline or missing replica at %s", addr)
		}
	}
	if len(sentinels) > 0 {
		if err := s.verifySentinelPlan(ctx, v, g.Id, sentinels, issuing); err != nil {
			return nil, err
		}
	}
	if ctx.Err() != nil {
		return nil, fmt.Errorf("failover check timed out")
	}
	ok = true
	return v, nil
}

func matchReplicaSet(m map[string]string, expected []string) bool {
	if m["connected_slaves"] != strconv.Itoa(len(expected)) {
		return false
	}
	seen := map[string]bool{}
	for i := range expected {
		fields := map[string]string{}
		for f := range strings.SplitSeq(m["slave"+strconv.Itoa(i)], ",") {
			k, v, _ := strings.Cut(f, "=")
			fields[k] = v
		}
		addr := net.JoinHostPort(fields["ip"], fields["port"])
		if fields["state"] != "online" || !slices.Contains(expected, addr) || seen[addr] {
			return false
		}
		seen[addr] = true
	}
	return true
}

func (s *Topom) sentinelName(gid int) string {
	return (&redis.Sentinel{Product: s.config.ProductName}).NodeName(gid)
}

// CKQUORUM 仅剔除主观或客观下线的成员，刚发现但尚未连通的成员也可能计入。
// 协调选举首次拉票会跳过 disconnected 连接，必须核实每台的完整投票成员视图。
func sentinelVoters(raw any, self string, count int) (map[string]bool, bool) {
	rows, ok := raw.([]any)
	if !ok || self == "" || len(rows) != count-1 {
		return nil, false
	}
	voters := map[string]bool{self: true}
	for _, row := range rows {
		fields, ok := engineReplyFields(row)
		id, _ := fields["runid"].(string)
		if !ok || id == "" || voters[id] || fields["flags"] != "sentinel" {
			return nil, false
		}
		voters[id] = true
	}
	return voters, true
}

// 所有配置的 Sentinel 必须认可同一主库、监控世代和副本集合。只向第一台提交一次。
func (s *Topom) verifySentinelPlan(ctx stdcontext.Context, v *failoverInspection, gid int, servers []string, issuing bool) error {
	name := s.sentinelName(gid)
	seen := map[string]bool{}
	var voters map[string]bool
	for i, addr := range servers {
		c, e := redis.NewClientWithContext(ctx, addr, redis.RedisAuthIdentity{TLS: s.config.SentinelTLS()}, 2*time.Second)
		if e != nil {
			return fmt.Errorf("Sentinel %d unavailable", i)
		}
		if i == 0 {
			v.sentinel = c
		}
		err := func() error {
			if i != 0 {
				defer c.Close()
			}
			if issuing && !supportsCoordinated(c) {
				return fmt.Errorf("missing SENTINEL FAILOVER COORDINATED metadata")
			}
			id, err := c.Do("SENTINEL", "MYID")
			sid, _ := id.(string)
			if err != nil || sid == "" || seen[sid] {
				return fmt.Errorf("Sentinel identity not unique")
			}
			seen[sid] = true
			v.sentinelIDs = append(v.sentinelIDs, sid)
			raw, e := c.Do("SENTINEL", "SENTINELS", name)
			peers, ok := sentinelVoters(raw, sid, len(servers))
			if e != nil || !ok || i != 0 && !maps.Equal(voters, peers) {
				return fmt.Errorf("Sentinel voter identities disagree or peer links are not ready")
			}
			voters = peers
			if _, e := c.Do("SENTINEL", "CKQUORUM", name); e != nil {
				return fmt.Errorf("Sentinel quorum check failed")
			}
			raw, e = c.Do("SENTINEL", "MASTER", name)
			fields, ok := engineReplyFields(raw)
			if e != nil || !ok || !sentinelMember(fields, "master", v.primary, v.ids[v.primary]) || fields["num-slaves"] != strconv.Itoa(len(v.ids)-1) ||
				fields["quorum"] != strconv.Itoa(s.config.SentinelQuorum) || fields["num-other-sentinels"] != strconv.Itoa(len(servers)-1) {
				return fmt.Errorf("Sentinel primary, peer set or quorum mismatch")
			}
			epoch, e := strconv.ParseInt(fmt.Sprint(fields["config-epoch"]), 10, 64)
			if e != nil || epoch < 0 || i != 0 && epoch != v.epoch {
				return fmt.Errorf("Sentinel epoch mismatch")
			}
			v.epoch = epoch
			timeout, e := strconv.ParseInt(fmt.Sprint(fields["failover-timeout"]), 10, 64)
			if e != nil || timeout <= 0 {
				return fmt.Errorf("invalid Sentinel timeout")
			}
			v.wait = max(v.wait, timeout/1000+6)
			raw, e = c.Do("SENTINEL", "REPLICAS", name)
			rows, ok := raw.([]any)
			if e != nil || !ok || len(rows) != len(v.ids)-1 {
				return fmt.Errorf("Sentinel replica set mismatch")
			}
			known := map[string]bool{}
			for _, row := range rows {
				r, ok := engineReplyFields(row)
				replica := net.JoinHostPort(fmt.Sprint(r["ip"]), fmt.Sprint(r["port"]))
				if !ok || replica == v.primary || known[replica] || v.ids[replica] == "" || !sentinelMember(r, "slave", replica, v.ids[replica]) {
					return fmt.Errorf("Sentinel replica identity or role mismatch")
				}
				known[replica] = true
			}
			return nil
		}()
		if err != nil {
			return fmt.Errorf("Sentinel %d: %w", i, err)
		}
	}
	return nil
}

func sentinelMember(v map[string]any, role, addr, run string) bool {
	return v["flags"] == role && v["role-reported"] == role && v["runid"] == run && net.JoinHostPort(fmt.Sprint(v["ip"]), fmt.Sprint(v["port"])) == addr
}

// 旧 Sentinel 也有 FAILOVER 子命令，只有带 COORDINATED 参数的实现才允许发起计划切换。
func supportsCoordinated(c *redis.Client) bool {
	raw, e := c.Do("COMMAND", "DOCS", "sentinel|failover")
	rows, ok := engineReplyFields(raw)
	if e != nil || !ok {
		return false
	}
	spec, ok := engineReplyFields(rows["sentinel|failover"])
	if !ok {
		return false
	}
	args, _ := spec["arguments"].([]any)
	for _, arg := range args {
		fields, ok := engineReplyFields(arg)
		if ok && fields["type"] == "pure-token" && fields["token"] == "COORDINATED" {
			return true
		}
	}
	return false
}
