package etcd

import (
	"encoding/json"
	"fmt"
	"strings"

	v3 "go.etcd.io/etcd/client/v3"

	"github.com/realli07kkk/kibikv/pkg/models"
)

const controlRoot = "/kibikv/control/v1/"

func managementKey(name string) string          { return models.ProductDir(name) + "/management" }
func directoryKey(id string) string             { return controlRoot + "clusters/" + id }
func absent(key string) v3.Cmp                  { return v3.Compare(v3.Version(key), "=", 0) }
func sameRevision(key string, rev int64) v3.Cmp { return v3.Compare(v3.ModRevision(key), "=", rev) }

type clusterRecord struct {
	models.ClusterIdentity
	Mode      string            `json:"mode"`
	State     string            `json:"state"`
	Authority string            `json:"authority"`
	Placement *CatalogPlacement `json:"placement,omitempty"`
}

type management struct {
	clusterRecord
	revision  int64
	inventory map[string]models.Resource
}

func (m *management) fence() []v3.Cmp {
	return []v3.Cmp{sameRevision(managementKey(m.Name), m.revision), sameRevision(directoryKey(m.ID), m.revision)}
}
func (m *management) stopped() []v3.Cmp {
	return append(m.fence(), absent(models.LockPath(m.Name)), absent(restorePath(m.Name)))
}

// 同一个事务写两份完全相同的记录。兼容单机只需要本集群的读权限。
func (c *Client) setRecord(m *management, mode, state string, extra ...v3.Cmp) error {
	next := clusterRecord{ClusterIdentity: m.ClusterIdentity, Mode: mode, State: state, Authority: m.Authority}
	raw, err := json.Marshal(next)
	if err != nil {
		return err
	}
	ctx, cancel := c.newContext()
	defer cancel()
	resp, err := c.client.Txn(ctx).If(append(m.stopped(), extra...)...).Then(
		v3.OpPut(managementKey(m.Name), string(raw)), v3.OpPut(directoryKey(m.ID), string(raw))).Commit()
	if err != nil {
		return wrapOp("register", m.Name, err)
	}
	if !resp.Succeeded {
		return fmt.Errorf("cluster %s is locked, being restored or changed", m.Name)
	}
	m.clusterRecord = next
	m.revision = resp.Header.Revision
	return nil
}

func (c *Client) lookupCluster(id models.ClusterIdentity) (*management, error) {
	if err := id.Validate(); err != nil {
		return nil, err
	}
	if err := c.checkOpen(); err != nil {
		return nil, err
	}
	key := directoryKey(id.ID)
	raw, _, rev, lease, err := c.ReadWithRevision(key)
	if err != nil {
		return nil, err
	}
	m := &management{clusterRecord: clusterRecord{ClusterIdentity: id}, revision: rev}
	if rev == 0 {
		return m, nil
	}
	data, _, nr, nl, err := c.ReadWithRevision(managementKey(id.Name))
	if err != nil {
		return nil, err
	}
	if lease != 0 || nl != 0 || rev != nr || string(data) != string(raw) || json.Unmarshal(raw, &m.clusterRecord) != nil || m.ClusterIdentity != id {
		return nil, fmt.Errorf("cluster identity or name reservation mismatch")
	}
	return m, nil
}

// PrepareCluster 只在新建的独立客户端上调用。Pending 期间兼容单机和共享写入均被拒绝。
// 存量拓扑按成员占用资源，失败保留占位，同一清单重试继续核对。
func (c *Client) PrepareCluster(id models.ClusterIdentity, authority string, resources []models.Resource, verify func(models.Resource) error) error {
	return c.prepareCluster(id, authority, resources, verify, nil)
}

