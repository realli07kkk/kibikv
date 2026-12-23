package cluster

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/realli07kkk/kibikv/tools/kibikv-bench/internal/keyspace"
)

// Topology 只保存路由所需的字段。清单和管理接口原文可能包含凭据和策略。
type Topology struct {
	Source     string            `json:"source"`
	Groups     []ActiveGroup     `json:"groups"`
	SlotDigest string            `json:"slot_sha256"`
	Map        keyspace.ShardMap `json:"-"`
}

type ActiveGroup struct {
	ID           int      `json:"gid"`
	Master       string   `json:"master"`
	Replicas     []string `json:"replicas,omitempty"`
	ReadReplicas []string `json:"read_replicas,omitempty"`
	Slots        int      `json:"slots"`
}

// 同时兼容 Dashboard 的 SlotMapping 与 --slots-status、/proxy/slots 的 Slot。
// 0 是合法 slot 号，缺失 id 必须能和 0 区分。
type slotRow struct {
	ID           *int   `json:"id"`
	Group        int    `json:"group_id"`
	BackendGroup int    `json:"backend_addr_group_id"`
	Backend      string `json:"backend_addr"`
	Locked       bool   `json:"locked"`
	MigrateFrom  string `json:"migrate_from"`
	MigrateGroup int    `json:"migrate_from_group_id"`
	Action       struct {
		State   string `json:"state"`
		Target  int    `json:"target_id"`
		Blocked string `json:"blocked"`
	} `json:"action"`
}

type groupModel struct {
	ID      int `json:"id"`
	Servers []struct {
		Addr         string `json:"server"`
		ReplicaGroup bool   `json:"replica_group"`
	} `json:"servers"`
	Promoting struct {
		State string `json:"state"`
	} `json:"promoting"`
	PITR      string `json:"pitr_job_id"`
	OutOfSync bool   `json:"out_of_sync"`
}

type dashboardStats struct {
	Closed      bool `json:"closed"`
	Coordinator struct {
		Pending int `json:"pending_slots"`
	} `json:"coordinator"`
	Slots []slotRow `json:"slots"`
	Group struct {
		Models []groupModel `json:"models"`
	} `json:"group"`
	Proxy struct {
		Models []struct {
			Addr   string `json:"proxy_addr"`
			Admin  string `json:"admin_addr"`
			Reinit bool   `json:"reinit_required"`
		} `json:"models"`
	} `json:"proxy"`
	Sentinels struct {
		Masters map[string]string `json:"masters"`
	} `json:"sentinels"`
}

// 管理端 URL 可能携带 xauth。错误只附操作和 HTTP 状态，不回显 URL 或原文。
func readJSON(cli *http.Client, url string, dst any) error {
	res, err := cli.Get(url)
	if err != nil {
		return redactedHTTPError(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", res.StatusCode)
	}
	dec := json.NewDecoder(io.LimitReader(res.Body, 32<<20))
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("invalid management response: %w", err)
	}
	if dec.Decode(new(any)) != io.EOF {
		return fmt.Errorf("unexpected data after management response")
	}
	return nil
}

func (c *Control) dashboardView(path string, dst any) error {
	u, err := c.topomURL(path)
	if err != nil {
		return err
	}
	return readJSON(c.HTTP, u, dst)
}

func checkAddr(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	n, e := strconv.Atoi(port)
	if err != nil || host == "" || e != nil || n < 1 || n > 65535 || strings.ContainsAny(host, "/ @?#") {
		return fmt.Errorf("invalid host:port %q", addr)
	}
	return nil
}

func slotOwners(rows []slotRow) ([keyspace.MaxSlotNum]int, error) {
	var owners [keyspace.MaxSlotNum]int
	if len(rows) != len(owners) {
		return owners, fmt.Errorf("expected %d slots, got %d", len(owners), len(rows))
	}
	for _, s := range rows {
		if s.ID == nil || *s.ID < 0 || *s.ID >= len(owners) {
			return owners, fmt.Errorf("missing or invalid slot id")
		}
		id := *s.ID
		if owners[id] != 0 {
			return owners, fmt.Errorf("duplicate slot %d", id)
		}
		gid := s.Group
		if gid == 0 {
			gid = s.BackendGroup
		}
		if gid <= 0 || (s.BackendGroup != 0 && gid != s.BackendGroup) {
			return owners, fmt.Errorf("slot %d has no unambiguous group", id)
		}
		if s.Locked || s.MigrateFrom != "" || s.MigrateGroup != 0 || s.Action.State != "" || s.Action.Target != 0 || s.Action.Blocked != "" {
			return owners, fmt.Errorf("slot %d locked or migrating (state=%q)", id, s.Action.State)
		}
		owners[id] = gid
	}
	return owners, nil
}

