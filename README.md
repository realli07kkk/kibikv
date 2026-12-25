<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="assets/brand/logo-dark.svg">
    <source media="(prefers-color-scheme: light)" srcset="assets/brand/logo-light.svg">
    <img alt="KibiKV" src="assets/brand/logo.png" width="350">
  </picture>
</p>

<p align="center"><strong>1024 Slots. One Logical Database.</strong></p>
<p align="center">English · <a href="README_zh.md">简体中文</a> · <a href="site/README.md">User guide (中文)</a> · <a href="doc/README.md">Engineering docs</a></p>

# KibiKV

A distributed in-memory data platform powered by Valkey, featuring transparent sharding, online scaling, high availability, traffic management, observability, and data management.

KibiKV is an independently maintained fork of [Codis](https://github.com/CodisLabs/codis), originally developed by Wandoujia and CodisLabs. We thank the original authors and all Codis contributors for building the foundation of this project. KibiKV follows its own roadmap and release cycle. This is not an official CodisLabs release.

## Why KibiKV?

Connect a Redis client to a proxy and use ordinary keys. The proxy looks up each key's slot locally. When you add capacity, the Core can move slots to new server groups while clients keep using the same endpoints. Operators can inspect routing, set limits and investigate a slow request from one console.

The name combines **Kibi**, the binary prefix for 2¹⁰ or 1024, and **KV**, short for Key-Value. The 1024 slots are a tribute to the transparent sharding design inherited from Codis.

## How a request reaches its data

![A tagged key maps to slot 136. The proxy looks up Group 1 without contacting etcd.](doc/pictures/architecture.png)

For `GET cart:{42}`, the proxy computes `CRC32("42") % 1024` and looks up slot 136. A second key such as `orders:{42}` travels with it during tag-aware migration. The group boundaries in the diagram are an example. The Core publishes the actual map. External etcd 3.7.x stores topology, configuration and the cluster lock. The server groups hold the keys.

| Component | Role |
| --- | --- |
| `kibikv-server` | Customized Valkey 9.2.2 with slot migration, replication and persistence |
| `kibikv-proxy` | Redis protocol endpoint, slot routing and traffic policies |
| `kibikv-core` | Topology, online scaling, configuration and operational jobs |
| `kibikv-admin` | Management CLI, metadata inspection and lock recovery |
| `kibikv-ha` | Health checks and requests for guarded replica promotion |
| `kibikv-console` | KibiKV Console and management API gateway |
| `kibikv-shake` | A separate RedisShake-based worker for each data transfer |
| `kibikv-bench` | [Standalone load generator](tools/kibikv-bench/README.md) with slot coverage checks |

## What operators can do

- **Scale and recover** by reviewing a [balance plan](doc/smart_balance_zh.md), migrating slots and tracking replication health. Configure replicas and a failover strategy before relying on high availability.
- **Control access and traffic** with [ACLs](doc/kibikv_acl_zh.md), cluster roles and TLS. Apply [rate limits](doc/proxy_qps_rate_limit_zh.md) by source, account, command, key, slot or group. Tune [read routing](doc/read_routing_zh.md), [hot-key caching](doc/proxy_hot_key_cache_zh.md) and [command mirroring](doc/proxy_mirror_zh.md) independently.
- **Investigate incidents** with [live diagnostics](doc/online_diagnostics_zh.md) to inspect latency, hot keys and sessions. Compare [historical metrics](doc/history_monitoring_zh.md), review [alerts](doc/alerts_zh.md) and track [tasks](doc/tasks_zh.md) and audit events.
- **Manage data** across clusters. [Migrate and verify keys](doc/data_migration_zh.md), [analyze RDB files](doc/rdb_analysis_zh.md) and [archive existing snapshots](doc/backup_zh.md) locally or to compatible S3 storage with read-back verification. [Point-in-time recovery](doc/pitr_flashback_zh.md) uses timestamped AOF files on one server. Group archives do not constitute a synchronized cluster snapshot.

## Try the console

![KibiKV Console comparing two proxies in the built-in Mock environment](doc/pictures/console-overview.png)

This is the built-in **Mock** dataset. The chart illustrates the interface and carries no benchmark claim. See [login](doc/pictures/console-login.png), [slot assignment](doc/pictures/console-slots.png), [proxy instances](doc/pictures/console-proxies.png) and [mobile navigation](doc/pictures/console-mobile.png).

From the repository root, run a local preview with an empty Core list. You only need the Go build environment and Make for this step.

```sh
make kibikv-console
demo_dir=$(mktemp -d)
printf '[]\n' > "$demo_dir/cores.json"
./bin/kibikv-console --listen=127.0.0.1:18080 --core-list="$demo_dir/cores.json"
```

Open [the local preview](http://127.0.0.1:18080/?mock=1#/kibikv-demo/overview). Refreshing resets changes to the Mock data. Press Ctrl+C to stop the preview.

## Build and run

Use a clean checkout. The [Go module](go.mod) declares Go 1.26.1 and selects toolchain 1.27.5. A full build requires Make, C/C++17, autotools and Python 3. See [build and release](doc/build_and_release_zh.md) for platform details. The build refreshes the sample files under `config/`. Keep deployed settings separately.

```sh
go version
make
./bin/kibikv-server --version
./bin/kibikv-proxy --version
./bin/kibikv-core --help
```

The eight components, Valkey tools, console assets and notices are under `bin/`. Install etcd 3.7.x separately. With `etcd` on your PATH, the following smoke test starts disposable local processes, exercises synchronous and semi-async migration and stops them.

```sh
python3 scripts/valkey9_local_validation.py --etcd-bin "$(command -v etcd)"
```

For a running cluster, follow the [two-group tutorial](doc/tutorial_en.md#start-the-demo-cluster). It covers the etcd connection file, both servers, Core and Proxy startup, console access, slot assignment and read/write checks. Use isolated management endpoints and configure [authentication](doc/console_roles_zh.md) and [TLS](doc/tls_zh.md) before exposing any service.

## Client compatibility

The default client protocol is RESP2. Check the [command matrix](doc/unsupported_cmds.md) for restrictions on multi-key operations, scripts and administrative commands. [RESP3 negotiation, blocking operations, Pub/Sub and transactions](doc/proxy_stateful_zh.md) require explicit settings and have routing limits. Selected Cluster discovery replies can help compatible clients find proxies. KibiKV does not implement the full Redis Cluster protocol, cluster bus or `MOVED`/`ASK` routing.

## Component names and upgrades

The cluster controller is now `kibikv-core`. The web UI and API gateway run in `kibikv-console`. Use `config/core.toml`, `--core` and `--core-list` for new deployments. Packages include compatibility links for `kibikv-dashboard` and `kibikv-fe`. Upgrade Console and its `assets/` directory together.

For a same-generation upgrade, keep your `product_name`, etcd endpoints, `/codis3/{product}/` metadata, credentials, data files and work directories. Old `codis-*` commands are available as compatibility links. New sample configs specify `kibikv-demo`. Omitting the cluster name in an existing config still selects `codis-demo`.

The Go import path is now `github.com/realli07kkk/kibikv`. See the [upgrade and rollback checklist](doc/kibikv_rename_migration_zh.md) before switching. Legacy ZooKeeper, Consul, filesystem and Jodis deployments need a separate [coordinator migration assessment](doc/etcd_3_7_release_notes_zh.md).

## Documentation and history

The [Chinese user guide](site/README.md) covers setup, client access, [cluster operations](site/content/docs/operations/_index.md) and migration. Run `hugo server` in `site/` for the full guide, local search and agent-readable outputs.

The [engineering knowledge base](doc/README.md) retains the [English tutorial](doc/tutorial_en.md), [FAQ](doc/FAQ_en.md), [architecture](doc/architecture_zh.md), [capability boundaries](doc/capability_boundaries_zh.md) and [Linux validation records](doc/validation/README.md).

Codis introduced the proxy and 1024-slot model. This fork has moved from earlier Redis-based servers to customized Valkey and consolidated coordination on etcd 3.7. Its proxy now includes policy-based routing and diagnostics. The management console brings together cluster operations, monitoring, data transfer, backup and recovery. [Historical credits](AUTHORS.md) and Git history preserve the work of the original authors and later contributors. Historical measurements apply to their recorded builds.

## Contributing

Open an issue in this fork with the version, deployment topology and a minimal reproduction. Remove credentials and customer data. Include focused regression tests and document compatibility effects. For user-visible changes, check both sets of documentation together. Update affected guides, engineering notes and indexes, and keep shared references in one place. Follow the [maintenance rules](doc/README.md#两套文档的维护机制) and run `python3 site/check.py` when the site or its inputs change.

```sh
make gotest
go vet ./...
make -C tools/kibikv-bench test vet
```

## License

KibiKV contributions use the [MIT License](LICENSE). We retain the original notices from [CodisLabs](MIT-LICENSE.txt) and [Wandoujia](wandoujia_license.txt). Bundled components have their own terms. When redistributing a build, include the [third-party notices](THIRD_PARTY_NOTICES.md) and the license files in `licenses/` and `assets/node_modules/`.
