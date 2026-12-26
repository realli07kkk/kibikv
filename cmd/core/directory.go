package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/models/etcd"
)

// 本地尚未载入不能作为目录不存在的证据。只在管理入口遇到未知名称时核对目录。
func (n *CoreNode) directoryPending(ctx context.Context, name string) bool {
	if n.catalog.client == nil {
		return false
	}
	// 猜测名称的请求不能无限并发触发整表读取。
	defer n.catalog.lookups.Add(-1)
	if n.catalog.lookups.Add(1) > 4 {
		return true
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	entries, rev, err := n.catalog.client.Catalog(ctx)
	if err != nil || !n.catalog.observeEntries(entries, rev) {
		n.catalog.errors.Add(1)
		return true
	}
	pool := n.manifest.placement(clusterSpec{}).Pool
	for _, e := range entries {
		if e.Name == name && e.Active && e.Placement != nil && e.Placement.Pool == pool {
			select {
			case n.catalog.wake <- struct{}{}:
			default:
			}
			return true
		}
	}
	return false
}

type fixedReader struct {
	verifier *consoleauth.Verifier
	id       models.ClusterIdentity
	root     consoleauth.Key
	client   *etcd.Client
	auth     string
	election *etcd.Election
}

func (f fixedReader) read(ctx context.Context, rev int64) (bool, int64, error) {
	if f.election != nil {
		return f.election.StaticDirectory(ctx, rev)
	}
	return f.client.Listed(ctx, f.id, f.auth, 0, rev, false)
}

func (n *CoreNode) serveDirectory(w http.ResponseWriter, r *http.Request) {
	var root *consoleauth.Key
	now := time.Now()
	if n.directoryKey != nil && n.directoryKey.CheckDirectory(r, now) {
		root = n.directoryKey
	}
	var fixed []fixedReader
	incomplete := false
	for _, rt := range n.routes() {
		rt.mu.RLock()
		c, stopped := rt.election, rt.stoppedReader
		rt.mu.RUnlock()
		if c == nil && !rt.spec.dynamic && rt.spec.Mode == models.ManagedLease {
			if stopped == nil {
				incomplete = true
			} else if stopped.root.CheckDirectory(r, now) {
				root = &stopped.root
				fixed = append(fixed, *stopped)
			}
		}
		if c != nil && c.root.CheckDirectory(r, now) {
			root = &c.root
			if !rt.spec.dynamic {
				fixed = append(fixed, fixedReader{id: c.plan.ClusterIdentity, election: c.control})
			}
		}
	}
	if root == nil {
		problem(w, 403, "directory_forbidden")
		return
	}
	// 发现只信任同一版本的完整目录。现有业务路由仍独立使用上次可用快照。
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	list, rev, err := n.directoryAt(ctx, *root, fixed)
	if incomplete || err != nil || !n.catalog.checkRevision(rev) {
		n.catalog.errors.Add(1)
		problem(w, 503, "directory_uncertain")
		return
	}
	slices.SortFunc(list, func(a, b models.ClusterIdentity) int { return compareName(a.ID, b.ID) })
	body, err := json.Marshal(list)
	if err != nil {
		problem(w, 503, "directory_uncertain")
		return
	}
	body = append(body, '\n')
	base := n.manifest.placement(clusterSpec{})
	scope := root.Attest("directory-scope-v1", fmt.Sprint(n.etcdID), base.Pool, base.Baseline, fmt.Sprint(n.catalog.client != nil))
	w.Header().Set(consoleauth.DirectoryProofHeader, root.DirectoryProof(r.Header.Get(consoleauth.DirectoryNonceHeader), scope, rev, body))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}

func (n *CoreNode) directoryAt(ctx context.Context, root consoleauth.Key, fixed []fixedReader) ([]models.ClusterIdentity, int64, error) {
	list := []models.ClusterIdentity{}
	var rev int64
	if n.catalog.client != nil {
		entries, r, err := n.catalog.client.Catalog(ctx)
		if err != nil {
			return nil, 0, err
		}
		if !n.catalog.observeEntries(entries, r) {
			return nil, 0, etcd.ErrNoProgress
		}
		rev = r
		base := n.manifest.placement(clusterSpec{})
		seen := map[string]bool{}
		for _, e := range entries {
			seen[e.ID] = true
			if !e.Active || e.Placement == nil || e.Placement.Pool != base.Pool {
				continue
			}
			if e.Placement.Baseline != base.Baseline || n.clusters[e.Name] != nil {
				return nil, 0, etcd.ErrControlChanged
			}
			key := root.ForCluster(e.ID, e.Generation)
			sum := sha256.Sum256(key[:])
			if e.Authority == hex.EncodeToString(sum[:]) {
				list = append(list, e.ClusterIdentity)
			}
		}
		// 即便本次列表读取成功，已知条目凭空消失也不能当成显式停止管理。
		for _, rt := range n.routes() {
			if rt.spec.dynamic && !seen[rt.spec.ID] {
				return nil, 0, etcd.ErrControlChanged
			}
		}
	}
	for _, c := range fixed {
		active, r, err := c.read(ctx, rev)
		if err != nil {
			return nil, 0, err
		}
		rev = r
		if active {
			list = append(list, c.id)
		}
	}
	return list, rev, nil
}