// 只接受清单中同组的地址。已完成的组内切主按实时角色处理，既不跟随
// 清单之外的新地址，也不对已迁空、仅用于扩容的组执行 FLUSHALL。
func (c *Control) FetchTopology() (Topology, error) {
	var t Topology
	spec := c.Spec
	if spec == nil || len(spec.Groups) == 0 {
		return t, fmt.Errorf("cluster has no groups")
	}
	if spec.Status != "" && spec.Status != "ready" {
		return t, fmt.Errorf("cluster status %q is not ready", spec.Status)
	}
	var stats dashboardStats
	models := map[int]groupModel{}
	rows := spec.Slots
	t.Source = "manifest.slots"
	if spec.Dashboard != nil {
		t.Source = "dashboard"
		if err := c.dashboardView("/api/topom/stats/{xauth}", &stats); err != nil {
			return t, fmt.Errorf("dashboard stats: %w", err)
		}
		if stats.Closed || stats.Coordinator.Pending != 0 {
			return t, fmt.Errorf("dashboard closed or pending slot dispatch (%d)", stats.Coordinator.Pending)
		}
		rows = stats.Slots
		for _, m := range stats.Group.Models {
			if _, dup := models[m.ID]; dup {
				return t, fmt.Errorf("duplicate dashboard group %d", m.ID)
			}
			models[m.ID] = m
		}
	}
	servers, err := spec.checkProxies(&stats)
	if err != nil {
		return t, err
	}
	var owners [keyspace.MaxSlotNum]int
	_, explicit := spec.Raw["slots"]
	if spec.Dashboard == nil && rows == nil && !explicit {
		t.Source = "manifest.equal"
		shards := spec.ShardInfos()
		if len(shards) == 0 || len(shards) > len(owners) {
			return t, fmt.Errorf("invalid group count for equal split")
		}
		sm := keyspace.EqualShardMap(shards)
		for id, idx := range sm.SlotToShard {
			owners[id] = shards[idx].ID
		}
	} else {
		var err error
		if owners, err = slotOwners(rows); err != nil {
			return t, err
		}
	}
	counts := map[int]int{}
	for _, gid := range owners {
		counts[gid]++
	}
	seen := map[int]bool{}
	var shards []keyspace.ShardInfo
	for i, g := range spec.Groups {
		gid := g.GroupID(i + 1)
		if g.GID < 0 || g.ID < 0 || (g.GID != 0 && g.ID != 0 && g.GID != g.ID) {
			return t, fmt.Errorf("invalid group identity gid=%d id=%d", g.GID, g.ID)
		}
		if seen[gid] {
			return t, fmt.Errorf("duplicate group %d", gid)
		}
		seen[gid] = true
		if counts[gid] == 0 {
			continue
		}
		current, err := activeGroup(g, gid, counts[gid], spec.Dashboard != nil, models[gid], stats.Sentinels.Masters[strconv.Itoa(gid)], servers)
		if err != nil {
			return t, err
		}
		t.Groups = append(t.Groups, current)
		shards = append(shards, keyspace.ShardInfo{ID: gid, Label: fmt.Sprintf("group-%d", gid), Target: current.Master})
	}
	for _, gid := range owners {
		if !seen[gid] {
			return t, fmt.Errorf("slot owner group %d not in manifest", gid)
		}
	}
	t.Map = keyspace.NewShardMapFromSlots(shards, owners)
	data, _ := json.Marshal(owners)
	t.SlotDigest = fmt.Sprintf("%x", sha256.Sum256(data))
	if err := t.checkBackends(rows, false); err != nil {
		return Topology{}, err
	}
	return t, nil
}

