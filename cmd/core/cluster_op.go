package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/models/etcd"
	"github.com/realli07kkk/kibikv/pkg/ops"
	"github.com/realli07kkk/kibikv/pkg/topom"
	"github.com/realli07kkk/kibikv/pkg/utils/tlsconfig"
)

// 危险操作单独执行，不随节点启动重放。身份、预期版本及隔离确认全部显式给出。
type clusterOperation struct {
	models.ClusterIdentity
	SourceNode     string `json:"source_node,omitempty"`
	QueueDigest    string `json:"queue_digest,omitempty"`
	LegacyInterval string `json:"legacy_interval,omitempty"`
	NoMaintains    bool   `json:"no_maintains,omitempty"`
	Action         string `json:"action"`
	Expected       int64  `json:"expected_revision"`
	Isolated       bool   `json:"isolation_confirmed,omitempty"`
	Kind           string `json:"kind,omitempty"`
	ResourceID     string `json:"resource_id,omitempty"`
	DrainID        string `json:"drain_id,omitempty"`
	Output         string `json:"output_dir,omitempty"`
}

func runClusterOperation(m nodeManifest, cfg *coreConfig) error {
	var input struct {
		clusterOperation
		Expected *int64 `json:"expected_revision"`
	}
	if err := readJSON(cfg.ClusterOp.Value, &input); err != nil {
		return err
	}
	op := input.clusterOperation
	if input.Expected != nil {
		op.Expected = *input.Expected
	} else if op.Action == "register" {
		return fmt.Errorf("explicit expected_revision required for registration")
	}
	if err := op.Validate(); err != nil {
		return err
	}
	specs := m.Clusters
	if m.ClusterDirectory != "" {
		found := false
		for _, s := range specs {
			if s.ClusterIdentity == op.ClusterIdentity {
				found = true
				break
			}
		}
		if !found {
			s, err := m.catalogSpec(op.ClusterIdentity)
			if err != nil {
				return err
			}
			specs = []clusterSpec{s}
		}
	}
	for _, spec := range specs {
		if spec.ClusterIdentity != op.ClusterIdentity || (spec.Mode != models.ManagedPersistent && spec.Mode != models.ManagedLease) {
			continue
		}
		if op.Action == "import-ha" {
			preview, err := importHA(op.LegacyInterval, op.NoMaintains)
			if err != nil {
				return err
			}
			return json.NewEncoder(os.Stdout).Encode(preview)
		}
		if op.Action == "issue-keys" {
			c := topom.NewDefaultConfig()
			c.ProductName = spec.Name
			if err := c.LoadStrict(spec.Config); err != nil {
				return err
			}
			if c.ProductName != spec.Name {
				return fmt.Errorf("cluster name mismatch")
			}
			key, err := consoleauth.LoadKey(c.ConsoleGatewayKeyFile)
			if err != nil {
				return err
			}
			if err := os.Mkdir(op.Output, 0700); err != nil {
				return err
			}
			for _, role := range []string{consoleauth.CLI, consoleauth.Proxy, "proxy-control"} {
				if err := key.ForCluster(op.ID, op.Generation).Derive(role).Save(filepath.Join(op.Output, role+".key")); err != nil {
					return err
				}
			}
			return nil
		}
		if !cfg.CoordinatorArg.HasEndpoints && !cfg.CoordinatorArg.HasConfigFile {
			return fmt.Errorf("explicit etcd configuration required")
		}
		base, _, err := cfg.CoordinatorArg.BuildForPreflight()
		if err != nil {
			return err
		}
		client, err := etcd.New(base)
		if err != nil {
			return err
		}
		defer client.Close()
		if op.Action == "status" {
			status, err := client.ClusterStatus(op.ClusterIdentity)
			if err != nil {
				return err
			}
			return json.NewEncoder(os.Stdout).Encode(status)
		}
		if op.Action == "preview-tasks" {
			if spec.Mode != models.ManagedLease || spec.HA == nil || !spec.HA.SharedTasks {
				return fmt.Errorf("expected the target shared_tasks manifest")
			}
			cfg := topom.NewDefaultConfig()
			cfg.ProductName = spec.Name
			if err := cfg.LoadStrict(spec.Config); err != nil {
				return err
			}
			if cfg.ProductName != spec.Name {
				return fmt.Errorf("cluster name mismatch")
			}
			id, _ := client.InitialEndpointVersions()
			_, root, authority, err := m.plan(spec, cfg, id)
			if err != nil {
				return err
			}
			if err = client.CheckWorkSource(spec.ClusterIdentity, authority, op.Expected); err != nil {
				return err
			}
			src, err := previewQueue(m, spec, root)
			if err != nil {
				return err
			}
			return json.NewEncoder(os.Stdout).Encode(src)
		}
		if spec.dynamic && (op.Action == "register" || op.Action == "preflight") {
			config, err := spec.config(m.StateDir, m.AdminAddr)
			if err != nil {
				return err
			}
			etcdID, _ := client.InitialEndpointVersions()
			plan, _, authority, err := m.plan(spec, config, etcdID)
			if err != nil {
				return err
			}
			entries, revision, err := client.Catalog(context.Background())
			if err != nil {
				return err
			}
			for _, e := range entries {
				if (e.Name == spec.Name || e.ID == spec.ID) && (e.ClusterIdentity != spec.ClusterIdentity || e.Authority != authority) {
					return fmt.Errorf("cluster name, identity or authority already reserved")
				}
			}
			if spec.EtcdConfig != "" {
				args := cfg.CoordinatorArg
				args.ConfigFile, args.HasConfigFile = spec.EtcdConfig, true
				conn, err := args.Build(strings.Join(base.Endpoints, ","))
				if err != nil {
					return err
				}
				scoped, err := etcd.New(conn)
				if err != nil {
					return err
				}
				clusterID, _ := scoped.InitialEndpointVersions()
				scoped.Close()
				if clusterID != etcdID {
					return fmt.Errorf("cluster etcd identity mismatch")
				}
			}
			if op.Action == "preflight" {
				entries = slices.DeleteFunc(entries, func(e etcd.CatalogEntry) bool { return e.ClusterIdentity == spec.ClusterIdentity })
			}
			if _, err = m.catalogBudget(entries, &spec); err != nil {
				return err
			}
			transport, err := tlsconfig.ProxyClient(spec.ProxyCA, spec.ProxyCert, spec.ProxyKey)
			if err != nil {
				return err
			}
			if op.Action == "preflight" {
				b, err := json.Marshal(plan)
				if err != nil {
					return err
				}
				d := demand(spec)
				return json.NewEncoder(os.Stdout).Encode(map[string]any{"cluster": spec.ClusterIdentity, "directory_revision": revision, "servers": d.Servers, "proxies": d.Proxies, "candidates": len(m.Nodes), "plan_digest": fmt.Sprintf("%x", sha256.Sum256(b))})
			}
			if !op.Isolated || op.Expected < 0 {
				return fmt.Errorf("registration requires isolation and a nonnegative expected revision")
			}
			t, _, err := topom.NewManaged(registrationClient{client, op.Expected}, config, topom.ManagedOptions{ClusterIdentity: spec.ClusterIdentity, Resources: spec.Resources, AdminAddr: m.AdminAddr, ProxyTLS: transport})
			if err != nil {
				return err
			}
			return t.Close()
		}
		if op.Action == "maintain-node" || op.Action == "resume-node" {
			if spec.Mode != models.ManagedLease || spec.HA == nil || op.Expected <= 0 {
				return fmt.Errorf("expected ManagedLease and directory revision")
			}
			config, err := spec.config(m.StateDir, m.AdminAddr)
			if err != nil {
				return err
			}
			eid, _ := client.InitialEndpointVersions()
			plan, _, auth, err := m.plan(spec, config, eid)
			if err != nil {
				return err
			}
			election, err := client.Election(plan, auth)
			if err != nil {
				return err
			}
			if election.DirectoryRevision() != op.Expected {
				return etcd.ErrControlChanged
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			return election.SetMaintenance(ctx, op.SourceNode, op.DrainID, op.Action == "resume-node")
		}
		if !op.Isolated || op.Expected <= 0 {
			return fmt.Errorf("isolation confirmation and expected revision required")
		}
		switch op.Action {
		case "enable-lease", "drain-lease", "abort-drain", "disable-lease":
			if spec.Mode != models.ManagedLease || spec.HA == nil {
				return fmt.Errorf("use the target ManagedLease manifest")
			}
			config, err := spec.config(m.StateDir, m.AdminAddr)
			if err != nil {
				return err
			}
			etcdID, _ := client.InitialEndpointVersions()
			plan, root, authority, err := m.plan(spec, config, etcdID)
			if err != nil {
				return err
			}
			if _, err := newBudget(m, m.Nodes[m.NodeID]); err != nil {
				return err
			}
			var admission *etcd.CatalogAdmission
			if op.Action == "enable-lease" && spec.dynamic {
				entries, revision, err := client.Catalog(context.Background())
				if err != nil {
					return err
				}
				if _, err = m.catalogBudget(entries, &spec); err != nil {
					return err
				}
				admission = &etcd.CatalogAdmission{Revision: revision, Placement: m.placement(spec)}
			}
			if op.Action == "enable-lease" && plan.Work.Enabled {
				sealed, err := client.WorkSealed(spec.ClusterIdentity)
				if err != nil {
					return err
				}
				if !sealed {
					src, err := previewQueue(m, spec, root)
					if err != nil && !os.IsNotExist(err) {
						return err
					}
					if src != nil {
						if op.SourceNode != m.NodeID || op.QueueDigest != src.Digest {
							return fmt.Errorf("preview and confirm this node's task queue first")
						}
						if admission != nil {
							return client.EnableCatalog(plan, authority, op.Expected, src, *admission)
						}
						return client.EnableWithTasks(plan, authority, op.Expected, src)
					}
				}
				if op.QueueDigest != "" || op.SourceNode != "" {
					return fmt.Errorf("task source missing or already sealed")
				}
			}
			if admission != nil {
				return client.EnableCatalog(plan, authority, op.Expected, nil, *admission)
			}
			return client.ChangeLeaseMode(op.Action, plan, authority, op.Expected, op.DrainID)
		case "detach":
			return client.DetachCluster(op.ClusterIdentity, op.Expected)
		case "handoff-legacy":
			return client.HandoffCluster(op.ClusterIdentity, op.Expected)
		case "reenroll":
			return client.ReenrollCluster(op.ClusterIdentity, op.Expected)
		case "release", "refresh-boot":
			for _, r := range spec.Resources {
				if r.Kind == op.Kind && r.ID == op.ResourceID {
					if op.Action == "refresh-boot" {
						return client.RefreshBoot(op.ClusterIdentity, r, op.Expected)
					}
					return client.ReleaseResource(op.ClusterIdentity, r, op.Expected)
				}
			}
		}
	}
	return fmt.Errorf("unknown operation, cluster or resource")
}

type registrationClient struct {
	*etcd.Client
	expected int64
}

func (r registrationClient) PrepareCluster(id models.ClusterIdentity, authority string, resources []models.Resource, verify func(models.Resource) error) error {
	return r.RegisterCluster(id, authority, resources, verify, r.expected)
}

// 只转换旧参数，不把旧的自动执行权限带入新部署。频率与断链上限从此独立。
func importHA(interval string, noMaintains bool) (models.FailoverPolicy, error) {
	if interval == "" {
		interval = "5s"
	}
	if _, err := strconv.Atoi(interval); err == nil {
		interval += "s"
	}
	d, err := time.ParseDuration(interval)
	if err != nil || d < 10*time.Millisecond || d > time.Hour {
		return models.FailoverPolicy{}, fmt.Errorf("invalid legacy_interval")
	}
	p := models.FailoverPolicy{Mode: models.FailoverObserve, Interval: d.String(), MaxDown: (max(1, d*10/time.Second) * time.Second).String(), Probe: min(200*time.Millisecond, d).String()}
	if !noMaintains {
		p.Fence = models.ExternalFence
		p.Drain = "1s"
	}
	_, err = p.Timings()
	return p, err
}

// 来源只允许当前清单指定的私有目录。目录与文件均拒绝链接和宽权限。
func previewQueue(m nodeManifest, s clusterSpec, root consoleauth.Key) (*ops.TaskImport, error) {
	if m.Nodes[m.NodeID] == "" || !filepath.IsAbs(m.StateDir) {
		return nil, fmt.Errorf("unknown task source")
	}
	dir := m.StateDir
	for _, part := range []string{"", s.ID, strconv.FormatUint(s.Generation, 10), "tasks", fmt.Sprintf("%x", sha256.Sum256([]byte(s.Name)))} {
		dir = filepath.Join(dir, part)
		st, err := os.Lstat(dir)
		if err != nil {
			return nil, err
		}
		if !st.IsDir() || st.Mode().Perm()&0077 != 0 {
			return nil, fmt.Errorf("expected private task directory")
		}
	}
	path := filepath.Join(dir, "tasks.json")
	st, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 {
		return nil, fmt.Errorf("expected private task queue")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	actual, err := f.Stat()
	if err != nil || !os.SameFile(st, actual) {
		return nil, fmt.Errorf("task source changed")
	}
	raw, err := io.ReadAll(io.LimitReader(f, (12<<20)+1))
	if err != nil {
		return nil, err
	}
	return ops.PreviewImport(ops.OwnerKey{ID: s.ClusterIdentity, Key: root.ForCluster(s.ID, s.Generation)}, m.NodeID, raw)
}
