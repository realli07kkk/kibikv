// Copyright 2016 CodisLabs. All Rights Reserved.
// Licensed under the MIT (MIT-LICENSE.txt) license.

package main

import (
	"context"
	"fmt"
	"os"
	"sync"

	"github.com/realli07kkk/kibikv/pkg/consoleauth"
	"github.com/realli07kkk/kibikv/pkg/telemetry"
	"github.com/realli07kkk/kibikv/pkg/utils"
	"github.com/realli07kkk/kibikv/pkg/utils/log"
	"github.com/realli07kkk/kibikv/pkg/utils/rpc"
)

// adminUsage documents the kibikv-admin command-line contract. It is kept as
// the single source of truth for --help output; parseAdminArgs maps every
// documented line to explicit flag/required/mutual-exclusion validation.
var adminUsage = `
Usage:
	kibikv-admin --version
	kibikv-admin --cluster-plan=FILE [--dashboard=ADDR | --probe=keys|sample|metrics]
	kibikv-admin --deployment-preflight=PROFILE (--dashboard-config=FILE|--proxy-config=FILE) [--product=NAME] [--admin-cidr=CIDR] [--etcd-config=FILE] [--etcd=URL[,URL...]]
	kibikv-admin [-v] --proxy=ADDR [--auth=AUTH] [config|model|stats|slots]
	kibikv-admin [-v] --proxy=ADDR [--auth=AUTH]  --start
	kibikv-admin [-v] --proxy=ADDR [--auth=AUTH]  --shutdown
	kibikv-admin [-v] --proxy=ADDR [--auth=AUTH]  --log-level=LEVEL
	kibikv-admin [-v] --proxy=ADDR [--auth=AUTH]  --fillslots=FILE [--locked]
	kibikv-admin [-v] --proxy=ADDR [--auth=AUTH]  --reset-stats
	kibikv-admin [-v] --proxy=ADDR [--auth=AUTH]  --forcegc
	kibikv-admin [-v] --dashboard=ADDR           [config|model|stats|slots|group|proxy|recovery]
	kibikv-admin [-v] --dashboard=ADDR            --recovery-ack=ID --record-epoch=N --record-version=N --confirm
	kibikv-admin [-v] --dashboard=ADDR            --shutdown
	kibikv-admin [-v] --dashboard=ADDR            --reload
	kibikv-admin [-v] --dashboard=ADDR            --log-level=LEVEL
	kibikv-admin [-v] --dashboard=ADDR            --slots-assign   --beg=ID --end=ID (--gid=ID|--offline) [--confirm]
	kibikv-admin [-v] --dashboard=ADDR            --slots-status
	kibikv-admin [-v] --dashboard=ADDR            --list-proxy
	kibikv-admin [-v] --dashboard=ADDR            --create-proxy   --addr=ADDR
	kibikv-admin [-v] --dashboard=ADDR            --online-proxy   --addr=ADDR
	kibikv-admin [-v] --dashboard=ADDR            --remove-proxy  (--addr=ADDR|--token=TOKEN|--pid=ID)       [--force]
	kibikv-admin [-v] --dashboard=ADDR            --reinit-proxy  (--addr=ADDR|--token=TOKEN|--pid=ID|--all) [--force]
	kibikv-admin [-v] --dashboard=ADDR            --proxy-status
	kibikv-admin [-v] --dashboard=ADDR            --list-group
	kibikv-admin [-v] --dashboard=ADDR            --create-group   --gid=ID
	kibikv-admin [-v] --dashboard=ADDR            --remove-group   --gid=ID
	kibikv-admin [-v] --dashboard=ADDR            --resync-group  [--gid=ID | --all]
	kibikv-admin [-v] --dashboard=ADDR            --group-add      --gid=ID --addr=ADDR [--datacenter=DATACENTER]
	kibikv-admin [-v] --dashboard=ADDR            --group-del      --gid=ID --addr=ADDR
	kibikv-admin [-v] --dashboard=ADDR            --group-status
	kibikv-admin [-v] --dashboard=ADDR            --replica-groups --gid=ID --addr=ADDR (--enable|--disable)
	kibikv-admin [-v] --dashboard=ADDR            --promote-server --gid=ID --addr=ADDR
	kibikv-admin [-v] --dashboard=ADDR            --sync-action    --create --addr=ADDR
	kibikv-admin [-v] --dashboard=ADDR            --sync-action    --remove --addr=ADDR
	kibikv-admin [-v] --dashboard=ADDR            --slot-action    --create --sid=ID --gid=ID
	kibikv-admin [-v] --dashboard=ADDR            --slot-action    --remove --sid=ID
	kibikv-admin [-v] --dashboard=ADDR            --slot-action    --create-some  --gid-from=ID --gid-to=ID --num-slots=N
	kibikv-admin [-v] --dashboard=ADDR            --slot-action    --create-range --beg=ID --end=ID --gid=ID
	kibikv-admin [-v] --dashboard=ADDR            --slot-action    --interval=VALUE
	kibikv-admin [-v] --dashboard=ADDR            --slot-action    --disabled=VALUE
	kibikv-admin [-v] --dashboard=ADDR            --rebalance     [--confirm]
	kibikv-admin [-v] --dashboard=ADDR            --acl
	kibikv-admin [-v] --dashboard=ADDR            --acl-set=FILE  [--confirm]
	kibikv-admin [-v] --dashboard=ADDR            --acl-sync
	kibikv-admin [-v] --dashboard=ADDR            --rdb-analysis-remote-fetch --server=ADDR [--topn=N] [--prefix-sep=SEP] [--max-depth=N] [--regex=REGEX] [--include-expired]
	kibikv-admin [-v] --dashboard=ADDR            --pitr-create   --server=ADDR --truncate-ts=TS
	kibikv-admin [-v] --dashboard=ADDR            --pitr-list
	kibikv-admin [-v] --dashboard=ADDR            --pitr-get      --job=ID
	kibikv-admin [-v] --dashboard=ADDR            --pitr-cancel   --job=ID
	kibikv-admin [-v] --dashboard=ADDR            --pitr-remove   --job=ID
	kibikv-admin [-v] --dashboard=ADDR            --sentinel-add   --addr=ADDR
	kibikv-admin [-v] --dashboard=ADDR            --sentinel-del   --addr=ADDR [--force]
	kibikv-admin [-v] --dashboard=ADDR            --sentinel-resync
	kibikv-admin [-v] --etcd-preflight           [--product=NAME] (--etcd=URL[,URL...]|--etcd-config=FILE)
    kibikv-admin [-v] --show-lock                --product=NAME (--etcd=URL[,URL...]|--etcd-config=FILE)
	kibikv-admin [-v] --remove-lock              --product=NAME --expected-revision=REV --confirm (--etcd=URL[,URL...]|--etcd-config=FILE)
	kibikv-admin [-v] --config-dump              --product=NAME (--etcd=URL[,URL...]|--etcd-config=FILE)
	kibikv-admin [-v] --config-convert=FILE
	kibikv-admin [-v] --config-restore=FILE      --product=NAME (--etcd=URL[,URL...]|--etcd-config=FILE) [--confirm]
	kibikv-admin [-v] --dashboard-list                           (--etcd=URL[,URL...]|--etcd-config=FILE)

Examples:
	kibikv-admin --etcd-config=etcd.toml --product=demo --show-lock
	kibikv-admin --etcd-config=etcd.toml --product=demo --remove-lock --expected-revision=417 --confirm

Options:
	--deployment-preflight=PROFILE  offline checks for development, staging or production
	--probe=MODE                    list canaries offline (keys) or explicitly read via Proxy (sample, metrics)
	--cluster-plan=FILE             offline topology checks, add --dashboard for read-only online comparison
	--dashboard-config=FILE         check the Dashboard TOML without connecting
	--proxy-config=FILE             check the Proxy TOML without connecting
	--admin-cidr=CIDR               narrow the management listener to this subnet
	-a AUTH, --auth=AUTH
	-x ADDR, --addr=ADDR
	-t TOKEN, --token=TOKEN
	-g ID, --gid=ID
	--etcd=URL[,URL...]         etcd endpoints; takes precedence over --etcd-config
	--etcd-config=FILE          etcd connection file (endpoints, credentials, TLS)
	--product=NAME              product for metadata access or expected name for offline checks
	--expected-revision=REV     create_revision of the lock --remove-lock may delete
	--confirm                   confirm a destructive command
	--server=ADDR
	--topn=N
	--prefix-sep=SEP
	--max-depth=N
	--regex=REGEX
	--acl-set=FILE
	--truncate-ts=TS
	--job=ID

The commands that read the metadata directly (--show-lock, --remove-lock,
--config-dump, --config-restore, --dashboard-list) need at least one of
--etcd and --etcd-config. zookeeper, filesystem and consul are no longer
supported.
`

