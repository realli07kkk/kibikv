// Copyright 2016 CodisLabs. All Rights Reserved.
// Licensed under the MIT (MIT-LICENSE.txt) license.

package main

import (
	"flag"
	"fmt"

	"github.com/realli07kkk/kibikv/cmd/internal/cli"
	coordarg "github.com/realli07kkk/kibikv/cmd/internal/coordinator"
)

type feConfig struct {
	Version cli.Bool

	NCPU          cli.String
	Log           cli.String
	LogLevel      cli.String
	AssetsDir     cli.String
	Pidfile       cli.String
	DashboardList cli.String
	Listen        cli.String
	ConsoleDir    cli.String
	InitConsole   cli.String
	TLSCert       cli.String
	TLSKey        cli.String
	TLSClientCA   cli.String

	// Coordinator holds the shared --etcd/--etcd-config options. Etcd is the
	// parsed selection: it is filled exactly when the dynamic source was
	// chosen, that is when --dashboard-list was not given.
	Coordinator coordarg.Flags
	Etcd        coordarg.Args
}

var feFlagAliases = map[string]string{
	"d": "dashboard-list",
	"l": "log",
}

func newFEFlagSet(cfg *feConfig) *flag.FlagSet {
	fs := flag.NewFlagSet("kibikv-fe", flag.ContinueOnError)
	fs.Var(&cfg.Version, "version", "print version")
	fs.Var(&cfg.NCPU, "ncpu", "set runtime.GOMAXPROCS to N or use auto")
	fs.Var(&cfg.Log, "log", "set path/name of daily rotated log file")
	fs.Var(&cfg.LogLevel, "log-level", "set the log-level")
	fs.Var(&cfg.AssetsDir, "assets-dir", "set the assets directory")
	fs.Var(&cfg.Pidfile, "pidfile", "write process id to file")
	fs.Var(&cfg.DashboardList, "dashboard-list", "set list of dashboards")
	fs.Var(&cfg.Listen, "listen", "set the listen address")
	fs.Var(&cfg.ConsoleDir, "console-auth-dir", "load management accounts and signing keys")
	fs.Var(&cfg.InitConsole, "init-console", "initialize a new private console directory from standard input")
	fs.Var(&cfg.TLSCert, "tls-cert-file", "serve HTTPS using this PEM certificate chain")
	fs.Var(&cfg.TLSKey, "tls-key-file", "private key for the FE listener")
	fs.Var(&cfg.TLSClientCA, "tls-client-ca-file", "require client certificates signed by this CA")
	cfg.Coordinator.Bind(fs)
	return fs
}

func parseFEArgs(args []string) (*feConfig, bool, error) {
	cfg := &feConfig{}
	parsed, help, err := cli.Parse(newFEFlagSet(cfg), args, feFlagAliases)
	if help || err != nil {
		return nil, help, err
	}
	if len(parsed.Positionals) != 0 {
		return nil, false, fmt.Errorf("unexpected argument %q", parsed.Positionals[0])
	}

	if parsed.IsSet("version") {
		if err := parsed.Only("version"); err != nil {
			return nil, false, err
		}
		return cfg, false, nil
	}

	if cfg.InitConsole.Provided {
		if err := parsed.Only("init-console"); err != nil {
			return nil, false, err
		}
		if cfg.InitConsole.Value == "" {
			return nil, false, fmt.Errorf("expected a new console directory")
		}
		return cfg, false, nil
	}
	if cfg.ConsoleDir.Provided && cfg.ConsoleDir.Value == "" {
		return nil, false, fmt.Errorf("empty --console-auth-dir")
	}

	if cfg.TLSCert.Provided || cfg.TLSKey.Provided || cfg.TLSClientCA.Provided {
		if cfg.TLSCert.Value == "" || cfg.TLSKey.Value == "" || cfg.TLSClientCA.Provided && cfg.TLSClientCA.Value == "" {
			return nil, false, fmt.Errorf("invalid FE TLS configuration")
		}
	}
	etcd, etcdSet, err := cfg.Coordinator.Parse()
	if err != nil {
		return nil, false, err
	}

	if !cfg.Listen.Provided {
		return nil, false, fmt.Errorf("option --listen is required")
	}
	// The static dashboard list and the dynamic etcd source are mutually
	// exclusive. Giving both shared options counts as one source: --etcd
	// supplies the addresses while --etcd-config supplies the connection
	// options of the same selection.
	if cfg.DashboardList.Provided && etcdSet {
		return nil, false, fmt.Errorf("option --dashboard-list is mutually exclusive with --etcd/--etcd-config, use exactly one dashboard source")
	}
	if !cfg.DashboardList.Provided && !etcdSet {
		return nil, false, fmt.Errorf("exactly one dashboard source is required: --dashboard-list or --etcd/--etcd-config")
	}
	cfg.Etcd = etcd
	return cfg, false, nil
}
