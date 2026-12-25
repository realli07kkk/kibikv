// Copyright 2016 CodisLabs. All Rights Reserved.
// Licensed under the MIT (MIT-LICENSE.txt) license.

package main

import (
	"flag"
	"fmt"

	"github.com/realli07kkk/kibikv/cmd/internal/cli"
	coordarg "github.com/realli07kkk/kibikv/cmd/internal/coordinator"
)

type coreConfig struct {
	DefaultConfig cli.Bool
	Version       cli.Bool

	NCPU         cli.String
	Config       cli.String
	Clusters     cli.String
	ClusterOp    cli.String
	Log          cli.String
	LogLevel     cli.String
	HostAdmin    cli.String
	Pidfile      cli.String
	clusterFlags cli.ClusterFlags
	ProductName  cli.String
	ProductAuth  cli.String

	Coordinator    coordarg.Flags
	CoordinatorArg coordarg.Args
}

var coreFlagAliases = map[string]string{
	"c": "config",
	"l": "log",
}

func newCoreFlagSet(cfg *coreConfig) *flag.FlagSet {
	fs := flag.NewFlagSet("kibikv-core", flag.ContinueOnError)
	fs.Var(&cfg.DefaultConfig, "default-config", "print the default configuration")
	fs.Var(&cfg.Version, "version", "print version")
	fs.Var(&cfg.NCPU, "ncpu", "set runtime.GOMAXPROCS to N or use auto")
	fs.Var(&cfg.Clusters, "clusters", "run a shared Core with a cluster manifest")
	fs.Var(&cfg.ClusterOp, "cluster-op", "offline managed-cluster operation file")
	fs.Var(&cfg.Config, "config", "run with the specific configuration")
	fs.Var(&cfg.Log, "log", "set path/name of daily rotated log file")
	fs.Var(&cfg.LogLevel, "log-level", "set the log-level")
	fs.Var(&cfg.HostAdmin, "host-admin", "set the admin listen address")
	fs.Var(&cfg.Pidfile, "pidfile", "write process id to file")
	cfg.clusterFlags.Bind(fs)
	fs.Var(&cfg.ProductName, "product_name", "set cluster name (legacy alias for --cluster-name)")
	fs.Var(&cfg.ProductAuth, "product_auth", "set product auth")
	cfg.Coordinator.Bind(fs)
	return fs
}

func parseCoreArgs(args []string) (*coreConfig, bool, error) {
	cfg := &coreConfig{}
	parsed, help, err := cli.Parse(newCoreFlagSet(cfg), args, coreFlagAliases)
	if help || err != nil {
		return nil, help, err
	}
	if err := cfg.clusterFlags.Apply(&cfg.ProductName, &cfg.ProductAuth); err != nil {
		return nil, false, err
	}
	if len(parsed.Positionals) != 0 {
		return nil, false, fmt.Errorf("unexpected argument %q", parsed.Positionals[0])
	}

	if parsed.IsSet("default-config") || parsed.IsSet("version") {
		if _, err := parsed.ExactlyOne("default-config", "version"); err != nil {
			return nil, false, err
		}
		if err := parsed.Only("default-config", "version"); err != nil {
			return nil, false, err
		}
		return cfg, false, nil
	}

	coordinator, _, err := cfg.Coordinator.Parse()
	if err != nil {
		return nil, false, err
	}
	if cfg.ClusterOp.Provided && !cfg.Clusters.Provided {
		return nil, false, fmt.Errorf("--cluster-op requires --clusters")
	}
	if cfg.Clusters.Provided && (cfg.ProductName.Provided || cfg.ProductAuth.Provided || cfg.Config.Provided || cfg.HostAdmin.Provided) {
		return nil, false, fmt.Errorf("--clusters conflicts with single-cluster options")
	}
	cfg.CoordinatorArg = coordinator
	return cfg, false, nil
}
