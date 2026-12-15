package cases

import (
	"fmt"
	"slices"
	"strings"

	"github.com/realli07kkk/kibikv/tools/kibikv-bench/internal/cluster"
	"github.com/realli07kkk/kibikv/tools/kibikv-bench/internal/evidence"
	"github.com/realli07kkk/kibikv/tools/kibikv-bench/internal/resp"
)

func (b *Context) caseProxies(id string) []string {
	if id == "calibrate" || strings.HasPrefix(id, "direct-") {
		return nil
	}
	proxies := b.proxyAddrs()
	switch id {
	case "proxy-multi", "soak", "preflight":
		return proxies
	case "pprof":
		i := b.Opts.PprofProxyIndex
		if i >= 0 && i < len(proxies) {
			return proxies[i : i+1]
		}
		return nil
	}
	return proxies[:min(1, len(proxies))]
}

func (b *Context) checkEndpoints(ids ...string) (*cluster.Snapshot, error) {
	cfg := b.Opts.BaseConfig.WithDefaults()
	var proxies []string
	for _, id := range ids {
		for _, addr := range b.caseProxies(id) {
			if !slices.Contains(proxies, addr) {
				proxies = append(proxies, addr)
			}
		}
	}
	var view *cluster.Snapshot
	if b.Cluster != nil {
		var err error
		view, err = b.Control.Snapshot(&b.Topology, proxies)
		if err != nil {
			return nil, err
		}
		if b.Cluster.Dashboard != nil {
			for _, p := range view.Proxies {
				if !p.Stats.ACL {
					continue
				}
				acl, err := b.Control.GetACL()
				if err != nil {
					return nil, fmt.Errorf("check ACL database: %w", err)
				}
				if err := checkACLDatabase(view, acl, cfg.Username, cfg.DB); err != nil {
					return nil, err
				}
				break
			}
		}
		// 先核对所有目标，再允许本轮任何一台主库清库或关闭持久化。
		masters := b.masterAddrs()
		if len(ids) == 1 && ids[0] == "direct-master" {
			masters = masters[:1]
		}
		for _, m := range masters {
			cli, err := resp.Dial(m, cfg.BackendOptions())
			if err != nil {
				return nil, fmt.Errorf("master %s: %w", m, err)
			}
			info, err := cli.Info("replication")
			cli.Close()
			if err != nil {
				return nil, fmt.Errorf("master %s INFO replication: %w", m, err)
			}
			if info["role"] != "master" {
				return nil, fmt.Errorf("expected master %s, got role %q", m, info["role"])
			}
		}
	}
	for _, addr := range proxies {
		cli, err := resp.Dial(addr, cfg.TargetOptions())
		if err != nil {
			return nil, fmt.Errorf("target %s: %w", addr, err)
		}
		reply, err := cli.Ping()
		cli.Close()
		if err != nil {
			return nil, fmt.Errorf("target %s PING: %w", addr, err)
		}
		if reply != "PONG" {
			return nil, fmt.Errorf("target %s did not return PONG", addr)
		}
	}
	return view, nil
}

// 绑定账号的 SELECT 即使返回 OK，也不会改变实际 DB。防止业务写入与后端校验落在不同库。
func checkACLDatabase(view *cluster.Snapshot, acl cluster.ACLView, user string, db int) error {
	for addr, p := range view.Proxies {
		if !acl.Enabled || !p.Stats.ACL || acl.BackendPending || acl.Revision != p.Stats.ACLRevision {
			return fmt.Errorf("ACL revision or enforcement mismatch on proxy %s", addr)
		}
	}
	if user == "" {
		user = "default"
	}
	for _, u := range acl.Users {
		if u.Name == user {
			if u.DB != nil && *u.DB != db {
				return fmt.Errorf("ACL user %q is bound to DB %d, specify --db=%d", user, *u.DB, *u.DB)
			}
			return nil
		}
	}
	return fmt.Errorf("ACL user %q not present in dashboard view", user)
}

// RunPreflight 只执行读探测。即使带有 --calibrate、--all 或持久化选项也不变更集群。
func RunPreflight(doc *evidence.Document, b *Context) {
	c := doc.StartCase("preflight", "Read-only topology and connectivity checks")
	defer c.Finish()
	attachCommonMeta(c, b)
	c.Set("cluster", b.Opts.ClusterPath)
	c.Set("targets", b.proxyAddrs())
	view, err := b.checkEndpoints("preflight")
	if err != nil {
		c.Fail(err.Error())
		return
	}
	if view != nil {
		c.Set("snapshot", view)
		c.Set("summary_line", fmt.Sprintf("%s, %d masters, %d proxies, %d admin views", b.Topology.Source, len(b.Topology.Groups), len(b.Cluster.Proxies), len(view.Proxies)))
	} else {
		c.Set("summary_line", fmt.Sprintf("%d standalone targets reachable", len(b.Opts.StandaloneTargets)))
	}
}

func (b *Context) ready(doc *evidence.Document, ids ...string) bool {
	if b.Cluster == nil {
		return true
	}
	_, err := b.checkEndpoints(ids...)
	if err == nil {
		return true
	}
	id := "preflight"
	if len(ids) == 1 {
		id = ids[0]
	}
	c := doc.StartCase(id, "Preflight for "+strings.Join(ids, ", "))
	attachCommonMeta(c, b)
	c.Fail("preflight: " + err.Error())
	c.Finish()
	return false
}
