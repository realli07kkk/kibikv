# KibiKV 架构总览

KibiKV 是基于 Valkey 的分布式内存数据平台。客户端连接 KibiKV Proxy，由代理按固定的 1024 个 slot 路由到 KibiKV Server。Core 通过外部 etcd 3.7.x 维护 slot 表、分组、Proxy、Sentinel、ACL 和治理策略，编排 slot 迁移、配置下发和故障切换。有关升级和协议标识的约定见[改名迁移说明](kibikv_rename_migration_zh.md)。

![KibiKV 请求路由和控制面](pictures/architecture.png)

单机入口管理一个集群。共享租约节点支持[在线添加集群](managed_core_zh.md#第五阶段在线添加集群与值班视图)，本地文件提供私有配置，etcd 同版目录与控制计划决定候选资格。[节点目录循环](../cmd/core/catalog.go)按快照和 Watch 独立更新路由。[原生发现](../cmd/core/directory.go)按相同的 etcd 版本核对固定和动态集群，Console 验证范围、版本和正文。选主与[交回](../pkg/models/etcd/handoff.go)、[历史](../pkg/models/etcd/tenures.go)、[入口停服记录](../pkg/models/etcd/proxy_stop.go)均受本集群的条件事务约束。[共享 Core](managed_core_zh.md) 通过节点级监听管理多个独立集群，集群的授权、拓扑和资源独立。持久模式使用独立持久锁，租约模式按集群选主并核对稳定拓扑后接管。Master 可开启[内置故障巡检](managed_core_zh.md#第三阶段数据面高可用)。可另启[共享任务](managed_core_zh.md#第四阶段运维接管)，由当前 Master 领取任务，外部动作与结果确认分开。独立隔离执行端仅在本地演练提供，按集群绑定，不共享主机凭据。

[运行中放置](../cmd/core/placement.go)支持显式启用的单次 Master 迁出。[预留与交回](../pkg/models/etcd/relocation.go)只在同一 etcd 集群内比较其他集群的放置条件。旧锁、快照和请求回执仍由各自集群管理。[多入口在线 slot 迁移](managed_core_zh.md#多入口在线-slot-迁移)由[原管理锁执行者](../cmd/core/slot_transfer.go)协调[全入口排空与发布](../pkg/proxy/slot_transfer.go)，[数据核对](../pkg/failover/slot_image.go)与[归属阶段](../pkg/models/etcd/slot_transfer.go)分开验证。早期[受限迁移执行点](../pkg/proxy/guarded_move.go)把请求绑定到[当前许可](../pkg/models/etcd/migration.go)，[隔离执行端](../pkg/failover/remote.go)独立核对身份。二者仅供隔离接入验证，发行清单没有开放在线迁移和生产自动切换。

## 术语

| 术语 | 含义 | 位置 |
|---|---|---|
| KibiKV Proxy | 面向客户端的 Redis 协议代理：认证、命令解析、slot 路由、pipeline 写回和运行期指标 | `cmd/proxy/main.go`、`pkg/proxy/proxy.go` |
| [OpenTelemetry](opentelemetry_zh.md) | 可选的进程内 SDK，通过 OTLP 导出组件指标、结构化事件和链路。Core 复用拓扑与 INFO 样本并独立观察 Sentinel 事件，Proxy 后台处理请求样本，Reactor 只发布原子统计 | `pkg/telemetry/`、`pkg/proxy/telemetry.go`、`pkg/proxy/telemetry_io.go`、`pkg/topom/telemetry.go`、`pkg/topom/telemetry_ha.go` |
| Topom / KibiKV Core | 集群拓扑管理进程，持有 store、cache、slot action、stats 和 HA 状态，对外暴露管理 HTTP API | `cmd/core/main.go`、`pkg/topom/topom.go` |
| Coordinator / Store | 集群元数据的外部存储抽象：读写、前缀列表、持久锁或按集群授予的租约锁、带 lease 的在线记录；唯一后端是外部部署的 etcd 3.7.x | `pkg/models/client.go`、`pkg/models/store.go`、`pkg/models/etcd` |
| slot / Group | slot 是路由分片单位，固定 1024 个，模型常量与 proxy 内部状态分属两层；Group 是一组后端 Redis Server，第一台按现有代码语义承担 master 位置 | `pkg/models/slots.go`、`pkg/proxy/slots.go`、`pkg/models/group.go` |
| [热键缓存](proxy_hot_key_cache_zh.md) | 单进程短 TTL 的字符串 GET / MGET 缓存。支持静态、临时和自动准入规则，跨 Proxy 的失效广播经 Core 转发 | `pkg/proxy/hot_key_cache.go`、`pkg/proxy/hot_key_cache_broadcast.go` |
| Session auth brute-force guard | 默认关闭的 proxy 客户端认证保护，覆盖单密码和 KibiKV ACL 模式。各 proxy 按来源 IP 记录失败次数和临时锁定截止时间 | `pkg/proxy/auth_bruteforce.go` |
| 统一 ACL | 默认关闭的后端 Valkey 9.2.2 ACL 管理与 proxy 多账号认证：Core 是管理面，coordinator 存 `/codis3/{product}/acl` 目标 revision，topom 先同步后端 server 再下发 proxy snapshot；ACL 用户可绑定固定 db（DB-bound ACL user），认证后 proxy 以 Forced DB 强制该 session 路由到绑定 db，优先级高于客户端 `SELECT` | `pkg/topom/topom_acl.go`、`pkg/models/acl.go` |
| [流量治理](proxy_qps_rate_limit_zh.md) | 单节点 QPS、按来源和键等维度的请求策略、接入保护和命令管控。Core 保存策略版本，Proxy 在本地执行 | `pkg/proxy/qps_limiter.go`、`pkg/proxy/rate_policy.go`、`pkg/topom/topom_policy.go` |
| Cluster 客户端发现 | 默认关闭。NODES、可选的 SLOTS、SHARDS、INFO 复用等价 Proxy 快照，KEYSLOT 使用 CRC16，内部仍按 1024 slot 和 CRC32 路由 | `pkg/proxy/cluster_nodes.go`、`cluster_discovery.go` |
| [Stream](proxy_protocol_extensions_zh.md) | 单流、XGROUP / XINFO 和同一迁移单元 XREAD / XREADGROUP 的受控子集。阻塞读需另行启用 | `pkg/proxy/stream_commands.go` |
| [RDB 归档](backup_zh.md) | 收集已有的分组 RDB，记录 slot 表，按需上传到 S3 兼容存储并读回校验 | `pkg/topom/backups.go`、`pkg/backup/manager.go`、`pkg/backup/s3.go` |
| RDB Analysis / Remote RDB fetch | Core 进程内的离线 RDB 文件分析，输出 DB/type/prefix 聚合、big keys、hot keys 与 flamegraph；输入来自上传、受控 workspace 路径，或 Core 从当前集群内 kibikv-server 的 RDB HTTP export 受控拉取。不在 proxy 请求路径中执行 | `pkg/topom/topom_rdb_analysis.go`、`pkg/topom/topom_rdb_analysis_remote_fetch.go` |
| RDB HTTP export | kibikv-server（Valkey 9.2.2）上默认关闭的本机 RDB 导出入口：复用监听端口，只接受 `GET /codis/rdb/latest` 与 `X-Codis-RDB-Auth` header，只导出 `VALKEY081` 文件头的最新 RDB，不调用 `SAVE`/`BGSAVE` | `extern/valkey-9.2.1/src/codis_rdb_export.c` |
| PITR / 数据闪回 | 默认关闭的 Core 进程内单 kibikv-server（Valkey 9.2.2）AOF 时间点截断恢复编排，复用原生 `aof-timestamp-enabled` 与 `valkey-check-aof --truncate-to-timestamp`，不修改 Valkey C 源码 | `pkg/topom/topom_pitr.go`、`pkg/topom/topom_pitr_run.go` |
| 数据集成 / 数据迁移 | Core 的数据迁移控制台：每个任务由 Core 拉起一个 `kibikv-shake` 子进程执行内嵌 RedisShake v4.8.0 内核，支持 standalone / Redis Cluster / KibiKV 静态拓扑之间的 `sync` / `scan` / `rdb` 迁移；任务文件在本机，接管后核对所需的记录写入 etcd | `pkg/topom/topom_data_migration.go`、`pkg/migration`、`pkg/shake`、`cmd/shake` |

## 系统定位

- 业务请求由 Proxy 转发到 Valkey。代理只在本地保存路由副本、会话、缓存和限流状态。控制面元数据在 etcd 中，历史监控、告警、审计、任务和备份可在各自配置的目录落盘。
- Core（Topom）持有拓扑锁，负责常规拓扑变更、迁移动作、ACL 和 QPS limit 目标配置。同一套 Core 可以管理多个集群。多节点模式按集群选主，每个集群同一时刻最多有一个 Master。Admin 的锁恢复和元数据导入是直接访问 coordinator 的运维入口，见 [使用教程](tutorial_zh.md)。
- 代理可以输出部分 Cluster 发现信息。真实分片使用 CRC32 和 1024 个 slot，不实现集群总线、gossip 或 `MOVED` / `ASK` 路由。KibiKV Server 使用 `codis-enabled yes`，要求 `cluster-enabled no`。

## 组件与交互

```mermaid
flowchart LR
  Client[Redis 客户端] --> Proxy[KibiKV Proxy]
  Proxy --> Server[KibiKV Server / Valkey 9.2]
  Core[KibiKV Core / Topom] -->|管理 API HTTP 或双向 TLS| Proxy
  Core -->|迁移 / ACL / 复制| Server
  Core <--> Store[Coordinator: etcd 3.7.x]
  Console[KibiKV Console] --> Core
  Console -.->|动态发现| Store
  Admin[KibiKV Admin] --> Core
  Admin -.->|元数据 / 锁 / 在线记录| Store
  HA[KibiKV HA] --> Core
  Proxy -.->|在线注册 / 在线列表| Store
  Core -->|启动任务| Shake[KibiKV Shake]
  Shake -->|直连| Server
```

边界说明：etcd 只保存控制面（拓扑、目标配置、拓扑锁和 proxy 在线记录），业务键始终由 kibikv-server 保存；proxy 转发业务请求时只读本地路由，不访问 etcd。

| 组件 | 进程入口 | 主要职责与共享状态 |
|---|---|---|
| kibikv-proxy | `cmd/proxy/main.go` | Redis 协议代理、slot 路由、本地命令、限流/缓存/ACL 运行态；开启 `etcd_register_online` 后向 etcd 注册在线记录，`CLUSTER NODES` 的 `all` 模式读在线列表；被 Core 通过 admin API 下发 |
| kibikv-core | `cmd/core/main.go` | 拓扑管理、slot action、配置管理面、RDB Analysis、PITR 与数据迁移任务管理。读写 etcd 并持有持久拓扑锁 |
| kibikv-server | `extern/valkey-9.2.1` | 后端存储（Valkey 9.2.2）；透明分片模式下按 1024 slot 组织 keyspace 并支持迁移命令，不依赖 coordinator。 |
| kibikv-shake | `cmd/shake/main.go` | 单个 RedisShake 迁移任务的执行进程，直连源端与目标端 |
| kibikv-console / kibikv-admin / kibikv-ha | `cmd/console/main.go`、`cmd/admin/main.go`、`cmd/ha/main.go` | 控制台与网关、元数据和锁管理、故障复查与受保护的副本提升 |
| kibikv-bench | `tools/kibikv-bench/cmd/kibikv-bench` | 独立的压测客户端，记录负载、覆盖率与采样证据 |
| coordinator / 在线注册 | `pkg/models/etcd`、`pkg/models/store.go`、`pkg/proxy/etcdonline`、`pkg/proxy/online.go` | 保存 `/codis3/{product}` 元数据、持久或租约拓扑锁与 `/codis3/{product}/online-proxies/{token}` 带 lease 的在线记录 |

### KibiKV Proxy

- 启动与会话：`Proxy.New` 创建 router、启动 admin/proxy 服务与 metrics reporter，`Proxy.setup` 填入两个 listener 的 model；`serveProxy` accept 后为每个连接创建 `Session`，reader 解码 Redis multi bulk 生成 `Request` 交给 router，writer 等待后端响应后按原序写回。活动 session 注册进进程内 `clientSessionRegistry`，只服务 `CLIENT LIST` 与 `SessionsAlive()`，不进 coordinator、不跨 proxy 同步。
- 命令分流：`Session.handleRequest` 先处理 `QUIT`、`AUTH` 与鉴权状态，再执行可选 QPS 检查，然后处理 `SELECT`、`CLIENT LIST`、`ACL WHOAMI`、启用后的 `CLUSTER NODES` 等本地命令，`GET`/`MGET`/`MSET`/`DEL`/`UNLINK`/`EXISTS`/`SLOTSINFO`/`SLOTSSCAN`/`SLOTSMAPPING` 走特殊处理，其余命令走 `Router.dispatch`。
- [主库顺序与预算](runtime_and_recovery_zh.md)由 Router 及会话持有。共享主库按会话选择写队列，副本候选仍按请求选择。按实际输入和待写回复计费，ACL 连接按 DB、并行序号和协议按需创建。物理分片见 [pkg/sharding](../pkg/sharding/)，与客户端发现使用的 CRC16 分开。
- Legacy 对读缓冲内已经到齐的小型流水线按实际连接交接。明文 TCP 的空闲后端写协程可交出写权，允许会话直接尝试一次非阻塞写。前端写协程休眠时可等到首条共享回复就绪再唤醒。各条命令分别准入、计费和按序回复。关闭多键合并后仍逐键执行。[共享连接与背压](runtime_and_recovery_zh.md#共享连接与背压)说明选址回退和响应窗口。
- [独享连接](proxy_stateful_zh.md)由 `pkg/proxy/dedicated.go` 在单进程内按会话、用户和后端地址跟踪。[完成通知](../pkg/proxy/session_flow.go)保证前序交接。写确认和客户端跟踪只在原连接上连续收发，跨主库先按输入顺序发出，逐连接配对。限时跨 slot 查询使用独立的有界解码链路。撤销后不复用带状态的套接字。
- 转发与迁移：`Router.dispatchByHashKey` 用 hash key 计算 slot 并调用 `Slot.forward`；迁移中的 slot 由 `forwardSync`/`forwardSemiAsync` 包装，`SLOTSMGRT-EXEC-WRAPPER` 由 `forwardHelper.slotsmgrtExecWrapper` 解析。
- 路由后的[请求成本](proxy_qps_rate_limit_zh.md#后端工作量与入口计费)由 `pkg/proxy/request_cost.go` 记录。后端交接与回复归还独立于前端 QPS 和字节计费。
- 默认关闭的本地能力：Hot key cache、QPS limit、brute-force guard、`CLUSTER NODES` 兼容、ACL 多账号，均只影响单个 proxy 进程；观测面是 `/api/proxy/...` 的 stats/model/slots API 与 JSON、InfluxDB、StatsD 上报。

[计划退出和停服确认](runtime_and_recovery_zh.md#计划退出与停服确认)沿用集群维护、滚动排空和原号回执。[节点关闭](../cmd/core/shutdown.go)禁止目录恢复就绪，[入口关闭](../pkg/proxy/shutdown.go)在等待路由锁前中断后端 I/O。

### KibiKV Core / Topom

- 租约模式由 [clusterElection](../cmd/core/election.go) 监督，[LeaseView](../pkg/topom/lease_view.go) 复用只读拓扑，[校验选主版本的事务](../pkg/models/etcd/term_store.go)保护有限元数据写。[原生多地址客户端](../pkg/coreclient/transport.go)只负责管理接入。下述完整后台流程适用于持久模式。

- `topom.New` 载入 store 与 cache，`Topom.Start` 启动周期任务：刷新 Redis/proxy stats、处理 slot action、观察 sentinel；启动时通过 `Store.AcquireLock` 用事务（锁键与恢复标记均不存在）抢占不带 lease 的 `/codis3/{product}/topom` 持久锁，同一集群同时只能有一个 active Core；锁值含每进程随机的 `owner_id`，正常停止按本次 `create_revision` 释放，异常退出留下的锁由运维用 Admin 查/解锁流程处理。
- [slot 表回读](../pkg/models/store.go)区分全量前缀快照、单个 slot 和少量 slot 的精确回读。[路由生成](../pkg/topom/context.go)在单次下发内复用稳定组的副本排序，不跨 Proxy 共享优先级。[按块持有的 slot 表](../pkg/topom/context_test.go)允许独立修改每个 slot，跨块遇到同组时仍沿用本次已算出的顺序。
- 下发：`ReinitProxy` 向 proxy 填充 slot、启动 proxy 并设置 sentinel；局部 slot 变更由 `resyncSlotMappings` 并发调用所有 proxy 的 `FillSlots`。
- [健康采样](../pkg/topom/topom_stats.go)按单节点采集发起时间记录 `sampled_at` 和 `unixtime`。旧批次只合并仍在原拓扑身份下的样本，不覆盖新状态或移除新成员的结果。针对异常节点再次探测每个节点用独立连接，握手和 `INFO` 共用 200 ms 预算，网络超时和外层计时器到期均记为超时。只有本次再次探测的结果标记 `probe`，共享快照可保留更新的周期采样。补齐缺失的 `maxmemory` 不刷新角色和采样时间。见[乱序发布与取消测试](../pkg/topom/topom_stats_probe_test.go)。
- 迁移：`SlotCreateAction*` 在 slot mapping 上写 action，`ProcessSlotAction` 与 `newSlotActionExecutor` 把状态从 pending 推进到 preparing/prepared/migrating/finished，实际搬迁调用 Redis 侧 `SLOTSMGRT*`。
- `newApiServer` 注册拓扑、ACL、QPS limit、热 key 缓存失效、RDB Analysis、PITR 和数据迁移路由。stats 和 slots 分别有带 `xauth` 的 API 和直接读取路由，具体路由见 [topom_api.go](../pkg/topom/topom_api.go)。RDB Analysis 和 PITR job 保存在进程内。数据迁移尽力将脱敏快照写入本地 `jobs.json`，重启时把已落盘的尚未结束的任务标记为 `failed`。
- 数据迁移控制台：`DataMigrationManager` 为每个任务在 `data_migration_workspace/products/p-<hex>/jobs/<id>/` 写 `spec.json`，拉起 `kibikv-shake --spec <job>/spec.json` 子进程（工作目录为任务目录），轮询 spec 指定的 loopback `status_port` 上的 RedisShake 原生状态 JSON（直接 `GET /`），读取 `shake.log`/`console.log`，用 SIGTERM → 15s → SIGKILL 停止；Core 关闭时对尚未结束的任务并行停止，所有 worker 共用一个 5s 宽限（超时 SIGKILL 后再最多等 5s），关闭耗时与任务数无关。worker 每 5 秒检查 `parent_pid`，父进程消失后自行停止，避免孤儿进程。`/api/topom/data-migration/*` 提供 create/list/get/stop/remove/log 与 KibiKV 拓扑预览。

### KibiKV Server（内嵌 Valkey 9.2.2）

- 历史背景：早期版本基于 Redis 3.2 内核，该支持已移除；当前引擎为 Valkey 9.2.2（`server_name=valkey`、`valkey_version=9.2.2`，`redis_version` 恒为兼容标识 7.2.4，RDB 版本 81 / 魔数 `VALKEY`）。
- 源码位于 `extern/valkey-9.2.1`。`codis-enabled` 与 `cluster-enabled` 互斥；透明分片模式保留 standalone 多 DB 行为，DB keyspace 用 10-bit `kvstore` 分区（`getKVStoreIndexForKey()`，`src/db.c`），slot keyspace 的唯一权威来源是 `kvstore`，不维护 `hash_slots[1024]` 平行索引。slot 命令为 `SLOTSHASHKEY`、`SLOTSINFO`、`SLOTSSCAN`、`SLOTSDEL`、`SLOTSCHECK`：`SLOTSDEL` 先收集 key 快照再走 Valkey 正常删除路径，`SLOTSCHECK` 校验 key 所在 dict index 与 KibiKV hash slot 一致（同时校验 tag 索引）。
- 同步迁移：源端 `SLOTSMGRTSLOT`/`SLOTSMGRTONE`/`SLOTSMGRTTAGSLOT`/`SLOTSMGRTTAGONE` 复用 `src/slots.c` 内按 `host:port` 缓存的出站连接（`connection` API），AUTH→SELECT→payload 分步确认，用 `createDumpPayload` 生成 RDB fragment 并发送 `SLOTSRESTORE`；仅在收到 `+OK` 后删除本地 key，并把删除传播为确定性 `DEL`。
- 异步迁移：`src/slots_async.c` 承载 `SLOTSMGRT*-ASYNC`、`SLOTSRESTORE-ASYNC*` ACK 子协议（出站 client 专用读处理器只接受 ACK 帧）、per-DB cached migration client、`FENCE`/`CANCEL`/`STATUS` 与 `EXEC-WRAPPER` 的 key-aware 写保护；`serverDb.codis_tagged_keys` 是 `OrderedIndex`，只记录带 `{...}` hash tag 的 key，score 用完整 CRC32，供 tag-aware 迁移扩展同 tag key，并在 `SWAPDB` / 全量同步 tempDb 交换时随 keyspace 一起交换。
- 本机 RDB export：复用普通客户端端口，`networking.c` 在 parser 前识别精确 HTTP 请求，IO 线程只做形态识别并用读结果交接位转回主线程；auth、9 字节 `VALKEY081` 文件头校验与 streaming 都在主线程完成，`codis-rdb-export-rate-limit` 为 server 级 body bytes/sec 预算。

### 运维入口：kibikv-console / kibikv-admin / kibikv-ha

- [部署前离线检查](build_and_release_zh.md#部署前离线检查)只读取本机的组件和身份配置。Admin 在初始化遥测、管理客户端和协调器之前完成该分支，与在线的 `--etcd-preflight` 分开。
- `kibikv-console` 的 `StaticLoader` 读取 Core 列表文件，`DynamicLoader` 通过 coordinator 发现 Core。`ReverseProxy` 按集群转发管理请求，包括 ACL、QPS Limit、RDB Analysis、PITR 和数据迁移。
- `kibikv-admin` 的常规管理命令通过 proxy 或 Core API 执行。直接访问元数据的 `--core-list`、`--config-dump`、`--config-restore`（带 `--confirm`）、`--show-lock`、`--remove-lock`（带 `--expected-revision` 与 `--confirm`）要求至少给出一个共享参数（`--etcd`/`--etcd-config`）；`--config-convert` 是纯文件转换。
- `kibikv-ha` 周期读取 Core 的 `Health`，仅在针对异常节点再次探测确认故障后请求升主。Core 在持有组写入权限时复核候选实例、复制历史和原主库状态。[已确认停服的 Proxy](runtime_and_recovery_zh.md#ha-提升与入口停服)可以延后补发路由。无法核实的入口仍须应答。HA 不会自动删除 Proxy、删除副本或直接连接后端关机。
- Core 与 Proxy 的 Sentinel 监控在多数成员响应后，逐组比较本轮最高 `config-epoch`。同一配置版本地址冲突或低于本次监控已见配置版本的组不发布，其他组独立处理。此处多数指响应数，不要求多数成员同时报告最新配置版本。监控会话重建后重新采集。Core 把已接受配置版本保存在组记录中，Proxy 在任一 slot 仍引用该组时保留进程内的最低配置版本。普通重同步即使序号更高，也不能覆盖冲突的新主库。对同一选举的地址分歧，Proxy 只在本轮确认两端属于同一进程后才校正地址。持锁应用前复核监控实例，防止旧订阅的迟到结果撤销新路由。见[路由顺序和接管](runtime_and_recovery_zh.md)、[Sentinel.MastersWithEpoch](../pkg/utils/redis/sentinel.go) 与[切换指南](../site/content/docs/operations/ha.md)。
- 同步任务在发送复制指令前核对动作身份和复制方向，slot 迁移从准入到末批完成期间预留源组与目标组。主库切换状态持久化，Core 每 5 秒按原候选重试。Proxy 等待锁定 slot 超过 3 秒返回 `TRYAGAIN`，不会自行解锁。主库切换、PITR、未补发的 slot 和待重新接入的 Proxy 都会阻止 Shake 使用不稳定的自动拓扑。
- [SetMaster](../pkg/utils/redis/client.go) 先确认 `MULTI`，再将复制身份、`SLAVEOF`、配置落盘和清理普通连接一起入队。每条都确认 `QUEUED` 后才发送 `EXEC`，逐项检查结果，异常时丢弃连接。执行期出错可能已有部分变更生效。升主和同步动作仍要回读真实角色或上游。
- [复制调度器](../pkg/topom/topom_action.go) 按原序选择当前可执行组的 `pending` 动作。执行及补记最终状态时复核组内准备序号、目标成员、位置、主库地址和主库证据。同组其他节点排队、重发相同路由或调整副本读策略不使动作失效。目标节点以地址和复制动作内容识别，副本读开关与机房标签不参与比较。准备或结束时遇到存储异常，只回读并按原动作身份补记结果。Core 接管后、启动后台调度前，将接管前的 `syncing` 记为 `synced_failed`，保留复制身份信息，避免重复发送变更。保存失败时放弃本次接管，回归见 [sync_recovery_test.go](../pkg/topom/sync_recovery_test.go)。
- Console 通过 etcd 发现集群时，一轮读取共享 5 秒预算。批读遇到超时或权限错误时保留上次快照并退避，最长 30 秒。其他批读错误只对至多 4 个集群逐个补查，部分失败保留原地址，不推进游标。

### 构建与发布层

- `go.mod` 声明 `go 1.26.1` 和 `toolchain go1.27.5`。Go 组件的构建与测试都使用 Go modules，`cgo_jemalloc` 启用 `internal/jemalloc` 中的 CGO 绑定，直接编译仓库内的 jemalloc 5.2.1 C 源文件。
- `make` 构建上述八个组件和五个 `valkey-*` 工具，打包 Console 资源、兼容链接和许可文件，刷新 `config/` 中四份默认配置。`kibikv-server` 从 `extern/valkey-9.2.1` 中的 Valkey 9.2.2 源码编译。独立压测工具有自己的 Go Module。详见[构建与发布](build_and_release_zh.md)。
- 显式平台矩阵：`make build-platforms` / `make release-platforms`，默认 `TARGET_PLATFORMS` 为 `darwin/arm64 linux/amd64 linux/arm64`，产物落在 `bin/<os>-<arch>/`；`build-platform-artifact` 先做 target allowlist、unsafe label 校验与 C/cgo cross toolchain guard，非 host full build 缺少 `ALLOW_CROSS_FULL_BUILD=1` 与对应 `PLATFORM_CC_<os>_<arch>` 时 fail-fast。`build-no-redis-platform` 只产出 `bin/<os>-<arch>-no-redis/` 下的 Go 入口、Console assets 和配置副本，不构建 KibiKV Server 与 Valkey 工具，可设置 `CGO_ENABLED=0` 构建纯 Go 组件。
- 版本元数据由 `pkg/utils/version.go` 提供 clean checkout 兜底，`version` 脚本生成 `bin/version` 与 `bin/version.ldflags`，Makefile 通过 `-ldflags -X` 注入；本地示例入口为 `example/server.py`。

## 数据与状态

### coordinator 命名空间与后端

| 路径 | 模型 | 写入方 / 语义 |
|---|---|---|
| `/codis3/{product}/topom` | `models.Topom` | Core 启动时用事务抢占的持久拓扑锁；不附 lease，值含 `owner_id`，按 `create_revision` 释放 |
| `/codis3/{product}/restore` | 输入摘要和成功条数 | Admin 首批检查空前缀，后续按标记版本续做，最后一批原子删除标记 |
| `/codis3/{product}/pending-slots` | slot 编号数组 | 直接分配或下线前保存，按权威映射补发到全部 Proxy 后删除 |
| `/codis3/{product}/create-some` | 源组、目标组、数量及原始 slot 编号 | 固定按数量建迁移任务的失败重试范围 |
| `/codis3/{product}/slots/slot-XXXX` | `models.SlotMapping` | Core；`Action` 记录迁移状态与 target group |
| `/codis3/{product}/group/group-XXXX` | `models.Group` / `GroupServer` | Core；master 为 group 内第一台 |
| `/codis3/{product}/route-journal`、`/codis3/{product}/operations` | [逐个 Proxy 的确认结果](../pkg/route/journal.go)和[最小操作记录](../pkg/ops/evidence.go) | 写入时校验 Core 锁版本和记录版本，接管时按[核对流程](runtime_and_recovery_zh.md)读取 |
| `/codis3/{product}/proxy/proxy-{token}`、`/codis3/{product}/sentinel` | `models.Proxy` / `models.Sentinel` | Core 注册、状态维护与 sentinel 配置同步 |
| `/codis3/{product}/acl` | `models.ACL` | Core 提交的 ACL 目标 revision，只存 password hash |
| `/codis3/{product}/proxy_qps_limit` | `models.ProxyQPSLimit` | Core 提交的 QPS limit 目标 revision |
| `/codis3/{product}/online-proxies/{token}` | `models.OnlineRecord` | 开启 `etcd_register_online` 的 proxy 自身创建并续约的在线记录（`token`、`addr`），绑定独立 lease，TTL 固定 30s |

- 新线只有 `pkg/models/etcd` 一个后端，由各组件入口按 D2（组件内构造）创建客户端并注入，`pkg/models` 与 `pkg/topom` 不导入该包；旧的 `models.NewClient` 工厂与 `pkg/models/{fs,zk,consul}` 已删除，`models.Client` 收窄为 `Create/Update/Delete/Read/List/Close`，`Store` 在其上加集群命名空间与缓存失效，路径 helper 集中在 `pkg/models/store.go`（`LockPath`、`SlotPath`、`GroupPath`、`ProxyPath`、`SentinelPath`、`ACLPath`、`ProxyQPSLimitPath`、`OnlineProxyPath`）。
- 锁与在线记录是追加在 `Store` 与 `etcd` 客户端上的可选接口：`Store.AcquireLock`/`ReleaseLock`/`ShowLock`/`RemoveLock` 用版本为 0 的比较事务抢锁、按 `create_revision` 释放或删除，应答未知时线性一致回读；`pkg/proxy/etcdonline` 用 concurrency lease 原语（`GrantLease`/`KeepAlive`/`RevokeLease`/`PutWithLeaseIfAbsent`）维护在线记录，`pkg/proxy/online.go` 只暴露 `OnlineRegistry`/`OnlineLister` 接口，`pkg/proxy` 不导入 etcd 包。
- [ACL 模型](../pkg/models/acl.go)保存修订、启用状态、角色、用户、权限规则、DB 绑定、密码摘要和更新时间，不保存客户端明文密码。QPS 只持久化目标值及其版本和更新时间，令牌在各 Proxy 内存中计量。

### Core / Topom 进程内状态

`Topom` 分 model、store、cache、action、stats、ha、aclSync、rdbAnalysis、dataMigration 几块：cache 保存 slots/group/proxy/sentinel/ACL/QPS limit 快照；action 保存迁移执行状态；stats 保存 Redis 与 proxy 统计；ha 保存 sentinel 观察到的 masters；aclSync 保存最近一次 ACL 下发的分阶段结果、各 Proxy 进程的发布确认与待核对账号。新增账号的补偿范围另存于 coordinator 的 `pending-acl-users`；rdbAnalysis 保存 job registry、analysis 并发限制、remote fetch 计数、上传 workspace、临时文件路径和结果快照；dataMigration 保存数据迁移 job registry、并发上限、worker 进程句柄与状态轮询结果，任务目录与脱敏快照由 `data_migration_workspace` 承载。

### proxy 进程内状态

- `Proxy` 持有身份认证 token、`models.Proxy`、两个 listener、router、HA sentinel monitor、可选的在线注册器（`etcd_register_online` 且 token 已知后才构造）、默认关闭的 brute-force guard 和活动 session registry；`Router` 持有 1024 个 `Slot`、主库和副本后端连接池、online/closed 状态、`ACLSnapshot`、按 ACL revision 绑定的 user-bound backend pools、默认关闭的 `HotKeyCache`、broadcast reporter 与 cluster nodes provider（`self` 模式保存本 proxy 快照，`all` 模式周期读取 `/codis3/{product}/online-proxies` 前缀并过滤坏 JSON、空地址、非 online、重复 token/addr 后生成 `0-16383` 伪节点，命令路径只读内存快照）。
- ACL snapshot 采用 copy-on-write：新 revision 安装时关闭旧 user pools，把旧 revision 的已认证 session 标记 stale，下一条非 `AUTH` 命令返回重新认证要求；session identity 保存 username、credential hash、短期 password、revision 和可选 ForcedDB，只用于 backend reconnect。
- `HotKeyCache` 以 `database + raw Redis key bytes` 为条目 key，保存 copied bulk bytes、slot id、expire time、LRU 元素与统计；读 miss 回填前校验 slot version 与 cache 全局失效 version，防止旧响应被重新写回。broadcast reporter 只保存 source proxy token、Core admin addr、xauth、HTTP timeout 与有界事件队列，队列内只有 DB+raw key bytes。
- `QPSLimiter` 保存 applied revision、limit、tokens、last_refill、accepted、rejected，调低 limit 时 clamp 当前 burst；brute-force guard 以规范化客户端 IP 为 key 保存 `failures`、`lastFailureAt`、`lockedUntil` 和聚合统计，状态表有固定 tracked IP 上限。
- 后端连接按配置发送 `AUTH [username] password` 和 `SELECT`，两步均需明确的 `+OK`。绑定用户的连接使用会话 ACL 身份。共享连接收到 `MASTERDOWN` 或 `LOADING` 时作废先前的恢复探测。每条连接只保留一次有效探测，收到 `INFO` 后再进入回调队列。恢复要求 `loading=0`，副本或省略角色的精简回复还需 `master_link_status=up`。主库可省略链路字段。见 [backend_readiness_test.go](../pkg/proxy/backend_readiness_test.go)。
- 共享后端连接在读取回复失败后唤醒本轮写协程，结束该轮并重新建连，未确认的请求不重放。正常切换 slot 仍等旧请求退出。Proxy 关停时先取消共享连接的拨号、握手及在途读写，再获取拓扑锁，避免关闭超时设置后停机与锁定 slot 互等。回归见 [backend_recovery_test.go](../pkg/proxy/backend_recovery_test.go)。
- 实验性 Reactor 继承 Router 的取消信号。拨号阶段可中断握手，成功移交后由事件循环注销并关闭连接。关停时先封闭消息队列再处理余项，迟到的连接直接关闭。相同地址与 DB 再次加入时，旧拨号结果不会替换新连接。回归见 [reactor_recovery_test.go](../pkg/proxy/reactor_recovery_test.go)。
- `mirrorSink`（默认关闭，`mirror_enabled`）为每个 DB 持有一条独立的流水线镜像连接（RESP2，认证后用 `CLIENT INFO` 核实实际 DB），每 DB 一个有界队列加进程级全局字节预算；`Submit` 不等待镜像网络 I/O 或队列空间，pump/reader 双向取消，`Proxy.Close()` 有界退出。镜像只挂在"真正转发到后端"的路径上（`Request.mirrorRouted`），`mirror_trigger = "success"` 时再等主响应非 error 并完成合并时投递，位于客户端 socket 写出前。

### 状态归属与收敛

[Store](../pkg/models/store.go) 在单键读取、全量加载和局部刷新时核对 slot ID、分组 ID、Proxy token 和记录路径，并检查 slot 迁移状态、升主状态、主库证据、候选成员及组内各成员的地址。缺失 slot 仍表示未分配。身份错位、空字节或顶层 `null` 会导致读取失败，锁、ACL、Sentinel 和 QPS 配置也拒绝空记录。Core 重载失败时保留上一份已发布快照。覆盖见 [store_integrity_test.go](../pkg/models/store_integrity_test.go) 和 [coordinator_recovery_test.go](../pkg/topom/coordinator_recovery_test.go)。

| 状态 | 归属 | 传播 / 收敛方式 |
|---|---|---|
| slot 映射、group、proxy、sentinel | coordinator | Core 写，proxy 通过 admin API 接收下发 |
| ACL revision | coordinator | Core 先应用后端 Redis ACL，再保存目标 revision 并下发 online proxy |
| QPS limit 目标值 | coordinator | Core 保存目标值后下发 online proxy |
| 业务数据 | KibiKV Server | 持久化和复制由 Valkey 承担，业务键不进入 etcd |
| 版本化治理策略 | etcd | Core 发布和补发。单个 Proxy 执行已生效规则并独立计量 |
| 监控历史、备份集和任务定义与历史 | Core 侧按集群隔离的本地文件 | 换机需另行转移。S3 归档仅含已上传的备份文件及清单。发布和滚动升级还会登记操作记录 |
| hot key cache 条目 | 单个 proxy | TTL 收敛，或经 Core 广播删除 |
| QPS token bucket、accepted/rejected、brute-force 计数 | 单个 proxy | 仅通过 proxy stats 上报 revision/limit；重启清空计数与锁定 |
| RDB analysis job、PITR job 与 per-server lock | Core | 任务详情与进程内锁在重启时丢失。只读预检通过后，组上的 `pitr_job_id` 写入 coordinator，需使用原 ID 显式 Remove |
| 迁移任务详情 | Core 内存及本机 `products/p-<hex>/` | `jobs/<id>/` 保存含凭据的 `spec.json`（0600）和日志。重启从脱敏的 `jobs.json` 恢复已保存的历史，尚未结束的任务标为 `failed` |
| 发布、滚动升级、迁移和 PITR 的[操作记录](runtime_and_recovery_zh.md#运维记录) | etcd 的 `/codis3/{product}/operations` | 保存目标摘要、锁版本、阶段及有限回执。切换 Core 后先隔离旧进程，再核对实际结果。记录不含任务正文，不提供跨进程续跑 |

## 代码地图

[包依赖检查](../scripts/validation/imports/main.go)按 Go 完整包路径检查 `pkg/models` 与 `pkg/proxy`。模型层不经辅助库反向引入 Proxy 主包，二者均不依赖具体 etcd 客户端、注册驱动、Topom、管理命令或部署工具。业务接入点依赖 `models.Client`、`OnlineRegistry`，由 [Proxy 命令入口](../cmd/proxy/main.go) 装配。测试图独立解析，在线集成测试的两条驱动接线不能转入生产。修改驱动或入口前后运行 [构建检查](build_and_release_zh.md#常用命令)。

### cmd/

| 路径 | 符号 / 关键内容 |
|---|---|
| `cmd/admin/deployment.go` | `runDeploymentPreflight` 按组件加载本机配置，分级检查身份、管理网、文件、资源上限和备份策略 |
| `cmd/proxy/main.go`、`cmd/core/main.go` | `main`：proxy 解析参数与配置并按 `--core`、`--etcd`、`--fillslots` 三种自动上线方式之一启动（全部省略则等待手动接入）；Core 创建 etcd client、`topom.New` 并在启动时抢占持久拓扑锁（冲突退避、拒绝退出、未知回读） |
| `cmd/admin/main.go`、`cmd/admin/proxy.go`、`cmd/admin/core.go`、`cmd/admin/pitr.go`、`cmd/admin/rdb_analysis_remote_fetch.go` | CLI 参数分发、proxy/core 操作、ACL view 读取与提交（dry-run redaction）、`--pitr-*`、`--rdb-analysis-remote-fetch`、`--show-lock`/`--remove-lock --expected-revision` |
| `cmd/console/main.go`、`cmd/console/assets/{index.html,acl.js,qps-limit.js,rdb-analysis.js,pitr.js,data-migration.js}`、`cmd/ha/main.go`、`cmd/internal/coordinator/args.go` | `StaticLoader`/`DynamicLoader`/`ReverseProxy` 与 Console 各配置区域（动态来源首刷 3×2s、拒绝即退出）；`main`、`HealthyChecker.Maintains` 巡检；`Args`/`Flags`（`--etcd`/`--etcd-config`、旧参数按名称拒绝并提示旧线 SHA、地址优先级解析）与 `DeprecatedCoordinatorSHA` |
| `cmd/shake/main.go`、`cmd/shake/args.go` | `kibikv-shake` 二进制：`--spec=FILE`、`--version`；首次中断时 sync 检查源分片位置并等待目标确认，一次性任务中断返回非零，第二次 SIGINT 强制退出 |

### pkg/proxy

| 路径 | 符号 / 关键内容 |
|---|---|
| `pkg/proxy/proxy.go`、`pkg/proxy/proxy_api.go` | `Proxy`、`New`、`setup`、`Start`、`serveProxy`、`serveAdmin`、`Stats`、`Overview`；`newApiServer`、`ApiClient`、`SetACL`、`SetQPSLimit`、`HotKeyCacheInvalidate`、`FillSlots` |
| `pkg/proxy/session.go`、`pkg/proxy/slots.go` | `Session`、`serve`、`handleRequest`、`handleRequestSlotsInfo`/`SlotsScan`/`SlotsMapping`。slot 引用和转发见 `Slot`、`blockAndWait`、`unblock`、`forward` |
| `pkg/proxy/multikey.go`、`pkg/proxy/hot_key_cache.go` | `Router.resolveMultiKey`、`dispatchMGet`、`dispatchMSet`、`dispatchCount` 和 `multiKeyPlan.fetch` 统一分组、拆分回退及缓存未命中回填。见[双引擎回归](runtime_and_recovery_zh.md#协议和回归) |
| `pkg/proxy/buffered_commands.go`、`shared_pipeline.go`、`shared_split.go`、`backend_output.go`、`backend_replies.go`、`request.go`、`split_pipeline.go` | `canBufferCommand`、`sendShared`、`tryPackedSplit`、`readSplit`、`tryIdleWrite`、`backendReplies`、`RequestChan.publish`、`sendDedicated` |
| `pkg/proxy/session_auth.go`、`acl.go`、`acl_backend.go` | `Session.handleAuth`、`handleLegacyAuth`、`handleACLAuth`、`ACLSnapshot`、user-bound backend pool、`ACL DRYRUN` |
| `pkg/internal/masterprobe/probe.go`、`pkg/proxy/master_route.go`、`pkg/proxy/master_alias.go`、`pkg/topom/master_election.go`、`pkg/utils/redis/sentinel_watch.go` | 两端共用订阅和有界地址核对，独立复核选举与路由快照。见[主库与 slot](runtime_and_recovery_zh.md#主库与-slot) |
| `pkg/proxy/router.go`、`pkg/proxy/forward.go`、`pkg/proxy/backend.go` | `Router`、`dispatch`、`dispatchByHashKey`、`dispatchSlot`、`FillSlot`、`fillSlot`、`SetACL`；`forwardSync`、`forwardSemiAsync`、`forwardHelper.slotsmgrt`/`slotsmgrtExecWrapper`；`BackendConn`、`NewBackendConnWithAuth`、`KeepAlive` |
| `pkg/proxy/client_list.go`、`pkg/proxy/stats.go` | `clientSessionRegistry`、`handleRequestClientList`、`formatClientList`；`opStats`、`OpStats`、`OpTotal`、`OpRedisErrors`、`OpQPS` |
| `pkg/proxy/cluster_nodes.go`、`stream_commands.go`、`key_routes.go`、`command_policy.go`、`mapper.go` | `clusterNodesProvider`、`loadOnlineNodes`（读 `/codis3/{product}/online-proxies`）、`normalizeClusterNodes`；`streamCommandSpecs`、`registerStreamCommandOps`、`resolveStreamRoute`、`Router.handleRequestStream`；`OpFlag`、`OpInfo` 与命令 allow-list |
| `pkg/proxy/qps_limiter.go`、`hot_key_cache.go`、`hot_key_cache_broadcast.go`、`auth_bruteforce.go`、`online.go`、`etcdonline`、`metrics.go`、`redis/redistest` | `QPSLimiter`、`QPSLimitConfig`、`QPSLimitStats`；`HotKeyCache`、`hotKeyCacheInvalidationPlan`；`hotKeyCacheBroadcastReporter`、`HotKeyCacheBroadcastRequest`；`AuthBruteforceGuard`、`AuthBruteforceStats`；`OnlineRegistry`/`OnlineLister` 接口与 `SetModel` 接线；`etcdonline.New`、`Options`（固定 30s TTL、版本为 0 的条件写、KeepAlive channel 关闭后重确认所有权、按前缀一致读）；`startMetricsReporter`、`startMetricsJson`/`Influxdb`/`Statsd`；fake Redis server helper |
| `pkg/proxy/mirror.go` | `mirrorSink`（`newMirrorSink` 不建连，`Start`/`Close`/`Submit`/`Stats`/`ResetStats`）、每 DB 一条 `mirrorConn`（`pump` + `reader` 双协程、双向取消）、`mirrorDenied`、`mirrorEstimateSize`、`MirrorStats`/`MirrorConnStats`/`MirrorOpStats`；`Router.mirrorForwarded`（转发成功路径）与 `Router.mirrorResponded`（主端响应处理时）两个挂钩点 |

### pkg/topom

| 路径 | 符号 / 关键内容 |
|---|---|
| `pkg/topom/topom.go`、`topom_api.go`、`topom_cache.go`、`topom_stats.go` | `Topom`、`New`、`Start`、`runPeriodic`、`Stats`、`Overview`；`newApiServer`、`verifyXAuth`；`refillCache`、`storeUpdateSlotMapping`/`ACL`/`ProxyQPSLimit`；`RedisStats`、`RefreshRedisStats` |
| `pkg/topom/topom_action.go`、`topom_slots.go` | `ProcessSlotAction`、`processSlotAction`、`ProcessSyncAction`；`SlotCreateAction`、`SlotCreateActionSome`、`SlotCreateActionRange`、`SlotActionPrepareFilter`、`SlotActionComplete`、`newSlotActionExecutor`、`SlotsRebalance` |
| `pkg/topom/topom_group.go`、`topom_proxy.go`、`topom_sentinel.go` | group/server 增删与主库切换（将副本提升为主库）；`CreateProxy`、`OnlineProxy`、`ReinitProxy`、`resyncSlotMappings`；sentinel 配置同步与 master 切换 |
| `pkg/topom/topom_acl.go`、`topom_acl_api.go`、`topom_qps_limit.go`、`topom_hot_key_cache.go` | `ACLView`、`ACLUpdateRequest`、Redis `ACL SETUSER` 同步与 proxy snapshot fan-out；`ProxyQPSLimitView`、revision 写入、proxy fan-out 与 `sync_status`；hot key cache 失效 fan-out |
| `pkg/topom/topom_rdb_analysis.go`、`topom_rdb_analysis_api.go`、`topom_rdb_analysis_remote_fetch.go`、`topom_pitr.go`、`topom_pitr_run.go`、`topom_pitr_api.go`、`topom_pitr_disk.go` | `RDBAnalysisManager`、`RDBAnalysisJob`、`RDBAnalysisOptions`、`rdbAnalysisSnapshot`、`rdbAnalysisFlameBuilder`；`RDBAnalysisUpload`/`Start`/`RemoteFetch`/`Get`/`Cancel`/`Remove`、`startRDBAnalysisRemoteFetch`、`fetchRemoteRDB`；`PitrManager`、`PitrJob`、`PitrStep`、`pitrServerLock`、9 步状态机（validate/prereq/feasibility/shutdown/snapshot/truncate/restart/wait-load/resync）、`PitrCreate` 等 handler、bin preflight 与 free disk 辅助 |
| `pkg/topom/topom_data_migration.go`、`topom_data_migration_api.go`、`config.go` | `DataMigrationManager`、进程内 job registry、并发上限、worker 生命周期监管、状态轮询与日志读取、`jobs.json` 持久化；data-migration HTTP handler 与 `ApiClient` 方法；`data_migration_*` 配置项 |

### pkg/migration 与 pkg/shake

| 路径 | 符号 / 关键内容 |
|---|---|
| `pkg/migration/spec.go`、`topology.go`、`worker.go` | `Spec`、`Endpoint`、`Mode`、`Validate`、`ValidateSlotCoverage`、`SlotRouter`、`ShakeOptions()`；`StaticClusterReader`、`StaticClusterWriter`、`CodisSlot`；`Run`、`LoadSpec`、`watchParent`（`spec.json` → reader → filter → lua function → writer 流水线） |
| `pkg/shake` | RedisShake v4.8.0 `internal/` 的逐文件拷贝（import path 改写为 `github.com/realli07kkk/kibikv/pkg/shake/...`）；与上游的差异见 `pkg/shake/README.md` |

### pkg/models 与 pkg/utils

| 路径 | 符号 / 关键内容 |
|---|---|
| `pkg/models/client.go`、`store.go` | `Client` 接口（Create/Update/Delete/Read/List/Close）、`Store`、`NewStore`、路径 helper、`ValidateProduct`；`AcquireLock`/`ReleaseLock`/`ShowLock`/`RemoveLock` 与 `ErrLockHeld`/`ErrLockOwnershipChanged`/`ErrLockGone` |
| `pkg/models/slots.go`、`action.go` | `MaxSlotNum`、`ForwardSync`/`ForwardSemiAsync`、`Slot`、`SlotMapping`；`ActionPending`、`ActionPreparing`、`ActionPrepared`、`ActionMigrating`、`ActionFinished`、`ActionSyncing` |
| `pkg/models/group.go`、`proxy.go`、`sentinel.go`、`proxy_qps_limit.go`、`acl.go`、`topom.go`、`rejected.go` | `Group`、`GroupServer`、`Proxy`（不再有 `JodisPath`）、`Sentinel`、`ProxyQPSLimit`、`ACL`、`ACLUser`（含 `DB` 绑定字段）、`ACLPasswordHash`；`Topom.OwnerID`；`IsRejected` 判定 |
| `pkg/models/etcd` | 唯一 coordinator 实现：`Config`/`LoadConfigFile`/`New`（地址与 TLS 规则、连接预检）、`Store` 的 KV/前缀 List、`lease.go` 的 lease 原语、错误分类（rejected/unknown）与集成测试入口 |
| `pkg/models/modelstest`、`pkg/models/proxy_online.go` | 纯单测用的内存替身（含 `LockClient` 与故障注入）；在线记录路径与 `OnlineRecord` 模型 |
| `pkg/utils/redis/client.go` | `Client`、`Pool`、`InfoCache`、`NewClient`、`NewClientWithAuthIdentity`、`InfoFull`、`SetMaster`、`SlotsInfo`、`MigrateSlot`、`MigrateSlotAsync` |
| `pkg/utils/redis/reply.go`、`sentinel.go` | `replyString`、`replyInt`、`replyInts`、`replyStringMap` 等 reply shape 解析；`Sentinel`、`SentinelMaster`、`SentinelGroup`、`Subscribe` |
| `pkg/utils/version.go`、`version` | clean checkout 版本兜底与 ldflags 注入来源 |
| [internal/identifier/pattern.go](../internal/identifier/pattern.go) | `MustCompile`、`MatchString` 用字节数和固定字符规则校验有界 ASCII 名称，避免在启动时为每个可选字符展开正则指令。只适用于原规则不接受多字节字符的内部标识符 |

### extern/valkey-9.2.1（Valkey 9.2.2 KibiKV Server）

| 路径 | 符号 / 关键内容 |
|---|---|
| `extern/valkey-9.2.1/src/config.c`、`server.h`、`server.c`、`db.c`、`lazyfree.c` | `codis-enabled` 状态、六个 `codis-*` 配置与互斥/forkless 校验、1024 slot `kvstore` keyspace（`getKVStoreIndexForKey`、`createDatabase`、`emptyDbAsync`）、KibiKV CRC32 slot 计算、flush/temp DB 重建与 `discardTempDb` |
| `extern/valkey-9.2.1/src/slots.c`、`src/commands/slotshashkey.json`、`slotsinfo.json`、`slotsscan.json`、`slotsdel.json`、`slotscheck.json` | slot 查询/统计/扫描/删除/一致性检查、tag 索引 helper（`codisTagIndex*`）、CRC32 表、批量 ACL 检查 |
| `extern/valkey-9.2.1/src/slots.c`、`src/commands/slotsmgrt*.json`、`slotsrestore.json`、`slotsmgrt-exec-wrapper.json` | 同步迁移、RDB fragment restore、`slots.c` 内出站 socket 缓存与 AUTH→SELECT→payload 分步握手 |
| `extern/valkey-9.2.1/src/slots_async.c`、`blocked.c`、`src/commands/*async*.json` | 异步迁移、restore async ACK 子协议与专用读处理器、per-DB cached client、key-aware fence/cancel/status、`BLOCKED_SLOTSMGRT` 解阻塞 |
| `extern/valkey-9.2.1/src/codis_rdb_export.c`、`networking.c`、`io_threads.c`、`server.h`、`server.c`、`config.c` | RDB HTTP export：parser 前识别、IO 线程形态识别与读结果交接、`VALKEY081` 头校验、fd streaming、server 级 token bucket、`CONFIG SET` 重算、`clientMustStayOnMainThread()` |
| `extern/valkey-9.2.1/src/ordered_index.c/.h`、`rdb.c`、`debug.c` | `orderedIndexSeekToScoreAndElement()`、RDB 加载后 `codisTagIndexRebuild`、`DEBUG CODIS-TAGINDEX-ASSERT` |
| `Makefile`、`extern/valkey-9.2.1/Makefile`、`extern/valkey-9.2.1/src/Makefile` | `kibikv-server` 从 `extern/valkey-9.2.1` 构建（`slots.o`、`slots_async.o`、`codis_rdb_export.o` 登记在 `src/Makefile`；`commands.def` 由 `python3` 生成） |

### third_party 与构建发布

| 路径 | 符号 / 关键内容 |
|---|---|
| `internal/jemalloc/alloc.go`、`third_party/jemalloc-5.2.1/` | `pkg/utils/unsafe2/je_malloc.go` 通过 `Alloc` / `Free` 使用带 `je_` 前缀的 C API。Valkey 的分配器独立构建 |
| `third_party/rdb` | `github.com/hdt3213/rdb` 的最小 fork：支持 Redis 8 RDB version 13、Valkey v81（魔数 `VALKEY`）、Stream type 26、`HASH_2` 与 Path Hash（type 23） |
| `Makefile`、`extern/valkey-9.2.1/Makefile`、`extern/valkey-9.2.1/src/Makefile` | `build-all`、`build-platforms`、`release-platforms`、`build-platform-artifact`、`build-no-redis-platform`；Valkey 源码接入点（`slots.o`、`slots_async.o`、`codis_rdb_export.o` 在同一 Makefile 中登记） |
| `config/valkey.conf`、`config/sentinel.conf` | Valkey 9.2.2 KibiKV Server tracked 默认模板，`valkey.conf` 显式包含 `codis-enabled yes` |
| `go.mod`、`go.sum` | module 依赖、`replace` 指令与校验锁定 |
| `example/server.py`、`scripts/valkey9_local_validation.py`、`scripts/validation/` | 本地示例、同步与半异步迁移端到端验证（每个场景使用独立单成员 etcd）、真机验证套件 |

## 已知约束与边界

### 编译与构建

[构建指南](build_and_release_zh.md)维护依赖、平台和配置生成规则。Proxy 的 jemalloc 绑定和 Server 含原生代码，完整发行包需对应平台的工具链。内部 Redis 客户端固定 RESP2、关闭自动身份上报和命令重试，用专用连接维持 DB 与流水线语义。模拟后端对 HELLO 返回 Redis 错误以触发 RESP2 回退。

### proxy 命令面与协议

- [命令兼容表](shared/proxy_commands_zh.md)区分默认支持、开关及路由限制。[有状态会话](proxy_stateful_zh.md)将事务、订阅、阻塞与写确认绑定到实际连接。迁移 slot 或连接失效后，结果未知的请求不自动重放。
- [发现视图](proxy_protocol_extensions_zh.md#cluster-nodes)中的 16384 个逻辑 slot 只用于发现 Proxy。`all` 模式从租约列表刷新。在线键消失后要等下次**成功**刷新才移除旧节点，持续读取失败会保留上次快照。节点健康需另行探测。

### 数据面与迁移

- 实际路由固定 1024 个 slot。改变 slot 数会影响模型、路由、迁移和已有元数据。`product_name` 同时参与命名空间、鉴权和集群隔离，见 `pkg/models/store.go` 的 `ValidateProduct`。
- [集群内 slot 迁移](valkey_kibikv_server_zh.md)要求目标端确认后再删除源键。半异步交接中断时须检查待确认记录和原目标。仅承诺同代 Valkey 9.2 节点间的 slot 迁移协议。
- [跨集群迁移](data_migration_zh.md)由 worker 直连数据节点。Core 在启动前核实持有者并登记意图，执行期间复查当前集群拓扑。手填分片由运维核对。同一 worker 的增量断流可有限重连，跨进程不能从检查点续写。

### 配置管理与运维语义

- 每个集群只允许一个 Master。租约模式等待自动接管并核对恢复前的检查条件。持久模式异常退出会留下持久锁。先隔离旧持有者，按[元数据恢复](../site/content/docs/operations/metadata.md)核对创建版本，再做[接管核对](runtime_and_recovery_zh.md)。
- [统一 ACL](kibikv_acl_zh.md)管理业务用户、角色与频道规则。Valkey 执行授权，Proxy 负责身份与 DB 绑定。跨节点发布可能部分成功，须分别核对后端和各 Proxy。
- [流量治理](proxy_qps_rate_limit_zh.md)、[缓存](proxy_hot_key_cache_zh.md)、[认证保护](proxy_session_auth_bruteforce_zh.md)与[镜像](proxy_mirror_zh.md)在各 Proxy 独立执行。限额和缓存状态按实例解释。
- [RDB 分析](rdb_analysis_zh.md)读取已有文件，主动生成和归档见[备份](backup_zh.md)。[PITR](pitr_flashback_zh.md)依赖同机进程及文件，解除组维护与核对操作记录是两项独立操作。

完整限制见[能力边界](capability_boundaries_zh.md)，实测版本和遗留场景见[验证索引](validation/README.md)。

## etcd 3.7 后端边界

`pkg/models/etcd` 是新线唯一的 coordinator 实现，基于 `go.etcd.io/etcd/client/v3 v3.7.4`，只使用 KibiKV 实际调用的操作：

- KV：`Create` 用 `Txn` 比较 `Version(key)==0` 后写入，`Update` 为单键 upsert，`Delete` 精确删键（键已缺失视为达成目标）；`List` 用带尾斜杠的前缀查询，返回去重、排序的直接子路径，支持 Console 在 `/codis3` 枚举集群；超时、拒绝访问与失去 quorum 都返回错误，不会被翻译成空集群。
- 持久锁：比较锁键版本为 0 的 `Txn` 抢占（值含 `owner_id`），按本次 `create_revision` 释放或删除；应答未知时用新 context 做线性一致回读，读不到 quorum 时绝不解释成锁空闲。
- 在线记录：lease `Grant`/`KeepAlive`/`Revoke`，`PutWithLeaseIfAbsent` 绑定 lease，`RangeWithPrefix` 一致读在线列表；首次 lease 续约等待为 `dial_timeout + 1s`。
- 连接：`Config` 负责地址优先级、TLS 文件、密码脱敏与错误分类（`Rejected`/`ResultUnknown`）；组件入口（`cmd/internal/coordinator`）负责解析 CLI 并构造客户端，`pkg/models`、`pkg/topom`、`pkg/proxy` 不导入该包。

边界：etcd 只保存控制面，不保存业务键；不提供 ZooKeeper/Consul/filesystem 到 etcd 的存量元数据迁移，也不保留双写或回退开关；不支持把 KibiKV 当作 etcd 的 service registry，不读取 etcd 的鉴权用户管理接口。部署支持范围是 etcd 3.7.x，版本核对放在部署预检与验收（A6），业务进程不额外取得集群管理权限。

## 第三方依赖 fork：third_party/rdb

`third_party/rdb` 是 `github.com/hdt3213/rdb` 的最小 fork，通过根 `go.mod` 的 `replace github.com/hdt3213/rdb => ./third_party/rdb` 接入。存在理由是上游 v1.3.2 读不了 Core 的 RDB Analysis 所需的新格式：Redis 8.6.3 的 `REDIS0013`（报 `cannot parse version: 13`）与 Valkey 9.2.2 的 `VALKEY081`。fork 的差异面保持在 parser 最小集：

- 接受 RDB version 13，以及 Valkey 的 `VALKEY` 魔数 + 三位版本（最大版本 81）；
- 支持 `RDB_TYPE_STREAM_LISTPACKS_4`（26）及 Redis 8.6 IDMP 元数据；
- 支持 `RDB_TYPE_HASH_2`（22，hash field TTL）与 `RDB_TYPE_PATH_HASH`（23，Path Hash）；
- 跳过 Redis 8 新增的 `RDB_OPCODE_KEY_META`（243）与 `RDB_OPCODE_SLOT_INFO`（244）；`RDB_OPCODE_UPDATE`（242）按明确拒绝处理；
- 为 stream 补齐 `GetElemCount()`。

升级上游版本时必须重新确认以上几点，否则 Valkey/Redis 8 产出的 RDB 会在 Core 侧解析失败。

## 真机验证脚本

[集群验证脚本](../scripts/validation/cluster/run_cluster_functions.py)通过真实 slot 迁移队列搬移 32 个 slot。它先核对源端和目标端，再在负载下验证读回值，最后直连每个主库和副本检查静态键、动态键和范围外键。自建 etcd 还会核对在线记录、租约和所有 Proxy 的发现视图。

[HA 验证脚本](../scripts/validation/ha/run_ha.py)只适用于一次性验证集群。它先确认没有其他 HA 进程、拓扑同步且有副本，再核对副本读到了故障前的写入。只有本轮启动的 HA 已发现 Core 才会终止目标主库。脚本只停止本轮 HA，并将退出时的恢复失败计入结果。运行方法见[脚本索引](../scripts/validation/README.md)。

[ENV-05 三机故障复验](validation/env05_linux_regression_zh.md#高可用与恢复)核对了进程停止、数据机和控制机软关机、退出确认丢失、管理链路分区、提升途中换任和硬断电。同机 Proxy 确认停服时，HA 可在存活入口完成自动提升。硬断电后缺少回执且断链超出候选上限时，受影响组保持 slot 锁，经核对后人工恢复。原主库不会自动删除或回挂。ENV-03 的旧版处置和耗时只对应当时实现。

后续[三机分区恢复](validation/env05_linux_regression_zh.md#分区恢复与高可用)核对了原复制链在提交命令前自行恢复的分支。Core 必须重新确认全部副本和入口，满足条件后保留原主库并结束本次提升。发送边界与重试顺序见 [HA 提升与入口停服](runtime_and_recovery_zh.md#ha-提升与入口停服)。

[三成员 etcd A6](validation/env05_linux_regression_zh.md#协调器)已单独核对 leader 切换、peer 隔离、多数派丢失与恢复、正常退出。单机脚本的协调器和两组数据服务同机运行，不能替代三机故障证据。

## 相关文档

- [tutorial_zh.md](tutorial_zh.md)：组件说明、etcd 连接配置与启动、两 group 建群、锁与人工恢复、Proxy 在线注册与部署。
- [etcd_3_7_release_notes_zh.md](etcd_3_7_release_notes_zh.md)：新线首个版本的发布说明（版本分界与旧线 SHA、不兼容变更、升级须知、未适配项）。
- [valkey_kibikv_server_zh.md](valkey_kibikv_server_zh.md)：当前引擎（Valkey 9.2.2 KibiKV Server）的透明分片模式、slot keyspace、tag 索引与迁移实现。
- [redis8_codis_server_zh.md](redis8_codis_server_zh.md) 保留已停用的 Redis 8 引擎实现记录。
- [kibikv_acl_zh.md](kibikv_acl_zh.md)：统一 ACL、多账号认证与 db 绑定。
- [pitr_flashback_zh.md](pitr_flashback_zh.md)：PITR / 数据闪回的状态机与安全边界。
- [data_migration_zh.md](data_migration_zh.md)：数据集成控制台 / 数据迁移的进程模型、API、状态机与边界。
- [proxy_protocol_extensions_zh.md](proxy_protocol_extensions_zh.md)：proxy 的本地命令与协议扩展。
- [proxy_hot_key_cache_zh.md](proxy_hot_key_cache_zh.md)：热 key 缓存配置、一致性模型与 stats。
- [proxy_qps_rate_limit_zh.md](proxy_qps_rate_limit_zh.md)：Proxy QPS limit 配置、动态管理与拒绝语义。
- [proxy_session_auth_bruteforce_zh.md](proxy_session_auth_bruteforce_zh.md)：单密码与 KibiKV ACL 模式的 AUTH 防暴力破解配置与锁定语义。
- [rdb_analysis_zh.md](rdb_analysis_zh.md)：RDB Analysis 使用方式与边界。
- [build_and_release_zh.md](build_and_release_zh.md)：构建、平台矩阵与发布产物。
- [验证脚本索引](../scripts/validation/README.md) 列出当前验证入口与证据文件。
- [capability_boundaries_zh.md](capability_boundaries_zh.md)：各项能力的统一边界清单。
