package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"time"

	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/models/etcd"
	"github.com/realli07kkk/kibikv/pkg/telemetry"
	"github.com/realli07kkk/kibikv/pkg/utils/log"
)

func checkCatalogDir(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil || !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return fmt.Errorf("cluster_directory must be a private absolute directory")
	}
	return nil
}

// 路径只由本地目录和已验证的 UUID 构造。目录内容本身没有选主授权。
func (m nodeManifest) catalogSpec(id models.ClusterIdentity) (clusterSpec, error) {
	var s clusterSpec
	if id.Validate() != nil || checkCatalogDir(m.ClusterDirectory) != nil {
		return s, fmt.Errorf("invalid catalog identity or directory")
	}
	for _, item := range m.Clusters {
		if item.ID == id.ID || item.Name == id.Name {
			return s, fmt.Errorf("static cluster conflict")
		}
	}
	path := filepath.Join(m.ClusterDirectory, id.ID+".json")
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 || st.Size() > 4<<20 {
		return s, fmt.Errorf("missing or unsafe private cluster file")
	}
	f, err := os.Open(path)
	if err != nil {
		return s, err
	}
	defer f.Close()
	actual, err := f.Stat()
	if err != nil || !os.SameFile(st, actual) || actual.Mode().Perm()&0077 != 0 {
		return s, fmt.Errorf("cluster file changed")
	}
	if err = decodeJSON(f, &s); err != nil {
		return s, err
	}
	if s.ClusterIdentity != id || s.Mode != models.ManagedLease || s.HA == nil {
		return s, fmt.Errorf("catalog requires a matching ManagedLease identity")
	}
	s.dynamic = true
	return s, nil
}

func (m nodeManifest) placement(s clusterSpec) etcd.CatalogPlacement {
	digest := func(v any) string { b, _ := json.Marshal(v); return fmt.Sprintf("%x", sha256.Sum256(b)) }
	fixed := map[string]capacity{}
	for _, item := range m.Clusters {
		if item.Mode == models.ManagedLease {
			fixed[item.ID] = demand(item)
		}
	}
	d := demand(s)
	return etcd.CatalogPlacement{Pool: digest(m.Nodes), Baseline: digest([]any{m.Capacity, fixed}), Servers: d.Servers, Proxies: d.Proxies}
}

// 即使缺少某个本地文件也要为已获准的集群留足预算。排空结束前不释放配额。
func (m nodeManifest) catalogBudget(entries []etcd.CatalogEntry, add *clusterSpec) (*admissionBudget, error) {
	base := m.placement(clusterSpec{})
	m.Clusters = slices.Clone(m.Clusters)
	for _, e := range entries {
		p := e.Placement
		if p == nil || p.Pool != base.Pool {
			continue
		}
		if p.Baseline != base.Baseline {
			return nil, fmt.Errorf("node capacity or static deployment differs from catalog")
		}
		m.Clusters = append(m.Clusters, clusterSpec{ClusterIdentity: e.ClusterIdentity, Mode: models.ManagedLease, charge: &capacity{Clusters: 1, Servers: p.Servers, Proxies: p.Proxies}})
	}
	if add != nil {
		m.Clusters = append(m.Clusters, *add)
	}
	if err := m.validate(); err != nil {
		return nil, err
	}
	return newBudget(m, m.Nodes[m.NodeID])
}

type catalogRoutes struct {
	loaded  map[string]*ClusterRuntime
	pending map[string]etcd.CatalogEntry
}
type catalogRuntime struct {
	client          *etcd.Client
	cancel          context.CancelFunc
	done            chan struct{}
	wake            chan struct{}
	snapshot        atomic.Pointer[catalogRoutes]
	loaded, pending atomic.Int64
	errors          atomic.Int64
	high            atomic.Int64
	lookups         atomic.Int32
	retiring        map[string]<-chan struct{}
}

func (c *catalogRuntime) collect(s *telemetry.Snapshot) {
	if c.client == nil {
		return
	}
	s.Gauge("kibikv_core_catalog_loaded_clusters", float64(c.loaded.Load()))
	s.Gauge("kibikv_core_catalog_pending_clusters", float64(c.pending.Load()))
	s.Counter("kibikv_core_catalog_sync_errors_total", c.errors.Load())
}
func (n *CoreNode) routeView() catalogRoutes {
	if v := n.catalog.snapshot.Load(); v != nil {
		return *v
	}
	return catalogRoutes{loaded: n.clusters}
}
func (n *CoreNode) routes() map[string]*ClusterRuntime { return n.routeView().loaded }
func (c *catalogRuntime) close() {
	if c.cancel != nil {
		c.cancel()
		<-c.done
	}
	if c.client != nil {
		c.client.Close()
	}
}

