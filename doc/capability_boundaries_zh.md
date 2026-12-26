# KibiKV 能力边界

KibiKV 通过 Proxy 将 Redis 协议请求分发到定制 Valkey 服务器。下表区分默认行为、可选开关、外部部署责任与已知限制。升级时另请核对[保留的配置、数据和协议标识](kibikv_rename_migration_zh.md)。

## 共享控制面

租约模式支持按集群暂停或恢复一台候选、查询最近选主记录及核对经验证的停服证明。`degraded` 仅开放与受限范围无关的空组操作，还需开启 `metadata_writes`。不确定范围继续限制全局管理写。默认只为尚未接管的集群试排。所有候选都升级并显式开启 `rebalance_masters` 后，可迁出一个无未决工作的就绪 Master 解决容量碎片。迁出依赖同一 etcd 内的跨集群只读版本比较，不能替代扩容。未决操作只核对原 ID，旧版无证明目录不能用于确认多地址下的删除。详见[接管边界](managed_core_zh.md#接管边界)。

[共享 Core](managed_core_zh.md) 通过 `--clusters` 显式启用。同一 etcd 内集中管理，按集群隔离。可选[动态目录](managed_core_zh.md#第五阶段在线添加集群与值班视图)允许在线添加租约模式的集群、撤回排空、停止管理和按原 ID 重新登记。节点地址和静态集合仍需重启，控制策略变更须停用租约后再启用。不自动分发凭据、改名、释放资源或复用名称。持久模式人工接管。租约模式提供多地址直连、按集群选主和稳定拓扑的自动接管，默认管理只读，可显式启用空分组增删。租约模式支持[内置观察](managed_core_zh.md#第三阶段数据面高可用)。另可显式启用[共享任务和已有 RDB 归档](managed_core_zh.md#第四阶段运维接管)，未知结果只核对。两种共享模式均不开放跨集群任务、Sentinel 联动或生产 Server 自动主库切换。受保护升主和早期三方迁移许可仅供隔离演练。租约模式另可为隔离部署显式开启[多入口在线 slot 迁移](managed_core_zh.md#多入口在线-slot-迁移)，按当前 Proxy 命令和开关处理，切换需排空。禁止旁路写和 Sentinel 联动，未知结果留待核对。后续各节描述的单机能力以共享模式的限制为准。

[租约模式状态条件](managed_core_zh.md#状态条件和能力检查)区分 Master 身份、接管、空组、候选和 Proxy 路由。探针成功不能替代业务读回。候选协议缺失或探测不完整会阻止自动迁出，普通选主仍独立。搜索耗尽不能证明容量不足。现有四项试验能力均不自动开放，实际准入仍取决于本轮参与者及原协议。历史回执可早于当前快照，按原操作查询。跨版本回归的范围见[构建说明](build_and_release_zh.md#跨版本本地回归)。

## 分片与路由

| 能力 | 支持 | 明确不支持或限制 |
| --- | --- | --- |
| [主库顺序](runtime_and_recovery_zh.md) | 稳定地址、身份、DB 和协议下，同会话主库共享请求按队列执行。多连接仍可分摊不同会话 | 不承诺跨会话或跨主库顺序。缓存和副本读另有可见性边界，断线后不重放结果未知的写 |
| [读写分离](read_routing_zh.md) | 按账号或命令选主库、优先副本、严格副本、主库和副本的读权重、同机房优先，支持有键只读脚本、写后读主窗口、副本失败降权及按新样本逐步恢复 | 不改变复制关系或权限，不承诺强一致，严格副本不可用时拒绝，未配策略保留原路由 |
| 分片 | 固定 1024 slot，key 取第一个 `{...}` 作 hash tag 后按 CRC32 落到 slot | 不是 Redis Cluster：没有 cluster bus、gossip、`MOVED`/`ASK`、cluster failover；1024 与 16384 是两套独立 slot 空间 |
| 拓扑变更 | 经 core/topom 增删 KibiKV Server、迁移 slot、重新均衡容量 | 直接访问 coordinator 的运维入口仅用于元数据导出、导入和锁恢复等场景，见 [架构总览](architecture_zh.md)；持久模式在异常退出后需按 `--show-lock` 观察到的 revision 人工解锁 |
| 数据归属 | proxy 按 slot 转发，不在业务路径持久化数据；控制面元数据（拓扑、目标配置、拓扑锁、proxy 在线记录）存于外部 etcd 3.7.x，业务键存于 kibikv-server | 后端容量、持久化和资源隔离仍由 Redis 自身承担，KibiKV 不代为规划 |
| Coordinator 能力域 | 只支持外部部署的 etcd 3.7.x（`--etcd` / `--etcd-config`，可带 username/password 与 mTLS）；保存 `/codis3/{product}` 元数据、持久或租约拓扑锁与 `/codis3/{product}/online-proxies/{token}` 在线记录 | 不支持 ZooKeeper、Consul、filesystem 等旧后端（最后支持基线 `c635ade0424a1448fb251f32b88d64ca7cf9a555`）；不做双写或回退开关，不做旧后端到 etcd 的存量元数据迁移，不提供 Jodis 注册协议，不把 etcd 当作 service registry 或健康检查来源 |

## 集群内 slot 迁移

| 能力 | 支持 | 明确不支持或限制 |
| --- | --- | --- |
| Valkey 9.2 ↔ Valkey 9.2 | `SLOTSMGRTSLOT`/`SLOTSMGRTONE`/`SLOTSMGRTTAGSLOT`/`SLOTSMGRTTAGONE`、`-ASYNC` 系列，以及 `SLOTSRESTORE`/`SLOTSRESTORE-ASYNC` fragment restore | 同步与异步协议只在同一大版本内互通，不能跨版本假设可用 |
| 跨大版本 | 不提供兼容性承诺 | 只保证 Valkey 9.2 ↔ Valkey 9.2；不做与 Redis 8 的 fragment / RDB / DUMP 兼容（RDB v81 `VALKEY` 与 v13 `REDIS` 互拒），也不要依赖旧版本二进制或数据文件回滚 |

## Proxy 滚动升级

[任务中心](tasks_zh.md)可按本机清单逐台编排升级。默认关闭，需已接入排空的 Proxy、控制台分权、可用的其他节点以及部署方提供的入口与制品管理程序。不会强制断开客户端或自动回滚，结果不明时停在当前节点。

## 跨集群数据迁移

| 能力 | 支持 | 限制 |
| --- | --- | --- |
| 数据迁移控制台 | Console / Core API 创建迁移任务，`kibikv-shake` 直连 standalone、Redis Cluster 或 KibiKV 静态分片，支持 `sync`、`scan` 和 `rdb`。当前集群沿用后端 TLS，手填 TLS 端点可单独指定 CA | 旧式手填 TLS 未配置 CA 时首次连接不校验服务端身份。KibiKV 使用静态拓扑，发现当前集群拓扑变化时任务失败。跨分片事务和无法等价转换的对象会被拒绝。重建 sync 检查目标额外 key。固定主库的增量源断流可选同进程、已确认边界的有限重连。拒绝跨进程恢复或重放确认不明的写入。可只读预检和独立校验两端内容、类型、TTL 与分片归属。在线扫描不能保证原子一致，停写、差异处理和切换由运维完成。详见 [数据迁移控制台](data_migration_zh.md) |

## ACL 与认证

| 能力 | 支持 | 明确不支持或限制 |
| --- | --- | --- |
| [入口 TLS](tls_zh.md) | Console、Core 和 Proxy 客户端 TCP 入口支持单向和双向 TLS，Proxy 管理端可独立开启双向 TLS。证书随进程加载 | Proxy 业务加密连接使用 legacy。管理端默认 HTTP，单机 Core 共用 Proxy 管理信任配置，共享 Core 按集群独立加载。Valkey 后端、Sentinel、镜像各自可选 TLS/mTLS，可在原路径校验后重载外连证书，旧连接不重建 |
| [管理账号与分权](console_roles_zh.md) | Console 本地账号，按集群分配五种角色，Core 验签复核权限 | 默认关闭。账号和登录会话不跨 Console 复制。需独立保护 Proxy 管理网和协调器 |
| 统一 ACL 管理 | 默认关闭的 `codis_acl_enabled`：core/topom 提交后端 Valkey ACL 用户、原生角色、频道规则和 password hashes，并按 revision 下发 proxy snapshot；客户端可用 `AUTH [username] password` 与 `ACL WHOAMI` | 只面向 Valkey 9.2 backend；频道授权由 Valkey 执行，不实现完整 Valkey Cluster ACL、模块 key-spec 语义、跨 core 原子事务或跨 proxy 强一致瞬时切换 |
| ACL 巡检 | 按修订核对受管用户、角色和频道，读取脱敏拒绝日志，可手工修复指定节点 | 需要成功发布或重推时建立的基线。人工账号可能造成全量摘要不同，禁止据此清理账号，后台只读 |
| 客户端权限 | 普通命令走 user-bound backend connection，返回前对原始命令做 ACL 校验 | 普通客户端不能通过 proxy 执行 ACL 管理命令 |
| db 绑定 | ACL 用户可绑定固定 db，认证后 proxy 强制该 session 路由到绑定 db，优先级高于 `SELECT` | 只是 proxy 路由属性，不渲染进 `ACL SETUSER`、不放大权限；`default` 用户只能绑一个 db，同一用户无法按密码分流到不同 db |
| 凭据 | 明文 `new_password` 只作为提交时的短期输入 | 不写 coordinator、stats、API 响应或 Console 视图；backend service 密码与 session 密码仍属运行期凭据，需按配置与进程内存风险管理 |

## KibiKV 参数管理

[参数中心](parameters_zh.md) 可覆盖 5 个 Proxy 接入参数和 4 个 Core slot 迁移参数，新连接或下一批次生效。Valkey 除 INFO 样本外，可按 Group、主库和副本查询并分批修改 38 项列举的设置。按节点回读和撤销，重写配置文件需单独确认。没有跨节点原子提交、重启自愈或新节点自动覆盖。其余启动设置须通过部署变更。

## 历史监控

[Core 本地历史](history_monitoring_zh.md) 默认关闭。按保留期与空间上限淘汰旧样本，支持趋势、事件、导出和 Prometheus 抓取。代理诊断窗口需单独启用。跨 Core 的历史不自动复制。

[原生 OpenTelemetry](opentelemetry_zh.md) 独立启用。六个 Go 组件可向外部 Collector 发送指标、受限事件和链路。Server 通过 Core 的 INFO 采集覆盖。链路可跨 Console 和 Core 传递，Redis 客户端请求单独采样。可观测后端建连、Reactor 队列与背压、etcd 续租和导出状态。切换分段耗时依赖再次探测、Sentinel 事件配对或代理确认，不能推断业务中断总时长。没有原始日志转发、全量业务审计或本地重放队列。

## 在线诊断

[slot 归属巡检](online_diagnostics_zh.md#slot-归属巡检与异步批次)按 DB 检查稳定 slot 和主库物理分布，提供单节点索引检查及当前异步批次控制。无全局快照，不自动修复或删除数据。

内核诊断按节点读取 INFO、LATENCY HISTOGRAM、LATEST、HISTORY 和 DOCTOR 的固定结论。保留微秒桶和毫秒事件的独立口径，不自动开启采样或清空统计。

Server 日志按需聚合 SLOWLOG 和 COMMANDLOG。只保留命令名、项数和节点执行数据，单次最多 100 条。后端无读取权限或未采集时不改变配置。

Proxy 开启指标时可[观察后端请求成本](proxy_qps_rate_limit_zh.md#后端工作量与入口计费)。计量覆盖常用单键读与多键读写，派发后可能断流。不能用它判断写成功、做跨进程精确计费或限制多键并发。

按需开启 [延迟诊断](online_diagnostics_zh.md)。Proxy 从完整命令进入到写回完成取样，Core 按样本合并各阶段与 Group 分位数。保留最近 128 条脱敏慢请求。单次 PING、引擎执行分位数与请求级后端往返具有独立口径，无法从相互独立的 P99 还原单次网络耗时。

热点与流量提供按 slot 的全量键访问、可拆分帧字节、抽样延迟和有界 Top-K，以及独立的 Valkey HOTKEYS 只读窗口。候选按 DB 和本轮指纹区分，不保存明文键，不把节点估算 QPS 与 Proxy 访问相加。整条请求排行与候选的内存估算分开。仅显式选择候选后，Proxy 才在下次匹配时向稳定主库执行一次 MEMORY USAGE 抽样，等待最多 30 秒。

## QPS 限流

| 能力 | 支持 | 明确不支持或限制 |
| --- | --- | --- |
| proxy QPS limit | 默认关闭；core/Console 读写 `proxy_qps_limit`，topom 写 coordinator 并下发 online proxy，proxy reinit 时重放；超限返回 `ERR proxy qps limit exceeded` 且不访问后端 Redis | 只表示单个 proxy 进程内所有 session 共享的普通请求上限，不是全局分布式限流 |
| 基础 QPS 粒度 | 进程内 token bucket，默认 0 表示不限制 | 无 per-client、per-IP、per-user、per-command、per-DB、per-slot、per-key 或 per-backend group 粒度；token 状态不写 coordinator |
| IP 访问控制 | 真实 TCP 对端的 IP/CIDR、白名单、拒绝、地址组和定时策略 | 只管新连接。现有连接与 Unix socket 不受影响 |
| 命令管控 | 认证后按账号、来源、DB、命令、声明键等动态拒绝或观察 | 不放开静态禁用命令或 ACL，不按脚本内动态键判断 |
| IP 连接保护 | 每 Proxy 的单 IP 在线数和建连速率，支持 CIDR 筛选、观察和灰度 | 只取 TCP 对端，NAT 后来源共享额度，不踢已有连接 |
| 多维限流 | 在安全与限流的治理策略中按节点灰度，支持来源、用户、DB、读写、命令、Key、slot、Group、输入、输出和请求大小，支持观察、定时、补发及回滚 | 每代理独立。输出采用最大 250 ms 的软限速，无法识别键时不匹配键条件 |
| 例外 | `AUTH` 与 `QUIT` 不被限流阻断 | 普通客户端不能通过 Redis 协议 `CONFIG` 管理该能力 |

## 防暴力破解

| 能力 | 支持 | 明确不支持或限制 |
| --- | --- | --- |
| session_auth guard | 默认关闭。按来源 IP 统计单密码或 KibiKV ACL 的错误 `AUTH`，达到阈值后暂时拒绝该 IP 的认证请求 | 锁定在单 proxy 上生效。已有认证身份可继续使用，ACL 模式下锁定期间的重新 `AUTH` 会被拒绝 |
| 状态 | 进程内计数，Core 汇总，选配逐节点查看失败来源并[精确解锁](proxy_session_auth_bruteforce_zh.md) | 不持久化到 coordinator，不跨 Proxy 同步，不按 ACL username 计数。连接访问规则独立管理 |
| 部署前提 | 同一 IP 下的客户端共享同一失败计数 | 不解析 Proxy Protocol 或 `X-Forwarded-For`；NAT、四层代理场景下多个真实客户端可能共用一个锁定维度 |

## 协议兼容

查看[Proxy 命令兼容性与能力限制表](shared/proxy_commands_zh.md)。拒绝清单和例外见 [unsupported_cmds.md](unsupported_cmds.md)。开关、配额与执行条件分别见[有状态会话](proxy_stateful_zh.md)和[协议扩展](proxy_protocol_extensions_zh.md)。这张表与用户指南共用，变更时在表内更新。

## 热 key 缓存

| 能力 | 支持 | 明确不支持或限制 |
| --- | --- | --- |
| 限时规则 | [按 DB 和键灰度](proxy_hot_key_cache_zh.md)，10 毫秒至 5 秒值 TTL，10 秒至 1 小时规则期限，支持灰度扩展、补发、续期及按批撤销 | 需要明确允许短暂旧值。各节点独立确认，重启不重放。无规则的节点不为该键广播失效 |
| Hot key cache | 默认关闭；按 `hot_key_cache_keys` allowlist 缓存 exact string key 的 `GET`/`MGET` bulk value，TTL、条目数、总驻留预算与单 value 大小可配，可分页核对及清理值并保留规则 | 只支持 exact key，不支持通配符、prefix 或正则；只缓存 string bulk value，其他类型与命令直通后端 |
| 自动热点缓存 | 默认关闭，明确 DB、文本前缀、频次和值限制，观察后可灰度执行。按节点准入，所有注册节点须确认写后失效配置 | 窗口有界，仍允许 TTL 内旧读。广播状态不全或授权到期时暂停。详见 [自动热点准入](proxy_hot_key_cache_zh.md) |
| 一致性 | 同一 proxy 写入后本地失效；开启广播后 source proxy 经 core/topom best-effort 通知其他 online proxy 删除 DB+key | 进程内短 TTL 弱一致缓存：广播队列满、管理面不可达、目标 proxy 超时或客户端直连后端写入都只能靠 TTL 收敛；不适合要求跨 proxy 强一致的 key |

## 命令镜像（Mirror）

| 能力 | 支持 | 明确不支持或限制 |
| --- | --- | --- |
| 命令级镜像 | 默认关闭；`mirror_enabled = true` 时把**已真正转发到后端**的命令按 `mirror_mode` 过滤后 fire-and-forget 投递给 `mirror_addr`（另一台 KibiKV Proxy 或单机 Valkey/Redis），保留原始 argv（多 key 命令不拆片），每个 DB 一条独立流水线连接 | **不是复制**：无全量快照、无 ACK、无断点续传、不保证主/镜像最终一致；至多投递一次（at-most-once） |
| 触发时机 | `success` 在按 session 顺序处理主端非错误响应时投递，客户端回写不参与判定。前置转发模式 `dispatch` 可用于影子压测 | 同时启用镜像和 KibiKV ACL 时，配置校验拒绝 `dispatch` |
| 过滤 | `mirror_mode = "write"`（默认）镜像 `!OpFlag.IsReadOnly()`（含未知命令的 `FlagMayWrite`）；`"all"` 镜像全部已路由命令；两模式都叠加显式 denylist（会话/控制、KibiKV 专属、内部调试与独享阻塞命令） | 本地拒绝或本地应答的命令（错参、未就绪 slot、`SELECT`、`SLOTSMAPPING`、hot key cache 命中读）**绝不镜像**；镜像端是原生 Redis Cluster 时不支持多 DB，跨 slot 多 key 命令会得到 `CROSSSLOT` |
| 背压与故障隔离 | 每 DB 的队列条数和在途数有上限，所有 DB 共享请求载荷字节预算。读完应答才释放在途名额 | 连续三轮失败排空队列，恢复握手及探测成功前拒绝新镜像。镜像故障只影响镜像交付 |
| 顺序与一致性 | 每个 DB 按镜像入队顺序发送 | 并发 session 或多个 Proxy 的镜像顺序可能与主库执行顺序不同。非确定性操作、条件写和相对 TTL 也会造成差异 |
| 运维与安全 | 静态配置，凭据保留在本地。认证连接通过 `CLIENT INFO` 核对实际 DB，TCP 对端与本机监听及源后端拓扑重叠时禁止投递 | 目标账号需具备相应权限。代理转发、NAT 及双集群循环需由部署方排除。单一 TCP 目标，按需独立配置镜像 TLS |

## RDB 分析与导出

| 能力 | 支持 | 明确不支持或限制 |
| --- | --- | --- |
| RDB Analysis | core 进程内异步分析 RDB，输出进度、summary、big/hot keys、prefix 与 flamegraph | 只分析已有 RDB 文件；不是在线 keyspace 订阅，不替代 `INFO`/stats，不自动生成 RDB；结果可能含 key 名，只经 core `xauth` API 暴露，core 重启后任务消失；默认只保留摘要与 top N，可按任务显式建立临时对比索引 |
| [多组联合分析](rdb_analysis_zh.md) | 按组选取已完成任务，统计前缀、TTL、永久键、大键与最长子元素并导出报告 | 文件可能来自不同时间，手工归属不可验证，显示缺组和截断情况，不保证跨组一致 |
| [历史对比](rdb_analysis_zh.md) | 2 至 16 期总量趋势、首尾两期新增消失及增减排名、跨组移动 | 按 DB 和键名比较，逐键结果要求完整索引，无值内容比对，进程退出后索引消失 |
| [函数库管理](parameters_zh.md#valkey-函数库) | Lua 函数库源码摘要、灰度、回读、回滚和新组首主补齐 | 默认关闭，不通过 Proxy 管理，不清空全部库，不直接写副本，不保证跨组原子更新 |
| [备份归档](backup_zh.md) | 采集已有 RDB，可选定时或手工主动快照、单组 BGSAVE 与 AOF 重写，按需上传 S3 并读回，保存采集拓扑，授权后在新集群空主库预检、恢复、落盘和回读 | 默认关闭。普通快照没有共同停写保证。[协调快照](backup_zh.md#协调快照)需要业务排空后手工发起，可按证据限制隔离恢复。不自动恢复，S3 对象保留期由桶策略管理 |
| Remote fetch | core 从当前集群内 kibikv-server 的固定 export 拉取已有 `dbfilename` 文件后建分析任务，export auth 取自 core 本地持久化配置 | 只接受当前集群模型 中精确匹配的 `server_addr`，不接受任意 URL、path、query 或其他集群的服务节点；不支持远端主动上传、tus、Range、断点续传或从 replication stream 抓 RDB |
| RDB HTTP export | kibikv-server（Valkey 9.2.2）默认关闭；复用监听端口，只接受 `GET /codis/rdb/latest` 与 `X-Codis-RDB-Auth`，只导出 `VALKEY081` 文件头的最新 RDB | 只导出本机当前 `dbfilename` 的已有 RDB，不触发 `SAVE`/`BGSAVE`（需要新快照时由调用方先 `BGSAVE`）、不扫描其他 RDB；可用 HTTPS，不支持客户端指定路径、Range、压缩、文件加密或独立端口；不替代网络隔离、TLS 与外层访问控制；`codis-rdb-export-enabled` 与 `codis-rdb-export-auth` 需重启生效 |
| 导出限速 | `codis-rdb-export-rate-limit` 可运行期调整，0 表示不限速 | 只限制成功响应 body 的写出，多个 export 连接共享同一预算，不承诺 per-client fairness 或并发连接上限；不影响普通 Redis 命令执行线程模型，也不限制普通 reply |

## PITR 与高可用

| 能力 | 支持 | 明确不支持或限制 |
| --- | --- | --- |
| PITR / 数据闪回 | 默认关闭；对当前集群内单台 kibikv-server（Valkey 9.2.2）做 AOF 时间点截断恢复，复用 `aof-timestamp-enabled` 与 `valkey-check-aof --truncate-to-timestamp`，不修改 Valkey C 源码 | 不做跨 group 全局一致性恢复、不做指定 key 子集恢复；不自动开启 AOF 或 `aof-timestamp-enabled`；不做 AOF 保留策略、轮转、备份管理或跨机文件操作；不编排 proxy 只读切换；不在业务协议路径暴露命令；完整任务在本机，组维护标记和有限的操作记录写入 etcd，精度为秒级 |
| PITR 运行前提 | Core 与主库同机、共享 PID 命名空间，AOF 目录可读写。外部进程管理器负责拉起主库 | 配有 Sentinel、存在冲突操作或无法证明停机时拒绝执行。维护状态持续到显式 Remove，见 [恢复流程](pitr_flashback_zh.md) |
| [接管核对](runtime_and_recovery_zh.md) | 保留逐入口下发结果及发布、滚动升级、数据迁移、PITR 的有限操作记录，读取实际路由和主副角色 | 多点采样没有一致快照。持久锁需人工隔离后处理。操作归档不续写任务、不释放维护锁、不恢复本地文件 |
| [计划切换](planned_failover_zh.md) | 可选内核 FAILOVER TO 或 Sentinel COORDINATED，经预检后锁定 slot 并复核复制历史、角色和路由 | 需要停写、健康复制及一致拓扑。无 FORCE，不在响应未知时重放或自动恢复原主库。跨组没有原子切换保证 |
| HA | `kibikv-ha` 针对异常节点再次探测，按正确上游、断链时间和同一复制历史中的偏移量选择候选。[进程停服回执](runtime_and_recovery_zh.md#ha-提升与入口停服)可让 HA 在其余入口完成切换，单纯失联或在线键消失不够。自动提升尚未提交、原复制链完整且所有入口已确认时可保留原主库。已启用 Sentinel 时由 Sentinel 负责选举，[核对主库别名](runtime_and_recovery_zh.md#拓扑变化与确认)有独立时限，进程身份未确认时，若 Sentinel 在同一配置版本下再次报告同一地址，Proxy 最多额外复核两次，也可在 Core 再次下发路由时复核 | 同一 Sentinel 配置版本下，未经核实的不同地址不能视作同一主库的别名。不会自动移除 Proxy、副本或关闭故障实例。异步复制仍可能丢失尚未复制的写入，需要外部隔离原主库并核对数据 |

## 构建与发布

| 能力 | 支持 | 明确不支持或限制 |
| --- | --- | --- |
| 默认构建 | `make` / `make build-all` 产出当前机器可运行的根 `bin/` 产物；`kibikv-server` 只内嵌 Valkey 9.2.2 并启用 `codis-enabled yes` | 不承诺 Linux 性能基线、fork/RDB、复制、部署包装与最终生产切换结论；不承诺跨大版本 RDB/AOF 兼容；透明分片模式不支持 forkless BGSAVE |
| 平台矩阵 | 发布入口按 `darwin/arm64`、`linux/amd64`、`linux/arm64` 等目标生成独立目录，每个目录是一个平台的完整产物集合 | 不保证在任意 host 上交叉构建任意 target，完整产物仍依赖目标平台环境或配置好的 C/cgo toolchain；不是纯 Go cross build，proxy 与 KibiKV Server 仍含 C/cgo 边界 |
| 构建边界 | 构建前检查目标平台与必要工具链，条件不满足直接报错 | 不改变运行期协议、proxy 路由、core 行为或 Valkey 数据格式；不负责 CI 发布流水线、release 包上传或生产部署编排 |
| [部署前离线检查](build_and_release_zh.md#部署前离线检查) | Admin 对单个 Core 或 Proxy 做开发、预发或生产档检查。Ansible 角色和 systemd 示例可选择严格档位。Proxy 仅在注册或发现生效时检查 etcd 连接 | 默认启动不强制启用。只检查提供的本机输入，不能证明网络隔离、真实授权、对端证书匹配、持久卷或备份可恢复性 |

## 内嵌引擎与验证状态

| 项 | 现状 |
| --- | --- |
| 引擎 | Valkey 9.2.2（`extern/valkey-9.2.1/`）：`server_name=valkey`、`valkey_version=9.2.2`，`redis_version` 恒为兼容标识 7.2.4，RDB 文件头 `VALKEY081` |
| 验证状态 | [ENV-05 引擎与 slot 迁移](validation/env05_linux_regression_zh.md#引擎与-slot-迁移)已在 Linux amd64 完成 Valkey 9.2.2 的 A0–A8 共 11 项功能与集成验证。引擎 A6 只验 IO 线程功能共存，30 分钟长稳和性能基线仍待测。9.2.1 见 [ENV-03 历史记录](validation/valkey9_codis_server_zh.md) |
| 专项边界 | [真实迁移路由](validation/env05_linux_regression_zh.md#数据面与迁移)核对 14 条命令、两种转发路径和两个引擎。RedisShake 已验多分片、`PreferReplica`，Sentinel 发现和 diskless EOF 只验证底层读取器。透明分片模式不支持 forkless BGSAVE，Path Hash 字段级 RDB 分析推迟到 P4 |
| 旧引擎 | 内嵌 Redis 8 已停用，仓库已移除对应的源码、构建目标、配置和验证入口。离线 RDB 解析与外部数据迁移能力独立保留。 |

## 智能均衡

[智能均衡](smart_balance_zh.md) 用全量 slot 访问、字节计数、Group 权重和有来源的 RDB 内存估计计算建议。凭据确认后复核并提交已有 slot 动作。保留已有按 slot 数均衡入口，无法推断单个 slot 数据量时只展示建议。slot 迁移调速默认关闭，启用后可按时间窗口和 Proxy 延迟限制整个队列，人工暂停优先。执行效果只核对当前 Core 进程内最近一次确认的智能计划。

## 容量分析

[容量评估](capacity_zh.md) 按主库去重，复用历史样本估算增长和扩缩容缺口。缺测时不推算整体趋势，模拟移除 Group 不会改变现有 slot 归属。

## 统一任务中心

[任务中心](tasks_zh.md) 在单 Core 本地调度读操作和已发布版本的定向补发。RDB、迁移、PITR 和 slot 任务接入状态，控制仍由各模块负责。未确认的操作需人工核对，历史不跨机器自动复制。

## 相关文档

- [architecture_zh.md](architecture_zh.md)：组件职责、状态归属与模块位置。
- [kibikv_acl_zh.md](kibikv_acl_zh.md)：统一 ACL、多账号认证与 db 绑定。
- [pitr_flashback_zh.md](pitr_flashback_zh.md)：PITR 状态机与安全边界。
- [proxy_protocol_extensions_zh.md](proxy_protocol_extensions_zh.md)：proxy 的本地命令与协议扩展。
- [proxy_hot_key_cache_zh.md](proxy_hot_key_cache_zh.md)、[proxy_qps_rate_limit_zh.md](proxy_qps_rate_limit_zh.md)、[proxy_session_auth_bruteforce_zh.md](proxy_session_auth_bruteforce_zh.md)：proxy 缓存、限流与防暴破配置。
- [proxy_mirror_zh.md](proxy_mirror_zh.md)：命令镜像（Mirror）的配置、观测与运维须知；设计稿见 [proxy_mirror_design_zh.md](proxy_mirror_design_zh.md)。
- [rdb_analysis_zh.md](rdb_analysis_zh.md)：RDB Analysis 使用方式与边界。
- [valkey_kibikv_server_zh.md](valkey_kibikv_server_zh.md)：当前引擎（Valkey 9.2.2 KibiKV Server）的配置面、slot 模型与迁移命令。
- [redis8_codis_server_zh.md](redis8_codis_server_zh.md) 保留已停用的内嵌 Redis 8 扩展记录。
- [build_and_release_zh.md](build_and_release_zh.md)：构建、平台矩阵与发布产物。
- [etcd_3_7_release_notes_zh.md](etcd_3_7_release_notes_zh.md)：新线首个采用 etcd 3.7 的版本说明（版本分界、不兼容变更、未适配项）。
