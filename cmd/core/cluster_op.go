package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/models"
	"github.com/realli07kkk/kibikv/pkg/models/etcd"
	"github.com/realli07kkk/kibikv/pkg/topom"
)

// 危险操作单独执行，不随节点启动重放。身份、预期版本及隔离确认全部显式给出。
type clusterOperation struct {
	models.ClusterIdentity
	LegacyInterval string `json:"legacy_interval,omitempty"`
	NoMaintains    bool   `json:"no_maintains,omitempty"`
	Action         string `json:"action"`
	Expected       int64  `json:"expected_revision,omitempty"`
	Isolated       bool   `json:"isolation_confirmed,omitempty"`
	Kind           string `json:"kind,omitempty"`
	ResourceID     string `json:"resource_id,omitempty"`
	DrainID        string `json:"drain_id,omitempty"`
	Output         string `json:"output_dir,omitempty"`
}

func runClusterOperation(m nodeManifest, cfg *coreConfig) error {
	var op clusterOperation
	if err := readJSON(cfg.ClusterOp.Value, &op); err != nil {
		return err
	}
	if err := op.Validate(); err != nil {
		return err
	}
	for _, spec := range m.Clusters {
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
			plan, _, authority, err := m.plan(spec, config, etcdID)
			if err != nil {
				return err
			}
			if _, err := newBudget(m, m.Nodes[m.NodeID]); err != nil {
				return err
			}
			return client.ChangeLeaseMode(op.Action, plan, authority, op.Expected, op.DrainID)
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