func (n *CoreNode) startCatalog() {
	c := &n.catalog
	ctx, cancel := context.WithCancel(context.Background())
	c.cancel = cancel
	c.done = make(chan struct{})
	c.wake = make(chan struct{}, 1)
	c.retiring = map[string]<-chan struct{}{}
	initial := make(chan struct{})
	go func() {
		defer close(c.done)
		first := true
		for ctx.Err() == nil {
			rev, err := n.syncCatalog(ctx)
			if first {
				close(initial)
				first = false
			}
			if err != nil {
				if ctx.Err() == nil && c.errors.Add(1)%12 == 1 {
					log.WarnErrorf(err, "cluster directory sync failed")
				}
			} else if ctx.Err() == nil {
				n.routing.Store(true)
			}
			if !pause(ctx, 200*time.Millisecond) {
				return
			}
			w, stop := context.WithTimeout(ctx, 5*time.Second)
			finished := make(chan struct{})
			go func() {
				defer close(finished)
				if err == nil {
					c.client.WaitCatalog(w, rev)
				} else {
					<-w.Done()
				}
			}()
			select {
			case <-c.wake:
			case <-finished:
			case <-ctx.Done():
			}
			stop()
			<-finished
		}
	}()
	<-initial
}

func (c *catalogRuntime) unavailable(name string) bool {
	view := c.snapshot.Load()
	if view == nil {
		return false
	}
	_, ok := view.pending[name]
	return ok
}

// 单写者发布不可变路由。只有已知身份更高版本的显式目录变更才会撤销路由。
// 目录断连、缺项或本地文件暂时缺失均不按停止管理处理。
func (n *CoreNode) syncCatalog(ctx context.Context) (int64, error) {
	c := &n.catalog
	entries, rev, err := c.client.Catalog(ctx)
	if err != nil {
		return 0, err
	}
	if !c.checkRevision(rev) {
		return 0, etcd.ErrNoProgress
	}
	latest := make(map[string]etcd.CatalogEntry, len(entries))
	for _, e := range entries {
		latest[e.ID] = e
	}
	next := maps.Clone(n.routes())
	for name, rt := range next {
		if !rt.spec.dynamic {
			continue
		}
		e, ok := latest[rt.spec.ID]
		if !ok || e.ClusterIdentity != rt.spec.ClusterIdentity || e.Revision <= rt.spec.revision {
			continue
		}
		delete(next, name)
		rt.election.cancel()
		c.retiring[rt.spec.ID] = rt.election.done
		rt.election.close()
	}
	// 先公布撤销，避免后续预检失败时保留已排空的入口。
	after := maps.Clone(next)
	c.snapshot.Store(&catalogRoutes{loaded: after, pending: n.routeView().pending})
	c.loaded.Store(int64(len(next) - len(n.clusters)))
	budget, err := n.manifest.catalogBudget(entries, nil)
	if err != nil {
		return 0, err
	}
	n.budget.mu.Lock()
	if !maps.Equal(n.budget.preferred, budget.preferred) {
		n.budget.revision++
		n.budget.preferred = budget.preferred
	}
	n.budget.mu.Unlock()
	base := n.manifest.placement(clusterSpec{})
	pending := map[string]etcd.CatalogEntry{}
	for id, ch := range c.retiring {
		select {
		case <-ch:
			delete(c.retiring, id)
		default:
		}
	}
	for _, e := range entries {
		if ctx.Err() != nil {
			break
		}
		if !e.Active || e.Placement == nil || e.Placement.Pool != base.Pool || next[e.Name] != nil {
			continue
		}
		if c.retiring[e.ID] != nil {
			pending[e.Name] = e
			continue
		}
		spec, err := n.manifest.catalogSpec(e.ClusterIdentity)
		if err == nil && n.manifest.placement(spec) != *e.Placement {
			err = fmt.Errorf("catalog resource demand differs")
		}
		spec.revision = e.Revision
		rt := &ClusterRuntime{spec: spec}
		if err == nil {
			err = n.start(rt, spec)
		}
		if err != nil {
			pending[e.Name] = e
			if c.pending.Load() == 0 {
				log.Warnf("cluster %s waiting for approved local configuration", e.ID)
			}
			continue
		}
		next[e.Name] = rt
	}

	c.pending.Store(int64(len(pending)))
	c.loaded.Store(int64(len(next) - len(n.clusters)))
	c.snapshot.Store(&catalogRoutes{loaded: next, pending: pending})
	return rev, nil
}

// 并发目录读取可能乱序返回。只允许完整且未倒退的快照参与路由和签名。
func (c *catalogRuntime) checkRevision(rev int64) bool {
	if rev <= 0 {
		return false
	}
	for {
		high := c.high.Load()
		if rev <= high {
			return rev == high
		}
		if c.high.CompareAndSwap(high, rev) {
			return true
		}
	}
}
