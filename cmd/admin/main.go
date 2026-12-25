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
	kibikv-admin --cluster-plan=FILE [--core=ADDR | --probe=keys|sample|metrics]
	kibikv-admin --deployment-preflight=PROFILE (--core-config=FILE|--proxy-config=FILE) [--product=NAME] [--admin-cidr=CIDR] [--etcd-config=FILE] [--etcd=URL[,URL...]]
	kibikv-admin [-v] --proxy=ADDR [--auth=AUTH] [config|model|stats|slots]
	kibikv-admin [-v] --proxy=ADDR [--auth=AUTH]  --start
	kibikv-admin [-v] --proxy=ADDR [--auth=AUTH]  --shutdown
	kibikv-admin [-v] --proxy=ADDR [--auth=AUTH]  --log-level=LEVEL
	kibikv-admin [-v] --proxy=ADDR [--auth=AUTH]  --fillslots=FILE [--locked]
	kibikv-admin [-v] --proxy=ADDR [--auth=AUTH]  --reset-stats
	kibikv-admin [-v] --proxy=ADDR [--auth=AUTH]  --forcegc
	kibikv-admin [-v] --core=ADDR[,ADDR...] --cluster=NAME (--leadership|--operation=ID|--switch-master --record-epoch=N --confirm)
	kibikv-admin [-v] --core=ADDR[,ADDR...] --cluster=NAME --move-slot --sid=ID --gid-from=ID --gid-to=ID --record-epoch=N --confirm
    kibikv-admin [-v] --core=ADDR[,ADDR...] --cluster=NAME (--tasks|--task-change=FILE|--task-audit|--task-check=ID)
 kibikv-admin [-v] --core=ADDR                [config|model|stats|slots|group|proxy|recovery]
	kibikv-admin [-v] --core=ADDR                 --recovery-ack=ID --record-epoch=N --record-version=N --confirm
	kibikv-admin [-v] --core=ADDR                 --shutdown
	kibikv-admin [-v] --core=ADDR                 --reload
	kibikv-admin [-v] --core=ADDR                 --log-level=LEVEL
	kibikv-admin [-v] --core=ADDR                 --slots-assign   --beg=ID --end=ID (--gid=ID|--offline) [--confirm]
	kibikv-admin [-v] --core=ADDR                 --slots-status
	kibikv-admin [-v] --core=ADDR                 --list-proxy
	kibikv-admin [-v] --core=ADDR                 --create-proxy   --addr=ADDR
	kibikv-admin [-v] --core=ADDR                 --online-proxy   --addr=ADDR
	kibikv-admin [-v] --core=ADDR                 --remove-proxy  (--addr=ADDR|--token=TOKEN|--pid=ID)       [--force]
	kibikv-admin [-v] --core=ADDR                 --reinit-proxy  (--addr=ADDR|--token=TOKEN|--pid=ID|--all) [--force]
	kibikv-admin [-v] --core=ADDR                 --proxy-status
	kibikv-admin [-v] --core=ADDR                 --list-group
	kibikv-admin [-v] --core=ADDR                 --create-group   --gid=ID
	kibikv-admin [-v] --core=ADDR                 --remove-group   --gid=ID
	kibikv-admin [-v] --core=ADDR                 --resync-group  [--gid=ID | --all]
	kibikv-admin [-v] --core=ADDR                 --group-add      --gid=ID --addr=ADDR [--datacenter=DATACENTER]
	kibikv-admin [-v] --core=ADDR                 --group-del      --gid=ID --addr=ADDR
	kibikv-admin [-v] --core=ADDR                 --group-status
	kibikv-admin [-v] --core=ADDR                 --replica-groups --gid=ID --addr=ADDR (--enable|--disable)
	kibikv-admin [-v] --core=ADDR                 --promote-server --gid=ID --addr=ADDR
	kibikv-admin [-v] --core=ADDR                 --sync-action    --create --addr=ADDR
	kibikv-admin [-v] --core=ADDR                 --sync-action    --remove --addr=ADDR
	kibikv-admin [-v] --core=ADDR                 --slot-action    --create --sid=ID --gid=ID
	kibikv-admin [-v] --core=ADDR                 --slot-action    --remove --sid=ID
	kibikv-admin [-v] --core=ADDR                 --slot-action    --create-some  --gid-from=ID --gid-to=ID --num-slots=N
	kibikv-admin [-v] --core=ADDR                 --slot-action    --create-range --beg=ID --end=ID --gid=ID
	kibikv-admin [-v] --core=ADDR                 --slot-action    --interval=VALUE
	kibikv-admin [-v] --core=ADDR                 --slot-action    --disabled=VALUE
	kibikv-admin [-v] --core=ADDR                 --rebalance     [--confirm]
	kibikv-admin [-v] --core=ADDR                 --acl
	kibikv-admin [-v] --core=ADDR                 --acl-set=FILE  [--confirm]
	kibikv-admin [-v] --core=ADDR                 --acl-sync
	kibikv-admin [-v] --core=ADDR                 --rdb-analysis-remote-fetch --server=ADDR [--topn=N] [--prefix-sep=SEP] [--max-depth=N] [--regex=REGEX] [--include-expired]
	kibikv-admin [-v] --core=ADDR                 --pitr-create   --server=ADDR --truncate-ts=TS
	kibikv-admin [-v] --core=ADDR                 --pitr-list
	kibikv-admin [-v] --core=ADDR                 --pitr-get      --job=ID
	kibikv-admin [-v] --core=ADDR                 --pitr-cancel   --job=ID
	kibikv-admin [-v] --core=ADDR                 --pitr-remove   --job=ID
	kibikv-admin [-v] --core=ADDR                 --sentinel-add   --addr=ADDR
	kibikv-admin [-v] --core=ADDR                 --sentinel-del   --addr=ADDR [--force]
	kibikv-admin [-v] --core=ADDR                 --sentinel-resync
	kibikv-admin [-v] --etcd-preflight           [--product=NAME] (--etcd=URL[,URL...]|--etcd-config=FILE)
    kibikv-admin [-v] --show-lock                --product=NAME (--etcd=URL[,URL...]|--etcd-config=FILE)
	kibikv-admin [-v] --remove-lock              --product=NAME --expected-revision=REV --confirm (--etcd=URL[,URL...]|--etcd-config=FILE)
	kibikv-admin [-v] --config-dump              --product=NAME (--etcd=URL[,URL...]|--etcd-config=FILE)
	kibikv-admin [-v] --config-convert=FILE
	kibikv-admin [-v] --config-restore=FILE      --product=NAME (--etcd=URL[,URL...]|--etcd-config=FILE) [--confirm]
	kibikv-admin [-v] --core-list                                (--etcd=URL[,URL...]|--etcd-config=FILE)