func main() {
	cfg, help, err := parseAdminArgs(os.Args[1:])
	if err != nil {
		log.PanicError(err, "parse arguments failed")
	}
	if help {
		fmt.Print(adminUsage)
		return
	}
	if cfg.Version.Value {
		fmt.Println("version:", utils.Version)
		fmt.Println("compile:", utils.Compile)
		fmt.Println("component: kibikv-admin")
		return
	}
	// 预检仅访问本机文件。即使进程设置了 OTLP 端点，也不初始化上报或管理客户端。
	if cfg.Command == "deployment-preflight" {
		os.Exit(runDeploymentPreflight(cfg, os.Stdout))
	}
	if cfg.Command == "cluster-plan" {
		log.SetLevel(log.LevelInfo)
		if cfg.Probe.Provided {
			os.Exit(runProbe(cfg, os.Stdout, os.Stderr))
		}
		os.Exit(runClusterPlan(cfg, os.Stdout))
	}
	log.SetLevel(log.LevelInfo)

	if cfg.Verbose.Value {
		log.SetLevel(log.LevelDebug)
	}

	otel, err := telemetry.Open("admin", "", nil)
	if err != nil {
		log.PanicError(err, "configure telemetry")
	}
	operation := "admin.coordinator"
	if cfg.Proxy.Provided {
		operation = "admin.proxy"
	} else if cfg.Dashboard.Provided {
		operation = "admin.dashboard"
	}
	ok := false
	if otel != nil {
		done := otel.Begin(context.Background(), operation)
		var once sync.Once
		finish := func(success bool) {
			once.Do(func() {
				done(success)
				otel.Close()
			})
		}
		logger := log.GetStdLog()
		logger.SetBeforeExit(func() { finish(false) })
		defer logger.SetBeforeExit(nil)
		defer func() { finish(ok) }()
	}
	switch {
	case cfg.Proxy.Provided:
		if err := rpc.ConfigureProxyAdminClient(); err != nil {
			log.PanicError(err, "configure proxy admin TLS")
		}
		new(cmdProxy).Main(cfg)
	case cfg.Dashboard.Provided:
		if err := rpc.ConfigureDashboardClient(consoleauth.CLI); err != nil {
			log.PanicError(err, "configure dashboard identity")
		}
		new(cmdDashboard).Main(cfg)
	default:
		new(cmdAdmin).Main(cfg)
	}
	ok = true
}
