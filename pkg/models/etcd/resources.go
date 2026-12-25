package etcd

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	v3 "go.etcd.io/etcd/client/v3"

	"github.com/realli07kkk/kibikv/pkg/models"
)

type ResourceOwner struct {
	models.ClusterIdentity
	Resource  models.Resource `json:"resource"`
	Target    string          `json:"target"`
	State     string          `json:"state"`
	Operation string          `json:"operation_id"`
}

func sameResource(a, b models.Resource) bool {
	return a.Kind == b.Kind && a.ID == b.ID && a.Address == b.Address && a.BootID == b.BootID && a.Token == b.Token && slices.Equal(a.Aliases, b.Aliases)
}

func resourceRefs(id string) string { return controlRoot + "bindings/" + id }

func resourceKeys(r models.Resource) ([]string, error) {
	addrs, err := r.Addresses()
	if err != nil {
		return nil, err
	}
	alias := func(s string) string {
		return controlRoot + "aliases/" + base64.RawURLEncoding.EncodeToString([]byte(s))
	}
	keys := []string{controlRoot + "resources/" + r.Kind + "s/" + r.ID}
	for _, addr := range addrs {
		keys = append(keys, alias("address/"+addr))
	}
	if r.Kind == "proxy" {
		keys = append(keys, alias("token/"+r.Token))
	} else {
		keys = append(keys, alias("run/"+r.BootID))
	}
	return keys, nil
}

func (m *management) members(key string, data []byte) (map[string]models.Resource, error) {
	rs := map[string]models.Resource{}
	if data == nil {
		return rs, nil
	}
	if strings.HasPrefix(key, models.GroupDir(m.Name)+"/") {
		var g models.Group
		if json.Unmarshal(data, &g) != nil || models.GroupPath(m.Name, g.Id) != key {
			return nil, fmt.Errorf("invalid group record")
		}
		if m.State == "Pending" && (g.Promoting.State != models.ActionNothing || g.PitrJobID != "" || g.Election != nil) {
			return nil, fmt.Errorf("resolve promotion, election or PITR before importing group %d", g.Id)
		}
		for _, s := range g.Servers {
			if s == nil {
				return nil, fmt.Errorf("invalid server")
			}
			r := m.inventory[s.Addr]
			if r.Kind != "server" || rs[s.Addr].ID != "" {
				return nil, fmt.Errorf("server %s missing or duplicated in inventory", s.Addr)
			}
			rs[s.Addr] = r
		}
	} else {
		var p models.Proxy
		if json.Unmarshal(data, &p) != nil || models.ProxyPath(m.Name, p.Token) != key || !m.inventory[p.AdminAddr].MatchesProxy(&p, m.Name) {
			return nil, fmt.Errorf("proxy identity or address mismatch")
		}
		rs[p.AdminAddr] = m.inventory[p.AdminAddr]
	}
	return rs, nil
}

// 所有索引与主记录具有相同的 mod_revision，任一索引丢失或被替换都拒绝提交。
func (c *Client) changeResource(m *management, r models.Resource, target, state string, expected int64, cond []v3.Cmp, ops []v3.Op) ([]v3.Cmp, []v3.Op, error) {
	keys, err := resourceKeys(r)
	if err != nil {
		return nil, nil, err
	}
	keys = append(keys, resourceRefs(m.ID)+"/"+r.Kind+"-"+r.ID)
	raw, _, rev, lease, err := c.ReadWithRevision(keys[0])
	if err != nil {
		return nil, nil, err
	}
	o := ResourceOwner{ClusterIdentity: m.ClusterIdentity, Resource: r, Target: target, Operation: uuid.NewString()}
	if rev != 0 {
		if lease != 0 || json.Unmarshal(raw, &o) != nil || o.ClusterIdentity != m.ClusterIdentity || !sameResource(o.Resource, r) || (target != "" && target != o.Target) {
			return nil, nil, fmt.Errorf("resource %s already owned or identity changed", r.ID)
		}
	}
	switch state {
	case "Reserved":
		if rev != 0 && o.State != "Reserved" {
			return nil, nil, fmt.Errorf("resource %s is %s", r.ID, o.State)
		}
	case "ProxyBound":
		if r.Kind != "proxy" || rev != 0 {
			return nil, nil, fmt.Errorf("proxy already reserved")
		}
		state = "Bound"
	case "Bound":
		if !(o.State == "Reserved" || o.State == "Bound" || (rev == 0 && m.State == "Pending")) {
			return nil, nil, fmt.Errorf("resource %s not reserved", r.ID)
		}
	case "Releasing":
		if o.State != "Bound" {
			return nil, nil, fmt.Errorf("resource is not bound")
		}
	case "Released":
		if rev != expected || rev <= 0 || (o.State != "Releasing" && o.State != "Reserved") {
			return nil, nil, fmt.Errorf("resource still bound or changed")
		}
	default:
		return nil, nil, fmt.Errorf("unknown resource transition")
	}
	o.State = state
	data, err := json.Marshal(o)
	if err != nil {
		return nil, nil, err
	}
	for _, key := range keys {
		cond = append(cond, sameRevision(key, rev))
		if state == "Released" {
			ops = append(ops, v3.OpDelete(key))
		} else {
			ops = append(ops, v3.OpPut(key, string(data)))
		}
	}
	if state == "Released" {
		ops = append(ops, v3.OpPut(controlRoot+"released/"+o.Operation, string(data)))
	}
	return cond, ops, nil
}

