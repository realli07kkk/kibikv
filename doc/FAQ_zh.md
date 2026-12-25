# KibiKV 常见问题

### KibiKV 是什么？

KibiKV 通过代理为 Valkey 提供透明分片、在线扩缩容和 slot 迁移。客户端按 Redis 协议连接 proxy。后端仍需配置容量、持久化、复制和故障转移。整体组件见 [架构总览](architecture_zh.md)。

### 我的服务能直接迁移到 KibiKV 上吗？

先核对客户端用到的命令、多 key 操作和认证方式。常用单 key 命令按 slot 路由。事务、Pub/Sub、全局扫描等用法需要按[命令兼容清单](unsupported_cmds.md)评估。Twemproxy 或 Redis 应用也应按实际命令核对。

### KibiKV 和 Redis Cluster 的区别是什么？

KibiKV Proxy 使用 CRC32 和 1024 个真实 slot 进行透明分片。按需开启的 Cluster 兼容命令返回等价 Proxy 的逻辑发现视图，并沿用 Redis Cluster 的 16384 个 slot 编号。KibiKV 不使用 MOVED / ASK 或集群总线。详见[客户端发现](proxy_protocol_extensions_zh.md#cluster-与-sentinel-客户端发现)。

### KibiKV 是如何分片的？

每个 key 使用 `CRC32(hashTagOrKey) % 1024` 计算 slot。key 含成对的大括号时，取第一个 `{` 和它之后第一个 `}` 之间的字节作为 hash tag，否则使用整个 key。每个已分配 slot 由一个 Group 承载，Core 以 slot 为单位管理分配与迁移。详见 [KibiKV Server 的 slot 模型](valkey_kibikv_server_zh.md#slot-模型)。

### 如何扩容和缩容？

扩容时添加 Group 和 Server，在 Console 的 `slot 分片`页用`自动 Rebalance`预览并确认分配计划。缩容时先把待下线 Group 的 slot 迁出，确认迁移完成后再移除 Server 和 Group。

### KibiKV 可以当队列使用吗？

可使用 `LPUSH`、`LPOP` 等非阻塞操作。单个 list key 仍落在一个后端，队列容量及吞吐受该后端约束。阻塞列表命令的边界见[命令清单](unsupported_cmds.md)。

### KibiKV 支持 MSET、MGET、事务或 Lua 脚本吗？

`MSET` 和 `MGET` 可以跨 slot，跨分片写入可能部分完成。显式设置 `transactions_enabled` 后可在同一迁移单元、用户和 DB 内使用 [WATCH / MULTI / EXEC](proxy_stateful_zh.md#同一迁移单元内的事务)。`EVAL` 和 `EVALSHA` 必须声明访问的键，不同键要使用同一个 Hash Tag。仅仅落在相同编号的 slot 中仍可能被拒绝。详见[命令清单](unsupported_cmds.md)。

### Valkey 故障或扩缩容会怎样影响数据？

数据由 Valkey 后端持久化和复制。主从异步复制下，故障切换可能丢失尚未复制的写入。内存写满时的行为取决于 Valkey 的 `maxmemory-policy`。迁移时，Core 下发 slot 状态，Proxy 对迁移中的 slot 走专用转发路径。详见 [KibiKV Server 迁移实现](valkey_kibikv_server_zh.md#异步迁移)。

### KibiKV 支持哪些协调器？

只支持外部部署的 etcd 3.7.x。控制面（拓扑、目标配置、拓扑锁、proxy 在线记录）写入 etcd，业务键仍由 kibikv-server 保存。四个组件共用 `--etcd=URL[,URL...]` 或 `--etcd-config=FILE`（用户名密码、CA 与 mTLS 证书都放在连接文件里）；Core 的 `coordinator_name` 默认且只接受 `"etcd"`，`coordinator_addr` 只是地址回退项。

ZooKeeper、Consul、filesystem 后端的最后支持基线是提交 `c635ade0424a1448fb251f32b88d64ca7cf9a555`，需要它们的部署检出该 SHA 构建；新线不含旧驱动、双写和回退开关，显式使用旧参数会报错并提示该 SHA。详见 [etcd 3.7 发布说明](etcd_3_7_release_notes_zh.md)。

### 可以把备份文件上传到对象存储吗？

可以。Core 按组归档已有 RDB，并可上传至 S3 兼容对象存储。归档完成后会读回复核长度和 SHA-256，最后写入清单。需要确认端点支持条件写入、读回和分片上传，详见[备份设置与验证](backup_zh.md)。

### 如何把现有 Redis 或 Codis 的数据迁入新集群？

在 Console 的 `数据集成 / 数据迁移`页创建任务，或调用 Core API。支持 standalone、Redis Cluster 和 KibiKV 静态拓扑间的 `sync`、`scan` 和 `rdb`。Core 启动 `kibikv-shake` worker，worker 直连源端和目标端。任务停止后按运维步骤核对退出状态和目标数据，再切流。 [数据迁移控制台](data_migration_zh.md)

### Core 中 Ops 一直是 0？

确认业务流量经过 proxy，并从 core 所在主机检查已注册 proxy 的 `admin_addr` 是否可达。Core 通过该管理地址获取 proxy stats。需要定位采集错误时，检查 Core 日志和 proxy 管理面状态。

### 为什么 Core 启动报另一个实例持有锁？

以下说明适用于单节点持久模式。多节点模式请按[共享 Core 指南](../site/content/docs/operations/managed-core.md)检查选主状态，不要手动解锁。

拓扑锁是 `/codis3/{product}/topom` 的持久锁（不附 lease），同一集群同一时刻只允许一个 Core 持有。出现冲突时日志会打印持有者的 `admin_addr`、`owner_id` 和 `create_revision`，Core 每 2 秒退避重试（约 16 次后放弃）。先确认那个地址上的 Core 是否还在运行：还在运行就正常停掉它，锁会在停止时按本次 revision 释放；如果进程已不存在（例如直接被 kill），进入下一问。

### 异常退出后如何解锁？

先隔离原 Core 进程和它的自动拉起机制（systemd、supervisor 等先停掉，确保它不会再起来），再读锁、按观察到的 revision 删除：

```bash
kibikv-admin --etcd-config=etcd.toml --product=kibikv-demo --show-lock
kibikv-admin --etcd-config=etcd.toml --product=kibikv-demo --remove-lock --expected-revision=417 --confirm
```

`--show-lock` 输出 JSON（`product`、`admin_addr`、`owner_id`、`create_revision` 等），没有锁时输出 `null` 并成功退出。`--remove-lock` 只按输入 revision 在事务中删除：缺 revision、revision 非正、缺 `--confirm` 都失败；锁已不存在、revision 不匹配、结果未知或请求被拒绝都以非零退出且文案不同；回读发现已被别的实例换上的锁一律保留。Core 自身不再提供 `--remove-lock`。命令示例见[使用教程](tutorial_zh.md#26-kibikv-admin命令行工具)。

### etcd 短暂不可用会让 proxy 退出吗？

不会。开启 `etcd_register_online` 后，proxy 在拿到 token 并上线之后才在后台惰性建立 etcd 连接；注册失败按有界退避重试，业务上线与转发不等待注册，也不会因为 etcd 不可达而退出。运行中的 slot 路由由 Core 通过管理 API 下发，不依赖 etcd。

会退出的失败发生在启动阶段：`--core` 自动上线每 3 秒尝试一次、共 10 次，仍失败时打印 `online proxy failed` 后退出；`--etcd` 自动上线重试 30 次后同样退出；Core 抢锁冲突重试约 16 次后放弃。排查时先区分注册失败、启动自动上线失败和运行中退出，再看对应日志。

### 一个 proxy 崩溃后多久会从 CLUSTER NODES 里消失？

正常退出时 Proxy 主动撤销租约。崩溃后则等待 30 秒 TTL 的租约过期。在线键消失后，`all` 模式下的其他 Proxy 在下一次成功刷新后移除旧地址。若 etcd 持续读取失败，旧快照可能一直保留。将 Proxy 从流量入口移除时要[逐入口核验](../site/content/docs/operations/discovery.md#多个-proxy-互相发现)，不能按固定时长判断完成。详见[发现机制](proxy_protocol_extensions_zh.md#cluster-nodes)和[旧版 Jodis](zookeeper_sdk_migration_zh.md)。

### 编译或版本信息异常怎么办？

从当前仓库检出目录按 Go modules 流程构建。`pkg/utils/version.go` 提供版本兜底值，`make` 通过 ldflags 注入实际构建版本。详见[构建与发布指南](build_and_release_zh.md)。

### KibiKV 的性能如何？

[历史 benchmark](benchmark.md) 记录了早期版本的数据。各轮构建和环境见[真机验证索引](validation/README.md)。旧 Redis 或 Valkey 版本的结果不能用作本次更名后的性能基线。