func (spec *Spec) checkProxies(stats *dashboardStats) (map[string]bool, error) {
	proxies := map[string]bool{}
	for _, p := range spec.Proxies {
		addr := p.ConnectAddr()
		if err := checkAddr(addr); err != nil {
			return nil, err
		}
		if proxies[addr] {
			return nil, fmt.Errorf("duplicate proxy %s", addr)
		}
		proxies[addr] = true
		if p.Host != "" && p.Port > 0 && p.Addr != "" && ConnectAddr(p.Addr) != addr {
			return nil, fmt.Errorf("inconsistent proxy address %s", addr)
		}
		if admin := p.ConnectAdminAddr(); admin != "" {
			if err := checkAddr(admin); err != nil {
				return nil, err
			}
		}
		if spec.Dashboard != nil {
			found := false
			for _, m := range stats.Proxy.Models {
				if ConnectAddr(m.Addr) == addr {
					found = !m.Reinit && (p.ConnectAdminAddr() == "" || ConnectAddr(m.Admin) == p.ConnectAdminAddr())
					break
				}
			}
			if !found {
				return nil, fmt.Errorf("proxy %s unregistered, admin mismatch or reinit required", addr)
			}
		}
	}

	return proxies, nil
}

func activeGroup(g GroupSpec, gid, count int, live bool, m groupModel, sentinel string, servers map[string]bool) (ActiveGroup, error) {
	current := ActiveGroup{ID: gid, Slots: count}
	var allowed []string
	for _, s := range g.Servers {
		addr := s.ConnectAddr()
		if err := checkAddr(addr); err != nil {
			return ActiveGroup{}, err
		}
		if s.Host != "" && s.Port > 0 && s.Addr != "" && ConnectAddr(s.Addr) != addr {
			return ActiveGroup{}, fmt.Errorf("inconsistent server address %s", addr)
		}
		if servers[addr] {
			return ActiveGroup{}, fmt.Errorf("duplicate server %s", addr)
		}
		servers[addr] = true
		allowed = append(allowed, addr)
	}
	if live {
		if m.ID != gid || len(m.Servers) == 0 || m.OutOfSync || m.Promoting.State != "" || m.PITR != "" {
			return ActiveGroup{}, fmt.Errorf("group %d missing, out of sync, promoting or in maintenance", gid)
		}
		current.Master = ConnectAddr(m.Servers[0].Addr)
		if !slices.Contains(allowed, current.Master) {
			return ActiveGroup{}, fmt.Errorf("group %d master %s not in manifest", gid, current.Master)
		}
		if sentinel != "" && ConnectAddr(sentinel) != current.Master {
			return ActiveGroup{}, fmt.Errorf("sentinel master mismatch in group %d", gid)
		}
		for _, srv := range m.Servers[1:] {
			current.Replicas = append(current.Replicas, srv.Addr)
			if srv.ReplicaGroup {
				current.ReadReplicas = append(current.ReadReplicas, srv.Addr)
			}
		}
	} else {
		for _, s := range g.Servers {
			if strings.EqualFold(s.Role, "master") || strings.EqualFold(s.Role, "primary") {
				if current.Master != "" {
					return ActiveGroup{}, fmt.Errorf("multiple masters in group %d", gid)
				}
				current.Master = s.ConnectAddr()
			}
		}
		if current.Master == "" {
			if len(g.Servers) == 0 || g.Servers[0].Role != "" {
				return ActiveGroup{}, fmt.Errorf("no master in group %d", gid)
			}
			current.Master = allowed[0]
		}
		for _, addr := range allowed {
			if addr != current.Master {
				current.Replicas = append(current.Replicas, addr)
			}
		}
	}
	return current, nil
}

func (t *Topology) checkBackends(rows []slotRow, requireAddr bool) error {
	for _, s := range rows {
		owner := t.Map.Shards[t.Map.SlotToShard[*s.ID]]
		if (requireAddr || s.Backend != "") && ConnectAddr(s.Backend) != owner.Target {
			return fmt.Errorf("slot %d backend %q differs from group %d master %s", *s.ID, s.Backend, owner.ID, owner.Target)
		}
	}
	return nil
}

func (t *Topology) checkProxySlots(rows []slotRow) error {
	owners, err := slotOwners(rows)
	if err != nil {
		return err
	}
	for id, gid := range owners {
		if t.Map.Shards[t.Map.SlotToShard[id]].ID != gid {
			return fmt.Errorf("proxy slot %d reports unexpected group %d", id, gid)
		}
	}
	return t.checkBackends(rows, true)
}