// 先预留再执行 ACL 或函数补发。结果不明时不清理占用，防止另一个集群重用。
func (c *Client) ReserveServer(gid int, addr, runID string) error {
	owner := c.owner.Load()
	if owner == nil || owner.managed == nil || owner.revision <= 0 || owner.product != owner.managed.Name {
		return fmt.Errorf("missing managed owner")
	}
	m := owner.managed
	r := m.inventory[addr]
	if r.Kind != "server" || r.BootID != runID {
		return fmt.Errorf("server identity mismatch")
	}
	cond, ops, err := c.changeResource(m, r, models.GroupPath(m.Name, gid), "Reserved", 0, owner.fence(), nil)
	if err != nil {
		return err
	}
	return c.writeTxn(cond, ops...)
}

// 正式纳管与成员写入使用同一事务。普通元数据刷新无需改写资源归属。
func (c *Client) writeMembers(key string, next []byte) error {
	owner := c.owner.Load()
	if owner == nil || owner.managed == nil || owner.checkKey(key) != nil {
		return fmt.Errorf("missing managed owner")
	}
	m := owner.managed
	raw, _, rev, _, err := c.ReadWithRevision(key)
	if err != nil {
		return err
	}
	before, err := m.members(key, raw)
	if err != nil {
		return err
	}
	after, err := m.members(key, next)
	if err != nil {
		return err
	}
	cond := append(owner.fence(), sameRevision(key, rev))
	ops := []v3.Op{v3.OpDelete(key)}
	if next != nil {
		ops[0] = v3.OpPut(key, string(next))
	}
	for addr, r := range after {
		if _, ok := before[addr]; ok {
			continue
		}
		if r.Kind == "proxy" {
			// Proxy 在拓扑提交前只读探测，不需要单独的预留事务。
			cond, ops, err = c.changeResource(m, r, key, "ProxyBound", 0, cond, ops)
		} else {
			cond, ops, err = c.changeResource(m, r, key, "Bound", 0, cond, ops)
		}
		if err != nil {
			return err
		}
	}
	for addr, r := range before {
		if _, ok := after[addr]; ok {
			continue
		}
		cond, ops, err = c.changeResource(m, r, key, "Releasing", 0, cond, ops)
		if err != nil {
			return err
		}
	}
	if err := c.writeTxn(cond, ops...); err != nil {
		if Classify(err) == KindUnknown {
			got, _, mod, _, e := c.ReadWithRevision(key)
			if e == nil && mod != rev && string(got) == string(next) {
				c.metrics.confirmed.Add(1)
				return nil
			}
		}
		return wrapOp("membership", key, err)
	}
	return nil
}

