| 能力 | 支持 | 明确不支持或限制 |
| --- | --- | --- |
| 普通 Redis 命令 | `GET`、`SET` 等按键所在 slot 路由，普通客户端可用 RESP2 连接 | 拒绝 `KEYS`、`MIGRATE`、`MOVE`、`PSYNC`、`CONFIG`、`FLUSHDB`、`FLUSHALL` 等命令 |
| Pipeline 顺序 | 稳定主库上，同一会话、身份、协议和 DB 的共享请求按队列执行，包括拆分后发往该主库的子请求 | 不保证副本读到最新写入。慢读或总字节额度耗尽可能断开连接，先核对未确认的写入 |
| 未知扩展 | `proxy_unknown_commands` 可选 `legacy` 兼容转发或 `reject` 严格模式。`proxy_single_key_extensions` 显式登记首参数单键扩展 | 仍按可能写入和 `@UNKNOWN` 处理，不支持多键声明、事务和客户端跟踪。扩展必须已在后端实现 |
| 拆分请求 | 普通会话中的 `MGET`、`MSET`、`DEL`、`EXISTS`、`UNLINK` 可以按键拆分 | 跨分片没有原子性。事务内要求同一迁移单元 |
| 单键与多键命令 | Hash 字段 TTL、GETDEL、DELEX、UNLINK、同 tag 集合与有序集合运算等，支持离线预检 | 默认要求集合运算、STORE 和脚本的声明键（含目标）在同一迁移单元。SORT、SORT_RO 的 BY 和 GET 动态模式要在首个星号前写完整的相同标签 |
| 协议协商 | `resp3_enabled` 支持 HELLO 2/3、原生 RESP3 后端回复、订阅 Push 和本地聚合类型 | 不支持流式帧。普通连接单帧解码预算 64 MiB，默认 RESP2 |
| 客户端缓存 | `client_tracking_enabled` 开启 `CLIENT TRACKING ON/OFF`、`CACHING YES/NO`、`TRACKINGINFO` 和 `GETREDIR`，支持 OPTIN、OPTOUT、NOLOOP，BCAST 与 PREFIX 另需 `client_tracking_bcast_enabled` | 仅 RESP3 同连接失效推送。无 REDIRECT，不与事务、订阅或阻塞读取混用，连接中断须清空客户端缓存 |
| 同迁移单元事务 | `transactions_enabled` 支持 WATCH、UNWATCH、MULTI、DISCARD、条件及普通 EXEC，按当前用户和 DB 由主库执行 | 不支持跨单元事务。绑定变更后不重连或重放。运行时子命令错误不回滚其他子命令 |
| 发布订阅 | `pubsub_enabled` 支持普通、模式与分片频道订阅、发布、各主库 PUBSUB 查询 | 不按 DB 隔离，不持久化或补发。拓扑变化后需重订，频道权限由后端实际账号决定 |
| 复制与落盘确认 | `wait_enabled`、`waitaof_enabled` 按主库保留当前会话写连接。多主库同时等待，各项取最小确认数 | 无保留写入、原连接失效或所写 slot 实际变更时拒绝确认。事务内不支持，没有跨组原子性 |
| 会话重置与解除阻塞 | `session_reset_enabled` 允许用 RESET 清理会话，`client_unblock_enabled` 配合 CLIENT 扩展和阻塞或等待开关，允许 `CLIENT UNBLOCK id [TIMEOUT\|ERROR]` 解除同 Proxy 的独享阻塞操作 | 仅支持本机活动等待。重置保留 ID 和 SDK 信息，需重新认证 |
| 阻塞命令 | `blocking_commands_enabled` 支持同迁移单元的 List、ZSet、Stream 阻塞操作，独占主库连接 | 默认关闭。slot 迁移或主库切换会撤销等待，结果不确定时不重放 |
| 独享连接 | 进程、账号及后端三级配额，空闲回收、会话诊断及路由和 ACL 变化撤销 | 不复用带状态的套接字，不提供跨进程全局配额，断连后不重放已发操作 |
| 跨 slot 运算 | `cross_slot_sets_enabled`、`cross_slot_zsets_enabled` 分别开启集合、有序集合的交并差与交集基数。`cross_slot_lcs_enabled` 开启短字符串 LCS，`cross_slot_touch_enabled` 开启分组 TOUCH | 仅稳定主库。受键数、主库数、结果数、内存、并发与超时限制，无跨 slot 快照。跨 slot STORE、SMOVE 仍拒绝。TOUCH 失败时部分访问时间可能已更新 |
| 排序与地理写入 | SORT STORE、GEORADIUS 和 GEORADIUSBYMEMBER 的 STORE、STOREDIST 校验并失效目标键 | 目标须与源键同一迁移单元。SORT_RO 只读。拒绝多个写入目标 |
| 迁移批量恢复 | SLOTSRESTORE 校验每组键、TTL 与载荷的三元组结构，按稳定主库执行 | 所有键须在同一物理 slot，不受 RESTORE 开关控制。限可信工具使用 |
| 同标签写入及恢复 | `same_tag_writes_enabled` 支持 RENAME、RENAMENX、MSETNX、MSETEX、BITOP，同一迁移单元由主库整条执行。`restore_enabled` 允许单键 RESTORE，REPLACE 还需 `restore_replace_enabled` | 仅稳定 slot。拒绝同 slot 不同 tag，不跨分片拆写，不镜像恢复载荷，不自动重放 |
| 已安装函数 | `function_read_enabled` 允许 FCALL_RO 与 FUNCTION LIST / STATS。`function_call_enabled` 同时允许这些操作和可写的 FCALL | 只访问稳定主库。Proxy 不安装、修复、镜像或重放。Core 可另行发布和核对源码摘要，主库切换或扩容后应复查 |
| 脚本缓存 | `script_exists_enabled` 允许 SCRIPT EXISTS。`script_load_enabled` 同时允许 EXISTS 与 SCRIPT LOAD，向全部持有 slot 的主库加载并核对 SHA1 | 部分加载失败时，等路由稳定后再用 EXISTS 逐项核对，只有所有持有 slot 的主库均命中才返回 1。副本、镜像和切换后的新主库不保证覆盖 |
| `OBJECT`、`TIME`、`MEMORY`、`RANDOMKEY` | `object_enabled` 允许对象属性查询，`proxy_time_enabled` 返回当前 Proxy 主机的时间，`memory_extensions_enabled` 开启内存扩展查询，`global_randomkey_enabled` 开启当前 DB 加权抽样 | 内存汇总含所有 DB，DOCTOR 需指定主库，不开放 PURGE。抽样需稳定拓扑和 SLOTSINFO，返回前核验键归属及权限 |
| `INFO AGGREGATE` | 可选 `global_info_enabled`，汇总主库连接、内存、运行计数与当前 DB 物理键空间 | 指标按白名单输出，不提供跨节点快照。旧的无参及按地址查询保持原样 |
| `DBSIZE` | 可选 `global_dbsize_enabled`，按主库和 slot 归属汇总当前 DB 的键数 | 全部 slot 须稳定，依赖 SLOTSINFO。无跨分片快照，部分失败不返回总数 |
| `SCAN` | 可选 `global_scan_enabled`，按稳定主库逐 slot 读取，支持 MATCH、COUNT、TYPE。共享身份的固定标签或字面量匹配可限定为单 slot | 游标仅在同一进程、账号和 DB 中有效，拓扑变化需重扫。没有快照隔离或去重保证。空页要继续读取，直到游标回到 0 |
| `CLUSTER NODES` | 默认关闭。`cluster_nodes_compat = "self"` 只返回当前 Proxy，`"all"` 从 etcd 的 `/codis3/{product}/online-proxies` 轮询已注册在线 Proxy（需 `etcd_register_online = true`）并均分逻辑 slot `0-16383` | 仅用于 Cluster 客户端初始化。不实现 Redis Cluster 路由、重定向、故障转移、集群总线或 Jodis，也不做 Proxy 间探活。`0-16383` 不改变 1024 个 slot 的真实路由 |
| 客户端发现 | `cluster_discovery_enabled` 在 self 或 all 下提供 SLOTS、INFO、KEYSLOT、SHARDS 及 READONLY/READWRITE 握手。`sentinel_discovery_enabled` 可单独提供集群名到当前 Proxy 地址的查询 | 均默认关闭。仅发布逻辑视图，不反映后端健康、主库与副本之间的复制或选主状态，不更改实际读路由 |
| 命令发现 | `COMMAND`、INFO、LIST、DOCS 和 COUNT 按代理开关、子命令范围返回，GETKEYS 和 GETKEYSANDFLAGS 校验目标 | 每次实际执行仍须满足 ACL、动态策略和路由限制。自定义扩展不在目录中 |
| `CLIENT` 命令族 | `CLIENT LIST` 返回当前 Proxy 实例的活动连接，`CLIENT INFO` 返回当前 session 的单行信息及实际 DB，`client_extensions_enabled` 允许 ID、SETNAME、GETNAME 和 SETINFO，精确 KILL 另需 `client_kill_enabled` | 批量 KILL 须额外启用 `client_kill_filter_enabled`，始终跳过自身。控制台终止独立授权，全部扩展默认关闭 |
| Stream | 单 key Stream 命令、`XGROUP`/`XINFO` 容器命令、非阻塞 `XREAD`/`XREADGROUP`（所有 stream key 共享同一 hash tag 或同一个 key） | `XGROUP HELP`/`XINFO HELP`、跨 hash tag multi-stream、未知子命令由 Proxy 拒绝。不含 Vector Set 与 RedisJSON/RedisBloom/RedisTimeSeries/RediSearch 等模块能力 |
