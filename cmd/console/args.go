// Copyright 2016 CodisLabs. All Rights Reserved.
// Licensed under the MIT (MIT-LICENSE.txt) license.

package main

import (
	"flag"
	"fmt"

	"github.com/realli07kkk/kibikv/cmd/internal/cli"
	coordarg "github.com/realli07kkk/kibikv/cmd/internal/coordinator"
	"github.com/realli07kkk/kibikv/pkg/coreclient"
)

type consoleConfig struct {
	Version cli.Bool

	NCPU          cli.String
	Log           cli.String
	LogLevel      cli.String
	AssetsDir     cli.String
	Pidfile       cli.String
	CoreList      cli.String
	CoreEndpoints cli.String
	Listen        cli.String
	ConsoleDir    cli.String
	InitConsole   cli.String
	TLSCert       cli.String
	TLSKey        cli.String
	TLSClientCA   cli.String

	// Coordinator holds the shared --etcd/--etcd-config options. Etcd is the
	// parsed selection: it is filled exactly when the dynamic source was
	// chosen, when neither static nor native routing is configured.
	Coordinator coordarg.Flags
	Etcd        coordarg.Args
}

var consoleFlagAliases = map[string]string{
	"dashboard-list": "core-list",
	"d":              "core-list",
	"l":              "log",
}

func newConsoleFlagSet(cfg *consoleConfig) *flag.FlagSet {
	fs := flag.NewFlagSet("kibikv-console", flag.ContinueOnError)
	fs.Var(&cfg.Version, "version", "print version")
	fs.Var(&cfg.NCPU, "ncpu", "set runtime.GOMAXPROCS to N or use auto")
	fs.Var(&cfg.Log, "log", "set path/name of daily rotated log file")
	fs.Var(&cfg.LogLevel, "log-level", "set the log-level")
	fs.Var(&cfg.AssetsDir, "assets-dir", "set the assets directory")
	fs.Var(&cfg.Pidfile, "pidfile", "write process id to file")
	fs.Var(&cfg.CoreEndpoints, "core-endpoints", "comma-separated Core addresses for managed clusters")
	fs.Var(&cfg.CoreList, "core-list", "set list of cores")
	fs.Var(&cfg.Listen, "listen", "set the listen address")
	fs.Var(&cfg.ConsoleDir, "console-auth-dir", "load management accounts and signing keys")
	fs.Var(&cfg.InitConsole, "init-console", "initialize a new private console directory from standard input")
	fs.Var(&cfg.TLSCert, "tls-cert-file", "serve HTTPS using this PEM certificate chain")
	fs.Var(&cfg.TLSKey, "tls-key-file", "private key for the Console listener")
	fs.Var(&cfg.TLSClientCA, "tls-client-ca-file", "require client certificates signed by this CA")
	cfg.Coordinator.Bind(fs)
	return fs
}

func parseConsoleArgs(args []string) (*consoleConfig, bool, error) {
	cfg := &consoleConfig{}
	parsed, help, err := cli.Parse(newConsoleFlagSet(cfg), args, consoleFlagAliases)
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
			return nil, false, fmt.Errorf("invalid Console TLS configuration")
		}
	}
	etcd, etcdSet, err := cfg.Coordinator.Parse()
	if err != nil {
		return nil, false, err
	}

	if !cfg.Listen.Provided {
		return nil, false, fmt.Errorf("option --listen is required")
	}
	if cfg.CoreEndpoints.Provided {
		if cfg.CoreList.Provided || etcdSet || cfg.ConsoleDir.Value == "" {
			return nil, false, fmt.Errorf("--core-endpoints requires --console-auth-dir and excludes other core sources")
		}
		if _, err := coreclient.Endpoints(cfg.CoreEndpoints.Value); err != nil {
			return nil, false, err
		}
		return cfg, false, nil
	}
	// The static core list and the dynamic etcd source are mutually
	// exclusive. Giving both shared options counts as one source: --etcd
	// supplies the addresses while --etcd-config supplies the connection
	// options of the same selection.
	if cfg.CoreList.Provided && etcdSet {
		return nil, false, fmt.Errorf("option --core-list is mutually exclusive with --etcd/--etcd-config, use exactly one core source")
	}
	if !cfg.CoreList.Provided && !etcdSet {
		return nil, false, fmt.Errorf("exactly one core source is required: --core-list or --etcd/--etcd-config")
	}
	cfg.Etcd = etcd
	return cfg, false, nil
}