func (c *Client) inspectMembers(m *management, verify func(models.Resource) error) error {
	sentinel, err := models.NewStore(c, m.Name).LoadSentinel(false)
	if err != nil {
		return err
	}
	if sentinel != nil && len(sentinel.Servers) > 0 {
		return fmt.Errorf("detach Sentinel before managed import")
	}
	for _, dir := range []string{models.GroupDir(m.Name), models.ProxyDir(m.Name)} {
		values, err := c.ReadPrefix(dir)
		if err != nil {
			return err
		}
		for key, raw := range values {
			if raw == nil {
				return fmt.Errorf("invalid nested topology key")
			}
			members, err := m.members(key, raw)
			if err != nil {
				return err
			}
			for _, r := range members {
				if verify == nil {
					return fmt.Errorf("resource verification required")
				}
				if err := verify(r); err != nil {
					return err
				}
				cond := append(m.stopped(), v3.Compare(v3.Value(key), "=", string(raw)))
				cond, ops, err := c.changeResource(m, r, key, "Bound", 0, cond, nil)
				if err != nil {
					return err
				}
				if err := c.writeTxn(cond, ops...); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// RefreshBoot 只允许在停机隔离后更新同一安装实例的启动标识。禁止借重启变更
// 地址、token 或归属。推进目录版本，阻止仍持有旧清单的待启动客户端随后取锁。
func (c *Client) RefreshBoot(id models.ClusterIdentity, r models.Resource, expected int64) error {
	m, err := c.lookupCluster(id)
	if err != nil {
		return err
	}
	if m.Mode != models.ManagedPersistent || (m.State != "Pending" && m.State != "Active") {
		return fmt.Errorf("cluster not ready for identity refresh")
	}
	keys, err := resourceKeys(r)
	if err != nil {
		return err
	}
	raw, _, rev, _, err := c.ReadWithRevision(keys[0])
	if err != nil {
		return err
	}
	var o ResourceOwner
	if expected <= 0 || rev != expected || json.Unmarshal(raw, &o) != nil || o.ClusterIdentity != id || o.State != "Bound" || o.Resource.BootID == r.BootID || !isMemberKey(id.Name, o.Target) {
		return fmt.Errorf("resource not bound, unchanged or stale")
	}
	old, err := resourceKeys(o.Resource)
	if err != nil {
		return err
	}
	prior := o.Resource
	o.Resource.BootID = r.BootID
	if !sameResource(o.Resource, r) {
		return fmt.Errorf("only boot_id may change")
	}
	o.Operation = uuid.NewString()
	value, err := json.Marshal(o)
	if err != nil {
		return err
	}
	cond := m.stopped()
	var ops []v3.Op
	for i, key := range keys {
		cond = append(cond, sameRevision(old[i], rev))
		if key != old[i] {
			cond = append(cond, absent(key))
			ops = append(ops, v3.OpDelete(old[i]))
		}
		ops = append(ops, v3.OpPut(key, string(value)))
	}
	ref := resourceRefs(id.ID) + "/" + r.Kind + "-" + r.ID
	cond = append(cond, sameRevision(ref, rev))
	ops = append(ops, v3.OpPut(ref, string(value)))
	data, _, mod, _, err := c.ReadWithRevision(o.Target)
	if err != nil {
		return err
	}
	cond = append(cond, sameRevision(o.Target, mod))
	if r.Kind == "proxy" {
		var p models.Proxy
		if json.Unmarshal(data, &p) != nil || !prior.MatchesProxy(&p, id.Name) || models.ProxyPath(id.Name, p.Token) != o.Target {
			return fmt.Errorf("proxy topology mismatch")
		}
		p.StartTime = r.BootID
		p.AdmissionDigest, p.AdmissionEpoch, p.ControlProtocol, p.FailoverProtocol = "", 0, 0, 0
		p.StopDigest = ""
		p.Stopped = nil
		p.ReinitRequired = true
		ops = append(ops, v3.OpPut(o.Target, string(p.Encode())))
	} else {
		var g models.Group
		if json.Unmarshal(data, &g) != nil || models.GroupPath(id.Name, g.Id) != o.Target || !slices.ContainsFunc(g.Servers, func(s *models.GroupServer) bool { return s != nil && s.Addr == r.Address }) {
			return fmt.Errorf("server topology mismatch")
		}
	}
	record, err := json.Marshal(m.clusterRecord)
	if err != nil {
		return err
	}
	ops = append(ops, v3.OpPut(managementKey(id.Name), string(record)), v3.OpPut(directoryKey(id.ID), string(record)))
	return c.writeTxn(cond, ops...)
}

// ReleaseResource 由隔离并停机后的运维命令调用。在线删除只变为 Releasing。
func (c *Client) ReleaseResource(id models.ClusterIdentity, r models.Resource, expected int64) error {
	m, err := c.lookupCluster(id)
	if err != nil {
		return err
	}
	if m.Mode != models.ManagedPersistent {
		return fmt.Errorf("not managed")
	}
	// 停机后的运维操作也复查拓扑，不能只依赖记录上的状态。
	store := models.NewStore(c, id.Name)
	if r.Kind == "server" {
		groups, err := store.ListGroup()
		if err != nil {
			return err
		}
		for _, g := range groups {
			for _, member := range g.Servers {
				if member == nil || member.Addr == r.Address {
					return fmt.Errorf("server still present in topology")
				}
			}
		}
	} else {
		proxies, err := store.ListProxy()
		if err != nil {
			return err
		}
		for _, p := range proxies {
			if p == nil || p.Token == r.Token || p.AdminAddr == r.Address {
				return fmt.Errorf("proxy still present in topology")
			}
		}
	}
	cond, ops, err := c.changeResource(m, r, "", "Released", expected, m.stopped(), nil)
	if err != nil {
		return err
	}
	return c.writeTxn(cond, ops...)
}