// RegisterCluster 只允许按预期版本创建或继续 Pending，不能把过期请求当成一次新导入。
func (c *Client) RegisterCluster(id models.ClusterIdentity, authority string, resources []models.Resource, verify func(models.Resource) error, expected int64) error {
	return c.prepareCluster(id, authority, resources, verify, &expected)
}
func (c *Client) prepareCluster(id models.ClusterIdentity, authority string, resources []models.Resource, verify func(models.Resource) error, expected *int64) error {
	if c.owner.Load() != nil || c.managed != nil {
		return fmt.Errorf("cluster requires a fresh client")
	}
	m, err := c.lookupCluster(id)
	if err != nil {
		return err
	}
	if expected != nil && (*expected != m.revision || (m.revision != 0 && m.State != "Pending")) {
		return ErrControlChanged
	}
	if authority == "" || (m.revision != 0 && m.Authority != authority) {
		return fmt.Errorf("managed control identity mismatch")
	}
	m.Authority = authority
	m.inventory = map[string]models.Resource{}
	seen := map[string]bool{}
	for _, r := range resources {
		keys, e := resourceKeys(r)
		if e != nil {
			return e
		}
		for _, k := range keys {
			if seen[k] {
				return fmt.Errorf("duplicate resource identity or alias for %s", r.ID)
			}
			seen[k] = true
		}
		m.inventory[r.Address] = r
	}
	if m.revision == 0 {
		if err := c.setRecord(m, models.ManagedPersistent, "Pending"); err != nil {
			return err
		}
	}
	if m.Mode != models.ManagedPersistent || (m.State != "Pending" && m.State != "Active") {
		return fmt.Errorf("cluster mode %s/%s does not permit persistent management", m.Mode, m.State)
	}
	if m.State == "Pending" {
		slots, err := c.ReadPrefix(models.SlotDir(m.Name))
		if err != nil {
			return err
		}
		for _, raw := range slots {
			var slot models.SlotMapping
			if json.Unmarshal(raw, &slot) != nil || slot.Action.State != models.ActionNothing {
				return fmt.Errorf("resolve incomplete slot operations before import")
			}
		}
	}
	if err := c.inspectMembers(m, verify); err != nil {
		return err
	}
	if m.State == "Pending" {
		if err := c.setRecord(m, models.ManagedPersistent, "Active"); err != nil {
			return err
		}
	}
	c.managed = m
	c.BindCore(id.Name, 0)
	return nil
}

// HandoffCluster 在执行者隔离、状态未知的资源全部核实后才允许单机接手。保留 ID 和名称墓碑，
// 旧的共享清单不能因自动拉起而再次接管。已绑定资源保持全局排他。
func (c *Client) HandoffCluster(id models.ClusterIdentity, expected int64) error {
	return c.retireCluster(id, expected, false)
}

// DetachCluster 保留目录、名称和资源归属。停止管理不授权旧版写入。
func (c *Client) DetachCluster(id models.ClusterIdentity, expected int64) error {
	return c.retireCluster(id, expected, true)
}
func (c *Client) retireCluster(id models.ClusterIdentity, expected int64, detach bool) error {
	m, err := c.lookupCluster(id)
	if err != nil {
		return err
	}
	if expected <= 0 || m.revision != expected || m.Mode != models.ManagedPersistent || (m.State != "Active" && m.State != "Pending" && m.State != "Draining") {
		return fmt.Errorf("unexpected cluster mode or revision")
	}
	if detach && m.State == "Pending" {
		return ErrControlChanged
	}
	// 先阻止再取锁，确保检查资源到最终交接之间不会短暂运行另一个执行者。
	if m.State != "Draining" {
		if err := c.setRecord(m, models.ManagedPersistent, "Draining"); err != nil {
			return err
		}
	}
	values, err := c.ReadPrefix(resourceRefs(id.ID))
	if err != nil {
		return err
	}
	for _, raw := range values {
		var o ResourceOwner
		if json.Unmarshal(raw, &o) != nil || o.ClusterIdentity != id || o.State != "Bound" {
			return fmt.Errorf("unresolved resource ownership, directory revision %d", m.revision)
		}
	}
	if detach {
		return c.setRecord(m, models.ManagedPersistent, "Detached", absent(controlKey(m.Name)), absent(models.FailoverPath(m.Name)))
	}
	return c.setRecord(m, models.LegacySingle, "Transferred")
}