Examples:
	kibikv-admin --etcd-config=etcd.toml --cluster=demo --show-lock
	kibikv-admin --etcd-config=etcd.toml --cluster=demo --remove-lock --expected-revision=417 --confirm

Legacy spelling:
	kibikv-admin --etcd-config=etcd.toml --product=demo --show-lock
	kibikv-admin --etcd-config=etcd.toml --product=demo --remove-lock --expected-revision=417 --confirm

Options:
	--core=ADDR                     connect to the Core management API
    --cluster=NAME                  select a managed cluster with --core or a cluster for offline checks
    --move-slot                     start an online slot move and return the operation receipt
    --leadership                    inspect this node and the current Core Master
    --switch-master                 trigger a new Core Master election with --record-epoch=N --confirm
    --step-down                     legacy alias of --switch-master
    --operation=UUID                query a managed operation for this caller
	--core-list                     print cluster names and Core addresses for Console
	--deployment-preflight=PROFILE  offline checks for development, staging or production
	--probe=MODE                    list canaries offline (keys) or explicitly read via Proxy (sample, metrics)
	--cluster-plan=FILE             offline topology checks, add --core for read-only online comparison
	--core-config=FILE              check the Core TOML without connecting
	--proxy-config=FILE             check the Proxy TOML without connecting
	--admin-cidr=CIDR               narrow the management listener to this subnet
	-a AUTH, --auth=AUTH
	-x ADDR, --addr=ADDR
	-t TOKEN, --token=TOKEN
	-g ID, --gid=ID
	--etcd=URL[,URL...]         etcd endpoints; takes precedence over --etcd-config
	--etcd-config=FILE          etcd connection file (endpoints, credentials, TLS)
	--product=NAME              legacy alias of --cluster for metadata access or preflight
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
--config-dump, --config-restore, --core-list) need at least one of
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
	} else if cfg.Core.Provided {
		operation = "admin.core"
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
	case cfg.Core.Provided:
		configure := rpc.ConfigureCoreClient
		if cfg.Cluster.Provided {
			configure = rpc.ConfigureNativeCoreClient
		}
		if err := configure(consoleauth.CLI); err != nil {
			log.PanicError(err, "configure core identity")
		}
		new(cmdCore).Main(cfg)
	default:
		new(cmdAdmin).Main(cfg)
	}
	ok = true
}
