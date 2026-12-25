package etcd

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/ops"
	v3 "go.etcd.io/etcd/client/v3"
)

// 只公开候选集合摘要与所需容量。连接配置和服务密钥始终由各节点本地持有。
type CatalogPlacement struct {
	Pool     string `json:"pool"`
	Baseline string `json:"baseline"`
	Servers  int    `json:"servers"`
	Proxies  int    `json:"proxies"`
}

func (p CatalogPlacement) valid() bool {
	return p.Pool != "" && p.Baseline != "" && p.Servers >= 0 && p.Proxies >= 0 && p.Servers <= 1<<20 && p.Proxies <= 1<<20
}

type CatalogAdmission struct {
	Revision  int64
	Placement CatalogPlacement
}
type CatalogEntry struct {
	models.ClusterIdentity
	Revision  int64
	Placement *CatalogPlacement
	Active    bool
	Authority string `json:"-"`
}

// Catalog 返回同一读版本的完整目录。截断、错库或无效记录均不能解释为停止管理。
func (c *Client) Catalog(parent context.Context) ([]CatalogEntry, int64, error) {
	ctx, cancel := context.WithTimeout(parent, c.requestTimeout)
	defer cancel()
	var entries []CatalogEntry
	var rev int64
	start, end := directoryKey(""), v3.GetPrefixRangeEnd(directoryKey(""))
	for {
		// 固定首批读版本，分页期间的新写入交给后续 Watch，压缩时丢弃整批。
		resp, err := c.client.Get(ctx, start, v3.WithRange(end), v3.WithRev(rev), v3.WithLimit(256))
		if err != nil {
			return nil, 0, err
		}
		if resp.Header.ClusterId != c.clusterID || resp.Header.Revision < rev {
			return nil, 0, ErrNoProgress
		}
		if rev == 0 {
			rev = resp.Header.Revision
		}
		for _, kv := range resp.Kvs {
			var rec clusterRecord
			if kv.Lease != 0 || json.Unmarshal(kv.Value, &rec) != nil || !rec.validDirectory() || string(kv.Key) != directoryKey(rec.ID) {
				return nil, 0, ErrControlChanged
			}
			entries = append(entries, CatalogEntry{rec.ClusterIdentity, kv.ModRevision, rec.Placement, rec.Mode == models.ManagedLease && rec.State == "Active", rec.Authority})
		}
		if !resp.More {
			return entries, rev, nil
		}
		if len(resp.Kvs) == 0 {
			return nil, 0, fmt.Errorf("incomplete directory page")
		}
		start = string(resp.Kvs[len(resp.Kvs)-1].Key) + "\x00"
	}
}

// 增量事件只用于唤醒。超时、压缩或丢失连接后由调用方重新做一致读。
func (c *Client) WaitCatalog(ctx context.Context, revision int64) {
	w := c.client.Watch(ctx, directoryKey(""), v3.WithPrefix(), v3.WithRev(revision+1))
	select {
	case <-ctx.Done():
	case <-w:
	}
}

func (c *Client) EnableCatalog(p models.ControlPlan, authority string, expected int64, source *ops.TaskImport, a CatalogAdmission) error {
	if source != nil && !p.Work.Enabled {
		return ErrUnsafe
	}
	return c.changeLeaseMode("enable-lease", p, authority, expected, "", source, &a)
}

// StaticDirectory 在首个读取版本上核对后续固定集群，沿用各自的只读权限。
func (e *Election) StaticDirectory(ctx context.Context, rev int64) (bool, int64, error) {
	return e.Listed(ctx, rev, false)
}

// Listed 区分权威撤销和暂时无法核对。旧版本的运行实例不能代替新授权。
func (e *Election) Listed(ctx context.Context, rev int64, dynamic bool) (bool, int64, error) {
	return e.c.Listed(ctx, e.plan.ClusterIdentity, e.m.Authority, e.m.revision, rev, dynamic)
}

// 固定集群已停用时没有 Election。仍由原集群的连接和权限判定目录是否明确撤销。
func (c *Client) Listed(ctx context.Context, id models.ClusterIdentity, authority string, minRev, rev int64, dynamic bool) (bool, int64, error) {
	key := directoryKey(id.ID)
	result, err := c.client.Get(ctx, key, v3.WithRev(rev))
	if err != nil {
		return false, 0, err
	}
	if rev == 0 {
		rev = result.Header.Revision
	}
	if result.Header.ClusterId != c.clusterID || result.Header.Revision < rev || rev < minRev || len(result.Kvs) != 1 || result.Kvs[0].Lease != 0 {
		return false, 0, ErrNoProgress
	}
	kv := result.Kvs[0]
	var record clusterRecord
	if json.Unmarshal(kv.Value, &record) != nil || record.ClusterIdentity != id || !record.validDirectory() {
		return false, 0, ErrControlChanged
	}
	return record.Mode == models.ManagedLease && record.State == "Active" && record.Authority == authority && (record.Placement != nil) == dynamic, rev, nil
}

// 未识别的模式或状态不能作为撤销证据。按目录写入路径校验允许的组合。
func (r clusterRecord) validDirectory() bool {
	if r.ClusterIdentity.Validate() != nil || r.Authority == "" || r.Placement != nil && (!r.Placement.valid() || r.Mode != models.ManagedLease) {
		return false
	}
	switch r.Mode {
	case models.ManagedLease:
		return r.State == "Active" || r.State == "Draining"
	case models.ManagedPersistent:
		return r.State == "Pending" || r.State == "Active" || r.State == "Draining" || r.State == "Detached"
	case models.LegacySingle:
		return r.State == "Transferred"
	}
	return false
}