// ReenrollCluster 仅由显式运维操作从已停止管理的状态重新进入导入期。
func (c *Client) ReenrollCluster(id models.ClusterIdentity, expected int64) error {
	m, err := c.lookupCluster(id)
	if err != nil {
		return err
	}
	if expected <= 0 || m.revision != expected || !(m.Mode == models.LegacySingle && m.State == "Transferred" || m.Mode == models.ManagedPersistent && (m.State == "Draining" || m.State == "Detached")) {
		return fmt.Errorf("unexpected cluster state or revision")
	}
	return c.setRecord(m, models.ManagedPersistent, "Pending")
}

// ClusterStatus 的版本供运维复核。状态查询不赋予修改资格，修改时仍以事务比较为准。
type ClusterStatus struct {
	Maintenance map[string]string `json:"maintenance,omitempty"`
	clusterRecord
	Revision     int64           `json:"revision"`
	DrainID      string          `json:"drain_id,omitempty"`
	LockRevision int64           `json:"lock_revision"`
	Resources    []BindingStatus `json:"bindings"`
}
type BindingStatus struct {
	ResourceOwner
	Revision int64 `json:"revision"`
}

func (c *Client) ClusterStatus(id models.ClusterIdentity) (*ClusterStatus, error) {
	m, err := c.lookupCluster(id)
	if err != nil {
		return nil, err
	}
	if m.revision == 0 {
		return nil, fmt.Errorf("cluster not registered")
	}
	_, lock, _, _, err := c.ReadWithRevision(models.LockPath(id.Name))
	if err != nil {
		return nil, err
	}
	result := &ClusterStatus{clusterRecord: m.clusterRecord, Revision: m.revision, LockRevision: lock}
	if m.Mode == models.ManagedLease {
		raw, _, revision, lease, err := c.ReadWithRevision(controlKey(m.Name))
		if err != nil {
			return nil, err
		}
		var p models.ControlPlan
		if revision != m.revision || lease != 0 || json.Unmarshal(raw, &p) != nil || p.ClusterIdentity != id {
			return nil, ErrControlChanged
		}
		result.DrainID = p.DrainID
		prefix := maintenanceKey(m.Name, "")
		entries, err := c.ReadPrefix(strings.TrimSuffix(prefix, "/"))
		if err != nil {
			return nil, err
		}
		result.Maintenance = make(map[string]string)
		for key, id := range entries {
			node := strings.TrimPrefix(key, prefix)
			if p.Nodes[node] == "" || !validUUID(string(id)) {
				return nil, ErrUnsafe
			}
			result.Maintenance[node] = string(id)
		}
	}
	ctx, cancel := c.newContext()
	defer cancel()
	values, err := c.client.Get(ctx, resourceRefs(id.ID)+"/", v3.WithPrefix())
	if err != nil {
		return nil, err
	}
	for _, kv := range values.Kvs {
		var b BindingStatus
		if err := json.Unmarshal(kv.Value, &b.ResourceOwner); err != nil {
			return nil, err
		}
		b.Revision = kv.ModRevision
		result.Resources = append(result.Resources, b)
	}
	return result, nil
}

func (c *Client) lockConditions(name string) ([]v3.Cmp, error) {
	if m := c.managed; m != nil {
		if name != m.Name {
			return nil, fmt.Errorf("wrong cluster lock")
		}
		return m.fence(), nil
	}
	key := managementKey(name)
	raw, _, rev, lease, err := c.ReadWithRevision(key)
	if err != nil {
		return nil, err
	}
	if rev != 0 {
		var record clusterRecord
		if lease != 0 || json.Unmarshal(raw, &record) != nil || record.Name != name || record.ClusterIdentity.Validate() != nil || record.Mode != models.LegacySingle || record.State != "Transferred" {
			return nil, &OpError{Op: "lock", Key: key, Kind: KindRejected, Err: fmt.Errorf("cluster is reserved for managed Core")}
		}
	}
	return []v3.Cmp{sameRevision(key, rev)}, nil
}

func isMemberKey(name, key string) bool {
	return strings.HasPrefix(key, models.GroupDir(name)+"/") || strings.HasPrefix(key, models.ProxyDir(name)+"/")
}
