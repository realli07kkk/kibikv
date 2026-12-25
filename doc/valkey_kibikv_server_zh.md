# KibiKV Server（内嵌 Valkey 9.2.2）

`make kibikv-server` 使用定制 Valkey 9.2.2 构建 `bin/kibikv-server`。启用 `codis-enabled yes` 后，引擎沿用 Codis 的 1024 个 slot 的分片协议。以下配置名、错误文本和 C 标识符与实际引擎保持一致。详见[改名兼容约定](kibikv_rename_migration_zh.md)。

**隔离演练专用**　`kibikv-control-grant` 默认关闭，只允许启动时指定绝对路径并同时启用 Codis、私有 Unix 套接字。启用后 INFO 显示 `kibikv_control_protocol:1`。旧管理、迁移、角色和配置写被限制。专用 ACL 身份 `kibikv-fence` 通过本机连接单独提交升主，执行点验证短期许可、进程、连接、复制历史、偏移和断链窗口后消费，事务预先整体拒绝。私有目录必须由可信执行者独占。此协议不能代替原主库业务隔离。既有 Linux 验收不涵盖它。见[隔离演练](managed_core_zh.md#第三阶段数据面高可用)。

来源：决策与不变量见 [Valkey 9.2 实施契约](valkey9_codis_server_contract_zh.md)（D1–D15、§4、§7、附录 A/B），实际落地与偏差见 [实施记录](valkey9_implementation_record_zh.md)。Redis 8 内嵌引擎已停用，原有实现见[历史文档](redis8_codis_server_zh.md)。

**Valkey 9.2.2 已在 Linux amd64 完成 A0–A8 功能与集成验证。** 2026-12-23 [ENV-05 引擎与 slot 迁移](validation/env05_linux_regression_zh.md#引擎与-slot-迁移)的 11 项用例全部通过。引擎 A6 只核对 IO 线程功能共存，未做长稳和性能测试。9.2.1 见[历史记录](validation/valkey9_codis_server_zh.md)。

## 概览

| 项 | 值 |
|---|---|
| 内核 | Valkey tag `9.2.2` / `c949477343c6fcdd984530d905f8b73f35951da8` |
| 源码 | `extern/valkey-9.2.1/`（保留原导入路径，已合入 9.2.1 → 9.2.2 全部上游增量，包含继承的 Codis 分片补丁） |
| 二进制 | `bin/kibikv-server`（上游 `valkey-server`），helper 为 `bin/valkey-cli`、`valkey-benchmark`、`valkey-sentinel`、`valkey-check-aof`、`valkey-check-rdb` |
| 随包配置 | `config/valkey.conf`（由 `extern/valkey-9.2.1/valkey.conf` 注入 `codis-enabled yes` 与两个空迁移认证项生成）、`config/sentinel.conf`（由上游 `sentinel.conf` 生成） |
| 引擎标识 | `INFO server` 的 `server_name:valkey`、`valkey_version:9.2.2`（`src/server.c`） |
| `redis_version` | 恒为 `7.2.4`（`src/version.h` 的兼容标识，永不超 7.2.x），**不能**当引擎版本使用 |
| RDB | 版本 81、魔数 `VALKEY`（`src/rdb.h`）；文件头 9 字节 `VALKEY081`；DUMP/RESTORE payload 版本 81 |
| 许可证 | `extern/valkey-9.2.1/COPYING`（BSD-3）与 `LICENSES/` 原样保留；KibiKV 自有代码沿用 MIT |

- 单引擎：`make kibikv-server` 只产出 Valkey 9.2.2 内核，不与 Redis 8 双跑。Redis 8.6.3 写 v13 / `REDIS0013`，Valkey 9.2 写 v81 / `VALKEY081`，DUMP payload 版本也互不相同，因此**跨引擎 slot 迁移、互为主从、RDB 互读均不可行**（契约 §1.2）。
- 准入：core 的 `GroupAddServer` 同时校验 `server_name == valkey` 与 `SLOTSINFO` 能力，裸 Valkey 与旧 Redis 8 `codis-server` 都会被拒绝；slot 迁移发起前再校验一次（D12）。
- 行为契约不变：命令名、arity、flags、返回数组格式、1024 slot 模型、tag 索引语义、RDB 导出入口、线程约束保持 [附录 A](valkey9_codis_server_contract_zh.md#附录-a行为契约不变量切换后不得改变) 的不变量；变的是承载它们的 Valkey API（例如 `redisDb` → `serverDb`、`robj` 内嵌 key/expire、`ConnectionType` 出站连接）。

## 版本差异与严格准入

[Core 准入](../pkg/topom/topom_valkey_check.go)继续执行 D12 的身份与 slot 检查。可选 `valkey_strict_admission_enabled` 默认关闭，`valkey_admission_databases` 默认 16，需与部署的 Server 和 Proxy 核对。严格模式对主库和副本加组、slot 迁移源与目标生效，检查在管理锁外执行。首次 slot 迁移和加组强制访问节点，后续执行器可复用 60 秒内匹配进程 run_id 及严格配置的成功判定。失败或观测到断线时作废。不会自动移除已登记节点。

[能力检查](../pkg/topom/engine_capabilities.go)要求 valkey_version 为 9.2.2，进程标识有效、未处于加载状态，透明分片已开、原生 Cluster 和 forkless 已关，DB 数符合期望。对照[内嵌命令清单](../pkg/proxy/command_manifest.go)排除两个代理扩展和 26 个 Sentinel 专用项，批量执行 `COMMAND INFO` 逐项核对 450 个数据节点命令及子命令的名称和 arity。`COMMAND LIST` 可能在命令改名后仍报告原名，因此只在巡检时用来统计额外项。还会读取 CONFIG INFO、CONFIG GET，要求[参数中心](parameters_zh.md#valkey-在线参数)的 38 个设置可以识别和读回。动态设置允许灰度取值。没有执行写命令或验证业务账号所有 ACL。

[检查接口](../pkg/topom/engine_capabilities_api.go)为 `GET /api/topom/group/capabilities/{xauth}?group=0&offset=0`，分权时限制 DBA、Admin 或签名管理 CLI。只解析登记节点，group 为 0 时检查全部，组内以拓扑中的主库对照，跨组以首个非空组的拓扑中的主库对照。按组号和成员序号分页，下一页传 next 为 offset 和上页 topology。每页最多展示 32 个节点，翻页重读对照主库，单次最多并发 4 个节点，总预算 8 秒。分页检查拓扑变化，不冻结配置或服务器进程。

静态基线差异列为 incompatible，节点未连通或 INFO 失败为 unavailable。命令标志、键位置、ACL 分类、key_specs 等元数据签名及受管设置与对照库的差异列为 different，单独的对照差异不阻止准入。签名只在内存比较，报告只输出已知的命令或参数名。缺失对照时不可推断全集群一致。升级前先检查命令契约、参数范围和版本头，重新验证后再切换严格基线。操作见[节点兼容性](../site/content/docs/operations/server.md#检查内核兼容性)。

## 配置面

透明分片模式只有六个 `codis-*` 配置项，名称与语义与 Redis 8 期完全一致（`src/config.c` 的六个配置项定义）：

| 配置 | 类型 / flags | 默认 | 语义 |
|---|---|---|---|
| `codis-enabled` | bool，`IMMUTABLE_CONFIG` | `no` | 进入 1024 个 slot 模式；随包 `config/valkey.conf` 写为 `yes` |
| `codis-migration-auth-user` | string，`MODIFIABLE_CONFIG \| SENSITIVE_CONFIG`，`EMPTY_STRING_IS_NULL` | 空 | 迁移连接使用的 ACL 用户 |
| `codis-migration-auth-pass` | string，同上 | 空 | 迁移连接使用的密码；两项为空时回退到 `requirepass` |
| `codis-rdb-export-enabled` | bool，`IMMUTABLE_CONFIG` | `no` | 打开 RDB HTTP 导出入口 |
| `codis-rdb-export-auth` | string，`IMMUTABLE_CONFIG \| SENSITIVE_CONFIG`，`EMPTY_STRING_IS_NULL` | 空 | `X-Codis-RDB-Auth` 密钥；enabled 为 `yes` 而 auth 为空时启动失败 |
| `codis-rdb-export-rate-limit` | size_t，`MODIFIABLE_CONFIG`，`MEMORY_CONFIG`，0..`LONG_MAX` | `0` | 导出 body 全局限速，0 不限速；`applyCodisRdbExportRateLimit()`（`src/config.c`）在 `CONFIG SET` 时重算令牌桶并恢复在途导出 |

- immutable / apply：`codis-enabled`、`codis-rdb-export-enabled`、`codis-rdb-export-auth` 是启动开关，`CONFIG SET` 报 `can't set immutable config`，改动需重启；`codis-migration-auth-*` 与 `codis-rdb-export-rate-limit` 可运行期调整，后者即时生效。
- 互斥与前置校验都在 `loadServerConfigFromString()`（`src/config.c`）：`codis-enabled yes` 与 `cluster-enabled yes` 同时出现报 `codis-enabled and cluster-enabled are mutually exclusive`；`codis-rdb-export-enabled yes` 而 auth 为空报 `codis-rdb-export-auth must be set when codis-rdb-export-enabled is yes`。
- **透明分片模式拒绝 forkless infrastructure**：`codis-enabled yes` 时设置 `forkless-infrastructure-enabled yes`（或 `forkless-policy prefer-forkless`）会以 `forkless-infrastructure-enabled is not supported when codis-enabled is yes` 在配置加载阶段 FATAL 退出（`src/config.c`）。原因是 `src/bgiteration.c` 的 `fullScanIteratorHasPassedItem` 只按 cluster slot 取桶，透明分片模式会把所有 key 当 0 号桶，并发写入时可能产出错误快照；修正该判定（`cluster_enabled || codis_enabled`）后才能放开。
- `CONFIG REWRITE` 与空认证项：非默认值（如 `codis-rdb-export-rate-limit`）会保留；`codis-migration-auth-user ""` / `-pass ""` 这类**空值行会被 rewrite 删除**——这是 `EMPTY_STRING_IS_NULL` 的既有语义，在 Redis 8.6.3 二进制上并排复现结果相同。验收口径是"非默认值保留、空认证值重载后语义一致"，不是"空值行仍在文件里"。
- `databases`：透明分片模式不把 DB 数量固定为 1，`SELECT <db>` 与多 DB 语义保持原样；所有按 DB 编号索引的缓存（迁移 client、围栏队列）都在 `initServer()` 里 `server.db` 分配之后按 `server.dbnum` 创建。

不做什么：

- 不启用 Valkey Cluster：没有 cluster bus、gossip、`MOVED`/`ASK`，不暴露 cluster-only 命令语义。
- 不改变持久化格式语义，也不把 KibiKV 变成通用代理；透明分片模式只影响 slot 维度、KibiKV 命令与其辅助索引。
- 不随包开启上游新增运维能力：`extended-redis-compatibility`、`repl-compression`、`repl-throttling-enabled`、`hotkeys-*`、`priority-*` 保持上游默认；随包 `valkey.conf` 使用 Valkey 原生配置名（`commandlog-*`、`primaryauth`/`primaryuser`），不写 Redis 别名（D11）。

## slot 模型

透明分片模式固定 1024 slot，与 Valkey Cluster 的 CRC16/16384 是两套独立空间。

- 常量 `CODIS_SLOT_MASK_BITS`（10）、`CODIS_SLOTS`、`CODIS_SLOT_MASK`（`0x3ff`）与 `codisHashInfoForKey()` / `codisHashSlot()` 都在 `src/server.h:3885-3924`。
- slot → 桶下标集中在 `getKVStoreIndexForKey()`（`src/db.c`）与 `getKVStoreIndexUsingCachedSlot()`（`src/db.c`）：透明分片模式直接返回 CRC32 slot，cluster 模式仍走 `keyHashSlot()`；后者在 透明分片模式下没有"客户端缓存 slot"（`c->slot` 是 cluster-only 字段），每次按键计算。
- keyspace：`serverDb.keys` / `serverDb.expires` 是 `kvstore`，透明分片模式以 `slot_count_bits = 10` 加 `KVSTORE_FREE_EMPTY_HASHTABLES` 创建（`createDatabase()` `src/server.c`，tempDb 同样由此创建），per-slot dict 就是主 keyspace。不存在额外的 `hash_slots[1024]` 平行索引。
- 异步 flush 的复用点：`emptyDbAsync()`（`src/lazyfree.c`）用同样的 bits 建库并换入新索引；`dbExpandGeneric()` 在 透明分片模式按 `db_size / 1024` 扩容（`src/db.c`），否则 RDB 加载会预分配 1024 个超大 hashtable。
- tag 规则：key 中第一个 `{...}` 子串是 hash tag，`{}` 空 tag 也算 tag，`{a` 这类不闭合的不算；对 tag 或整 key 做 IEEE CRC32 再 `& 0x3ff`。与 Go 侧 `pkg/proxy/mapper.go` 的 `Hash()`（`crc32.ChecksumIEEE(hashTagOrKey(key)) % 1024`）等价，CRC32 表在 `src/slots.c`（Valkey 无 `crc32.c`）。
- `SLOTSHASHKEY` ↔ Go `Hash()` 对拍 1000 个 key（plain / `{tag}:x` / `{}` / 多 tag / unicode / 长 key）已有 [ENV-03 历史记录](validation/valkey9_codis_server_zh.md)。[ENV-05 A1](validation/env05_linux_regression_zh.md#引擎与-slot-迁移)再次核对了 1000 个键的 slot 编号，并验收 SWAPDB、重载和复制后的标签索引。

| 模式 | `slot_count_bits` | slot 空间 | slot 计算 |
|---|---:|---:|---|
| standalone | 0 | 无 slot 分区 | 不适用 |
| `cluster-enabled yes` | 14 | 16384 | CRC16（Valkey Cluster） |
| `codis-enabled yes` | 10 | 1024 | CRC32 & 0x3ff |

## Tag 索引

`SLOTSMGRTTAGONE` / `SLOTSMGRTTAGSLOT`（及 `-ASYNC` 变体）要按 hash tag 找出同组 key，而 `kvstore` 只提供 slot 维度视图，因此 透明分片模式在 DB 上补了一个可丢弃的辅助索引。

- `serverDb.codis_tagged_keys`（`src/server.h:1028`）是 fbtree 支撑的 `OrderedIndex`，只记录带 `{...}` tag 的 key；score 是**完整 CRC32**（double 承载 32 位，精确），element 是索引自持的 key sds 副本。
- Valkey 9.2 已无 `zskiplist`（zset 也改为 `OrderedIndex`），因此 Redis 8 的 zskiplist 换成了 `OrderedIndex` + 新增的 `orderedIndexSeekToScoreAndElement()`（`src/ordered_index.c`）：同一个 tag 的所有 key 共享 score，按 (score, element) 一次下降精确定位（`codisTagIndexFind()` `src/slots.c`），避免 Redis 8 分数段 seek 后线性走同 tag 键。实测 20000 个同 tag 键的插入/删除从 0.695s/0.248s 降到 0.027s/0.021s。
- 挂点（都只经 helper，不直接操作结构）：`dbAddInternal()` 新增 key（`src/db.c`）、`dbAddRDBLoad`（RDB 载入单 key）、`dbGenericDeleteWithDictIndex()`（`src/db.c`，sync/async/expire/evict 全部经此）、`emptyData()` 同步分支 reset（`src/db.c`）、`emptyDbAsync()` 换入新索引并把旧索引交给 lazy-free BIO（`src/lazyfree.c`，释放见 `src/lazyfree.c`）、RDB 加载完成后 `codisTagIndexRebuild()`（`src/rdb.c`，覆盖启动、`DEBUG RELOAD` 与复制 tempDb）。**覆盖写（`dbSetValue`）不挂点**：key 名不变，索引以 key 名为准。
- 索引随 keyspace 一起交换：全量同步先加载到 tempDb，在 `swapMainDbWithTempDb()`（`src/db.c`）里与 `keys` / `expires` 一起字段级交换，tempDb 在交换前已重建；`SWAPDB` 走 `dbSwapDatabases()`（`src/db.c`，`swapdbCommand()` `src/db.c`），同样交换两个 DB 的 `codis_tagged_keys`。
- `discardTempDb()`（`src/db.c`）：先 `emptyDbStructure(async)` 让旧索引随旧 keyspace 交给 BIO，再释放新索引并置 NULL，覆盖"全量同步成功后丢弃旧 DB"与"加载失败销毁 tempDb"两条路径，无双重释放。
- 一致性检查：`SLOTSCHECK`（`src/slots.c`）同时校验 slot keyspace 与 tag 索引，违例时报 `codis tag index check failed: …`；`DEBUG CODIS-TAGINDEX-ASSERT`（`src/debug.c`）全量扫描当前 DB，通过时回 `OK keys=<N> tagged=<M> slots_used=<K>`，包含"每个 key 所在 dict index 等于其 KibiKV slot"的桶位校验。该 DEBUG 子命令需要 `enable-debug-command yes`（或 `local`）才能执行；非 透明分片模式返回 `ERR codis mode is not enabled`（`src/slots.c`）。

不做什么：

- 不重建 `hash_slots[1024]` 平行 slot 索引：主 keyspace 已按 slot 分区，再维护同维度索引会引入双写一致性负担。
- 不把 tag 索引做成持久化状态（不写 RDB/AOF），也不在增量 hook 上假设"会补齐"：全量重建是权威修复点。

## 命令

25 条 KibiKV 命令通过 command JSON 注册，源文件是 `extern/valkey-9.2.1/src/commands/slots*.json`（11 个同步 + 14 个异步）；`commands.def` 由 `python3 utils/generate-command-code.py` 在 `make kibikv-server` 时再生（`src/Makefile:833-835`），不手改。生成器强制 flag 与 ACL 类别一致（`WRITE`⇔`@write`、`READONLY`⇒`@read`、`FAST`⇔`@fast`，否则 `@slow`），所以 JSON 的 `acl_categories` 相对 Redis 8 补了 `READ`/`WRITE`/`FAST`/`SLOW`；名称、arity、flags、`key_specs`、reply schema 不变。

实现位置：同步家族在 `extern/valkey-9.2.1/src/slots.c`，异步家族在 `extern/valkey-9.2.1/src/slots_async.c`。

| 命令 | arity | 函数 | 家族 |
|---|---:|---|---|
| `SLOTSCHECK` | 1 | `slotscheckCommand`（`slots.c`） | 同步：一致性检查 |
| `SLOTSDEL` | -2 | `slotsdelCommand`（`slots.c`） | 同步：按 slot 删除 |
| `SLOTSHASHKEY` | -1 | `slotshashkeyCommand`（`slots.c`） | 同步：slot 查询 |
| `SLOTSINFO` | -1 | `slotsinfoCommand`（`slots.c`） | 同步：slot 查询 |
| `SLOTSSCAN` | -3 | `slotsscanCommand`（`slots.c`） | 同步：slot 查询 |
| `SLOTSMGRTONE` | 5 | `slotsmgrtoneCommand`（`slots.c`） | 同步迁移 |
| `SLOTSMGRTSLOT` | 5 | `slotsmgrtslotCommand`（`slots.c`） | 同步迁移 |
| `SLOTSMGRTTAGONE` | 5 | `slotsmgrttagoneCommand`（`slots.c`） | 同步迁移 |
| `SLOTSMGRTTAGSLOT` | 5 | `slotsmgrttagslotCommand`（`slots.c`） | 同步迁移 |
| `SLOTSMGRT-EXEC-WRAPPER` | -3 | `slotsmgrtExecWrapperCommand`（`slots.c`） | 同步：迁移中写拦截 |
| `SLOTSRESTORE` | -4 | `slotsrestoreCommand`（`slots.c`） | 同步：fragment restore |
| `SLOTSMGRTONE-ASYNC` | -7 | `slotsmgrtOneAsyncCommand`（`slots_async.c`） | 异步迁移 |
| `SLOTSMGRTTAGONE-ASYNC` | -7 | `slotsmgrtTagOneAsyncCommand`（`slots_async.c`） | 异步迁移 |
| `SLOTSMGRTSLOT-ASYNC` | 8 | `slotsmgrtSlotAsyncCommand`（`slots_async.c`） | 异步迁移 |
| `SLOTSMGRTTAGSLOT-ASYNC` | 8 | `slotsmgrtTagSlotAsyncCommand`（`slots_async.c`） | 异步迁移 |
| `SLOTSMGRTONE-ASYNC-DUMP` | -4 | `slotsmgrtOneAsyncDumpCommand`（`slots_async.c`） | 异步：离线报文 |
| `SLOTSMGRTTAGONE-ASYNC-DUMP` | -4 | `slotsmgrtTagOneAsyncDumpCommand`（`slots_async.c`） | 异步：离线报文 |
| `SLOTSRESTORE-ASYNC` | -2 | `slotsrestoreAsyncCommand`（`slots_async.c`） | 目标侧恢复 |
| `SLOTSRESTORE-ASYNC-AUTH` | 2 | `slotsrestoreAsyncAuthCommand`（`slots_async.c`） | 目标侧握手 |
| `SLOTSRESTORE-ASYNC-AUTH2` | 3 | `slotsrestoreAsyncAuth2Command`（`slots_async.c`） | 目标侧握手 |
| `SLOTSRESTORE-ASYNC-SELECT` | 2 | `slotsrestoreAsyncSelectCommand`（`slots_async.c`） | 目标侧握手 |
| `SLOTSRESTORE-ASYNC-ACK` | 3 | `slotsrestoreAsyncAckCommand`（`slots_async.c`） | 目标侧 ACK |
| `SLOTSMGRT-ASYNC-STATUS` | 1 | `slotsmgrtAsyncStatusCommand`（`slots_async.c`） | 异步：观测 |
| `SLOTSMGRT-ASYNC-FENCE` | 1 | `slotsmgrtAsyncFenceCommand`（`slots_async.c`） | 异步：批次边界 |
| `SLOTSMGRT-ASYNC-CANCEL` | 1 | `slotsmgrtAsyncCancelCommand`（`slots_async.c`） | 异步：释放缓存的迁移连接 |

- **standalone（`codis-enabled no`）下的守卫**：22 条命令显式回 `ERR codis mode is disabled`——`SLOTSINFO`、`SLOTSSCAN`、`SLOTSDEL`、`SLOTSCHECK`，同步迁移 4 条（`SLOTSMGRTSLOT`/`TAGSLOT`/`ONE`/`TAGONE`），以及 14 条异步家族命令。守卫的作用是避免用 slot 号去索引 standalone 的单 hashtable。三个例外：`SLOTSHASHKEY` 始终可用（纯 CRC32 计算，不碰 per-slot dict）；`SLOTSRESTORE` 与 `SLOTSMGRT-EXEC-WRAPPER` 只用普通 KV API，在 standalone 下按普通读写执行（wrapper 的 status `1` 依赖迁移状态，standalone 恒为 0）。
- 错误一律 Redis error reply，不新增非标准 envelope；slot 命令作用于当前 `SELECT` 后的 DB；Go 侧（`pkg/utils/redis/client.go`、`pkg/topom/topom_slots.go`）按原格式逐字解析，因此返回数组形状保持 Redis 8 期不变。
- 服务端没有 `PHPATHEXPIRE`；Path Hash 的写入命令是 `PHSET key path FIELDS n f v …`（见"与 Redis 8 版本的差异"）。

## 同步迁移

```text
SLOTSHASHKEY key [key ...]                   -> array<int>，每项 0..1023
SLOTSINFO [start] [count]                    -> array<array<int,int>>，仅非空 slot 的 [slot, key_count]
SLOTSSCAN slot cursor [COUNT n]              -> [next_cursor, [key ...]]
SLOTSDEL slot [slot ...]                     -> array<array<int,int>>，删除后各 slot 的 [slot, key_count]
SLOTSCHECK                                  -> +OK，或一致性 error
SLOTSMGRTSLOT host port timeout slot         -> [migrated_count, remaining_count]
SLOTSMGRTTAGSLOT host port timeout slot      -> [migrated_count, remaining_count]
SLOTSMGRTONE host port timeout key           -> migrated_count（0 或 1）
SLOTSMGRTTAGONE host port timeout key        -> migrated_count（同 tag 组内迁移的 key 数）
SLOTSMGRT-EXEC-WRAPPER key command [arg ...] -> [status, <command 的原始回复>]
SLOTSRESTORE key ttlms serialized-value [...] -> +OK
```

- 一次一个 key：`SLOTSMGRTSLOT` 返回 `[本次迁移的 key 数, 该 slot 剩余 key 数]`，`SLOTSMGRTONE` 返回 0 或 1；proxy 反复调用 `SLOTSMGRTSLOT` 直到剩余数为 0。`SLOTSMGRTTAGONE` / `SLOTSMGRTTAGSLOT` 以第一个参数定位 hash tag，把同组 key 一起迁移（无 tag 时退化为单 key），整组是全有或全无。
- 出站连接按 `host:port` 缓存：`codisSlotsmgrtGetSocket()`（`src/slots.c`）经 `connBlockingConnect` / `connSyncWrite` / `connSyncReadLine`（`connection` API，D7），缓存 dict 与惰性 TTL 清理都在 `slots.c` 内，`slotsmgrt_cleanup()`（`src/slots.c`）由 `serverCron` 每秒调用；socket 记录 db 与 `authorized` 位，AUTH 在未认证时发送，认证凭据回退 `requirepass`。
- **握手分步**：`codisSlotsmgrt()`（`src/slots.c`）用 `codisSlotsmgrtRoundTrip()`（`src/slots.c`）先写 AUTH 并读回复、再写 SELECT 并读回复，两步都是 `+OK` 后才发 `SLOTSRESTORE` payload；`pfd->db` 只在 SELECT `+OK` 后记录。这样目标拒绝 SELECT 时不会把恢复落到旧 DB。
- **仅 `+OK` 后删源**：payload 的回复是 `+OK` 时才调用 `codisSlotsmgrtRemoveKeys()`，用 `dbSyncDelete` 删除并把删除传播为一条确定性 `DEL`（`alsoPropagate` + `preventCommandPropagation`，`src/slots.c`），副本与 AOF 都不会重放 `SLOTSMGRT*` 原命令。
- 错误文案：目标拒连或超时报 `-IOERR error or timeout writing to target` / `-IOERR error or timeout reading from target`（Valkey 的 `connBlockingConnect` 在首次写时才报错，与上游 `MIGRATE` 一致）；握手失败报 `error on slotsrestore, auth failed` / `select failed` / `migration failed`。任何失败都关闭对应缓存 socket 并返回错误，**不删源端数据**。
- slot 迁移时，空字符串 key 仍进入转发流程。半异步模式按整组 tag 判断归属，首个 key 缺失时还要检查源端同 tag 的现存 key 和待确认记录。已删除或已过期的待确认键也保留组归属。
- [Core slot 迁移执行器](../pkg/topom/topom_action.go)在准备和续跑时要求有效目标主库。仅未分配的 slot 允许缺少源组。搬迁前拒绝两端地址相同或已知 `run_id` 相同的任务。`finished` 补发只依赖目标主库。单轮内复用源连接，暂停或拓扑变化使执行器退出后，从 DB 0 重新扫描。两种 slot 迁移方式均核对 `SELECT` 的 OK、两个非负批次计数和 `INFO keyspace` 中的 Keyspace 分区、DB 号与键数，保留 `keys=0` 行。异常时不按空库收尾。回归见[多库 slot 迁移与恢复](../pkg/topom/migration_recovery_test.go)。
- 目标主库切换后，如果源端要求重试原目标，Core 持久化 `action.blocked`（slot 编号、DB、当前目标和错误）与 `action.original_target`，跳过该 slot 并继续调度其它 slot。先核对两端数据、复制历史以及原地址对应的实例。只有安全恢复原目标后才允许继续重试，不能直接向新主库补删。旧源端未返回原地址时，人工核对并恢复原目标后，通过 `--slot-action --disabled=1` 暂停、再以 `--slot-action --disabled=0` 启用，触发一次复查。源端保护仍然有效。
- `SLOTSMGRT-EXEC-WRAPPER` 返回 `[status, reply]`。`-1` 表示命令或权限检查失败，`0` 表示可转发给目标端，`1` 表示写入命中迁移围栏，`2` 表示已在源端执行。由内层命令决定传播内容，`SPOP` 和脚本产生的实际写入只传播一次。

### `SLOTSRESTORE` 的批量 TTL 与传播顺序

- 一条命令可带多个 `key ttl payload` 三元组；写入前**逐项**校验：TTL 非整数/负数报错，超过 `LLONG_MAX - now` 报 `invalid expire time in 'slotsrestore' command`（`src/slots.c`），payload 校验失败报 `dump payload version or checksum are wrong`——任何一项不合格都不会留下半批。
- 绝对过期时间在写入前算一次（`now + ttl`），已过期项不创建、其陈旧副本删除并传播 `DEL`；重复 key 先删后写。
- 传播顺序：`codisSlotsrestorePropagate()`（逐项 `codisSlotsrestorePropagateItem()`，`src/slots.c`）先传播 `SLOTSRESTORE (ttl 0)`，再**同批按每个三元组的顺序**追加绝对 `PEXPIREAT`（已过期项按原位置传播 `DEL`）。这样副本与 AOF 重放不会把前一项的过期时间套到后一项写入的值上，也不会重启相对 TTL。
- payload 是单个对象的 RDB 序列化片段（与 `DUMP`/`RESTORE` 同编码，版本 81）；目标端按 payload 的实际类型反序列化，声明类型校验只存在于异步变体（`SLOTSRESTORE-ASYNC <type>`）。

## 异步迁移

```text
SLOTSMGRTSLOT-ASYNC host port timeout maxbulks maxbytes slot numkeys     -> [migrated_count, remaining_count]
SLOTSMGRTTAGSLOT-ASYNC host port timeout maxbulks maxbytes slot numkeys  -> [migrated_count, remaining_count]
SLOTSMGRTONE-ASYNC host port timeout maxbulks maxbytes key [key ...]     -> migrated_count
SLOTSMGRTTAGONE-ASYNC host port timeout maxbulks maxbytes key [key ...]  -> migrated_count
SLOTSMGRTONE-ASYNC-DUMP timeout maxbulks key [key ...]                   -> array<SLOTSRESTORE-ASYNC 命令>
SLOTSMGRTTAGONE-ASYNC-DUMP timeout maxbulks key [key ...]                -> array<SLOTSRESTORE-ASYNC 命令>
SLOTSMGRT-ASYNC-FENCE                                                    -> +OK
SLOTSMGRT-ASYNC-CANCEL                                                   -> 0 或 1（是否释放了缓存的迁移连接）
SLOTSMGRT-ASYNC-STATUS                                                   -> 18 元素 key/value 数组，或 null array
```

- 每个 DB 在 `server.slotsmgrt_cached_clients` 中保存一个连接状态。`connConnect` 异步建连，连接成功后创建专用 client 并开始握手。连接期间 `STATUS`、`FENCE`、超时与 `CANCEL` 都有效。
- **握手状态机 INIT → AUTH(/AUTH2) → SELECT → READY**（`slots_async.c`）：每一步只排队一条消息并等回复，READY 之后才允许批次字节，任何一步失败都在第一次 restore 之前中止。
- `slotsmgrtAsyncReadHandler()` 仅接受三元素 `SLOTSRESTORE-ASYNC-ACK` 数组、`+OK` 和错误行。跨多次读取保留未完成的帧，按读事件开始时的在途数量核对 ACK。最后一个 ACK 同一缓冲区中还有多余字节时中止批次。补发引发的惰性过期与本次事件的删除一起传播。
- 在线迁移对存在的键只发送 `object`，目标校验后覆盖旧值。离线 `-DUMP` 仍输出 `delete` + `object`。同一批次对每个 tag CRC32 只展开一次，跨事件遍历用安全迭代器。
- **确认与重试**。全部 ACK 到齐后源端才删除本批键并传播 `DEL`，随后更新等待者的复制偏移量，供 `WAIT` 使用。握手完成后、每个在线对象进入发送缓冲前登记原目标和键。断连、超时、错误回复、取消或源端暂停复制不撤销待确认记录。握手失败、尚未发送的键及离线导出不产生新记录。成功后与源端删除在同一执行单元撤销记录。
- **待确认的键仍由源端回答**。恢复记录逐键保存，额外按完整标签 CRC32 计数。逐键重试时，只有最后一个同标签待确认键完成后才解除这条标签保护。删除或过期后，wrapper 的 `GET` 返回 `[2, nil]`。向原 `host:port` 重试异步迁移时，按源端现状补发 `object` 或 `delete`，收到全部 ACK 后才清除记录。目标地址变化或对同一 slot 切换为同步迁移会报错。即使该 DB 已为空，`INFO keyspace` 也会保留 `keys=0` 的行，供 Core 继续调度。
- **恢复与升级**。RDB 用 `codis-pending` AUX 字段保存待确认键。复制和 AOF 用仅供内部重放的 `SLOTSRESTORE-ASYNC pending` 更新记录。主库和副本都升级后再开启迁移。回退旧版本前先完成重试并重写 AOF。发送前登记会增加源端 AOF 和复制字节，`appendfsync always` 也可能增加同步等待。已落盘、已进入快照或已复制到被提升副本的记录可在未收到断连通知时恢复。快照过旧、异步刷盘丢失、候选复制滞后或目标自身丢失数据时仍需人工核对，不能据此保证零丢失。
- **写围栏**。路由键或内层命令声明的任一键命中本批键或同 tag CRC32 时，写命令及可能写入的 Lua 脚本返回 status `1`，只读命令及无关写入可以继续。`SWAPDB` 拒绝交换有在途批次或待确认记录的库。清库、切换主库、全量同步替换数据集时会断开旧连接，迟到的 ACK 无法删除新库数据。
- 四条在线 `SLOTSMGRT*-ASYNC` 和 `SLOTSMGRT-ASYNC-FENCE` 不能在 `MULTI` 中排队，也不能在禁止阻塞的执行环境中启动。
- **回包类型**：发起者（`CLIENT_SLOTSMGRT_ASYNC_INITIATOR`）收 `[migrated]` 或 `[migrated, remaining]`，`SLOTSMGRT-ASYNC-FENCE` 等待者收 `+OK`，已断开的等待者在 `freeClient()` 时先解链、不再回包（`notifySlotsmgrtAsyncClient()`）。
- **解阻塞语义**：`BLOCKED_SLOTSMGRT` 在 `unblockClient()`（`src/blocked.c`）里除了回包还必须退役 `pending_command`——Valkey 会在解阻塞时重执行阻塞 client 的待处理命令，遗漏会让每个围栏调用方多收一个 `:0` 并打乱 proxy 的回复配对。这是 Valkey 侧的关键适配。
- **TTL 规则**：恢复与 `expire` 在相加前按同步路径规则校验（非整数 `value is not an integer or out of range`、负数 `invalid ttl value, must be >= 0`、溢出 `invalid expire time in 'slotsrestore' command`），复用 `codisSlotsrestorePropagateItem()`：`expire > 0` 传播绝对 `PEXPIREAT`，`expire 0` 传播 `PERSIST`，已过期项按 `DEL` 传播；目标、副本、AOF 三处 `PTTL` 一致且重放不重置。
- **目标侧权限**：`SLOTSRESTORE-ASYNC-SELECT` 现在按调用者的 `select` 权限校验（`slots_async.c`），迁移用户只有在同一 selector 同时被允许该命令与 `select` 时才能切库；目标端还会拒绝"该 DB 自己正在迁出"时的 restore（`the specified DB is being migrated`）。
- `SLOTSRESTORE-ASYNC` 的 `<type>` 取 `object`（不限定类型）、`string`、`list`、`hash`、`dict`（即 set）、`zset`；声明类型与 payload 实际类型不符回 `wrong payload type (expect=..,got=..)`，不静默丢 key。
- `SLOTSMGRT-ASYNC-STATUS` 输出 `host`、`port`、`used`、`timeout`、`lastuse`、`since_lastuse`、`sending_msgs`、`blocked_clients` 与 `batched_iterator`（含 `keys`、`timeout`、`maxbulks`、`maxbytes`、`emitted_msgs`）；缓存 client 不存在时回 null array。
- 默认值与上限：`timeout` 0 取默认 30s，`maxbulks` 默认 200（`-DUMP` 1000）、上限 `512*1024`，`maxbytes` 默认 `512KB`、上限 `INT_MAX/2`；空闲 `slotsmgrtAsyncCleanup()` 由 `serverCron` 每秒驱动。

## ACL

透明分片模式补上了 Redis 8 期继承下来的 ACL 缺口（D15）：

- **wrapper 内层检查**：`SLOTSMGRT-EXEC-WRAPPER` 内层用 `ACLCheckAllPerm()` + `getAclErrorMessage()` + `addACLLogEntry()`，越权回 `[-1, NOPERM…]` 并记 ACL log；外层 `+@read -@write`、内层 `-set`、channel 规则（如 `resetchannels` 包裹 `SPUBLISH`）都照常生效。
- 检查顺序为路由键 ACL、内层命令 ACL、写围栏、路由键存在性及待确认状态，最后执行命令。同 tag 的新键在迁移期间也受写围栏保护。重试补删的键与其余迁移键一起校验权限。
- **批量命令单 selector 授权**：`codisAclCheckBulkCommand()`（`src/slots.c`）合成单 key spec 后调 `ACLCheckAllUserCommandPerm()`，要求**同一个 selector** 同时放行命令、DB 与全部受影响 key；同步批量命令（`SLOTSDEL`、按 slot/tag 的同步与异步迁移）全部改用该检查，`-DUMP` 变体只读，用 `RO|ACCESS`（`SLOTSMGRT_ASYNC_DUMP_PERM`）。
- 拒绝语义：任一 key 越权则整体拒绝且两端都不动（`NOPERM`），拒绝时 `master_repl_offset` 增量为 0，便于运维确认没有半写。
- 迁移凭据：`codis-migration-auth-user` / `-pass` 为空时回退 `requirepass`；配置命名用户后出站连接先发 `AUTH [user] pass`（`AUTH2` 语义）。目标端迁移用户需要 key 写/删权限与 `select` 权限。

## RDB HTTP 导出

RDB 导出复用普通客户端端口，默认关闭，只导出本机 `dbfilename` 对应的最新已完成 RDB：

```text
GET /codis/rdb/latest HTTP/1.1
X-Codis-RDB-Auth: <secret>

HTTP/1.1 200 OK
Content-Type: application/octet-stream
Content-Length: <bytes>
Content-Disposition: attachment; filename="dump.rdb"
X-Codis-RDB-Mtime: <unix seconds>
Connection: close
```

- 配置：`codis-rdb-export-enabled`（默认 `no`，immutable）、`codis-rdb-export-auth`（`X-Codis-RDB-Auth` 密钥，immutable 且 sensitive，enabled 时不得为空）、`codis-rdb-export-rate-limit`（默认 `0` 不限速，可 `CONFIG SET` 即时生效）。
- 识别：只接受精确的 `GET /codis/rdb/latest`（HTTP/1.0/1.1），头部 ≤ 8 KB 到 `\r\n\r\n`，头部不完整时跨读累积。**每个连接只判一次**：`client.codis_rdb_export_probe` 初始为 UNDETERMINED（fake/内部 client 直接 NOT_EXPORT），首个请求决定后不再变更；主线程入口与 IO 线程入口共用同一谓词 `codisRdbExportTryHandle()`（`src/codis_rdb_export.c`）。
- 文件头：完整校验 9 字节 `VALKEY` + 三位版本，即 `VALKEY081`（`src/codis_rdb_export.c`）；`VALKE`、截断、`VALKEY008`、`VALKEZ081`、`REDIS0011` 一律 404。
- 状态码：认证缺失或错误 403（不打开文件）；没有可用 RDB 404；头部超限 400；正常 200 后按 chunk 从 fd 流式写出，`Content-Length` 与文件字节一致。无快照时不会临时生成，**调用方负责先 `BGSAVE`**（core 的远程拉取只下载已有快照，见 [RDB 分析](rdb_analysis_zh.md)）。
- 限速：进程级 token bucket，所有导出连接共享 body 预算，burst 最多 `min(rate_limit, NET_MAX_WRITES_PER_EVENT)`；额度不足时摘掉 writable handler 并用时间事件恢复；`CONFIG SET` 会重算并恢复在途导出。HTTP 头与错误响应不参与限速。
- 线程：导出 client 的读写都被 `clientMustStayOnMainThread()` 钉在主线程；IO 线程只做形态识别并置读结果交接位，不解析、不打开文件、不读 `server.rdb_filename`（D9）。
- 不做什么：不执行 `SAVE`/`BGSAVE`、不改 `lastsave`/dirty/AOF/复制状态；不接受客户端指定路径、DB、slot、key pattern，不支持 Range、断点续传、压缩、加密、独立端口。

Core 侧配置键（`rdb_analysis_remote_fetch_enabled` / `_auth` / `_timeout` / `_max_concurrent`）语义不变，细节见 [rdb_analysis_zh.md](rdb_analysis_zh.md)。

## IO 线程与线程模型

- 命令执行、DB/复制/AOF 状态修改、`serverCron`、`beforeSleep` / `afterSleep` 仍只在主线程；IO 线程只做 socket 读写与 RESP 解析，读到完整命令后只标记并交回主线程执行。
- **`clientMustStayOnMainThread(c)`**（`src/io_threads.c`）是单一谓词，`trySendReadToIOThreads()` 与 `trySendWriteToIOThreads()`都调用它。它覆盖：(a) 主线程持有的 RDB 导出状态；(b) 迁移相关 client（`c->slotsmgrt_flags != 0`）。
- HTTP 首包的两段式识别：新连接的首个读请求可能已被 IO 线程接管，IO 线程读完只做形态识别（连接尚无已解析命令且 querybuf 前缀是 HTTP 方法）→ 不解析、置候选标记（`READ_FLAGS_CODIS_RDB_EXPORT_CANDIDATE` 读结果交接位）并交回主线程；主线程在 `processClientIOReadsDone()` 里先把 client 钉在主线程再调 `codisRdbExportTryHandle()`，非 HTTP 则回退正常解析。RESP 消费的观测在 `parseInputBuffer()` 内推进 `qb_pos` 时完成（裁剪之前），因此被裁剪到只剩 bulk value 的缓冲区不会再被检查。
- 迁移 client 的结构性隔离：`processInputBuffer()` 拒收带 `slotsmgrt_flags` 的输入，`freeClient()` 在 `unblockClient()` 前解链，`closeClientOnOutputBufferLimitReached()` 对缓存 client 提前返回。
- per-DB 数组（迁移缓存 client、围栏队列）必须在 `initServer()` 中 `server.db` 分配之后按 `server.dbnum` 创建；`initServerConfig()` 只置 `NULL`。按默认 16 分配再 `SELECT 31` 索引就是堆越界。
- BIO `bio_lazy_free` 线程只释放主线程已摘除的资源：旧 keyspace 与旧 tag 索引（`codisTagIndexFree()`，`src/lazyfree.c`）随旧 DB 一起交给它，它不执行命令、不碰活跃 keyspace。
- forkless BGSAVE 在 透明分片模式不可用（配置层拒绝，见"配置面"），需要用 `fork` 或 diskless 复制路径。

## 与 Redis 8 版本的差异清单

以下差异来自[实施记录](valkey9_implementation_record_zh.md)的"偏差"与批次说明；行为契约不变，变的是错误文案、实现载体和 Valkey 特有的数据类型。

| 项 | Redis 8 基线 | Valkey 9.2.2 |
|---|---|---|
| `SLOTSCHECK` 分区违例文案 | `codis slot keyspace mismatch: …` | `codis tag index check failed: …`（复用 `codisTagIndexAssert()`；Go 侧不解析该文案，`+OK` 与 `codis mode is disabled` 一致） |
| 目标拒连错误 | 直接给出连接错误 | `-IOERR error or timeout writing to target` / `reading from target`（`connBlockingConnect` 在首次写时才报错，与上游 `MIGRATE` 一致） |
| tag 索引载体 | `zskiplist` | fbtree 支撑的 `OrderedIndex` + 新增 `orderedIndexSeekToScoreAndElement()`（同 tag 删除不再线性扫描） |
| CRC32 实现位置 | `crc32.c` | `src/slots.c` 内建 IEEE 表（Valkey 无 `crc32.c`） |
| standalone 守卫 | 无此概念 | 22 条命令报 `codis mode is disabled`（`SLOTSHASHKEY` 与 `SLOTSRESTORE`/`SLOTSMGRT-EXEC-WRAPPER` 例外，它们不碰 per-slot dict） |
| 异步在线批次 | 先发 `delete` 再发 `object` | 存在的键发 `object`，重试时已删除或过期的键单独发 `delete` |
| 异步入站帧 | 普通 client 分派 | 只接受 ACK 帧/`+OK`/`-<code>`，非法帧中止且不删源；ACK 可携带目标端 `errcode`/`message` |
| 围栏 | 按 DB 判定 | key-aware（key 属于在飞批次或共享 tag CRC 时为 1） |
| 解阻塞 | key 阻塞类命令置 `CLIENT_PENDING_COMMAND` | 必须显式退役 `pending_command`，否则 Valkey 会重执行待处理命令并多回一个 `:0` |
| 出站连接 | `anetTcpBlockingConnect` | 同步迁移用 `connBlockingConnect`，异步迁移用 `connConnect` |
| 同步 socket 缓存 | `server.slotsmgrt_cached_sockets` | `slots.c` 内的缓存 dict + 惰性 TTL 清理，`slotsmgrt_cleanup()` 由 `serverCron` 驱动（不再挂 `server` 全局） |
| argv key 对象 | 直接取指针 | 临时/argv key 必须用 `objectGetVal()`，用 `objectGetKey()` 会让 `SLOTSMGRTSLOT` 崩溃 |
| RDB 头 | `REDIS` + v13（`REDIS0013`） | `VALKEY` + v81（`VALKEY081`） |
| 数据类型 | 无 Path Hash | Path Hash（`PHSET key path FIELDS n f v …`，RDB 类型 23）、hash field TTL（`HASH_2`）、`btree` 编码的 zset 落盘仍为 `ZSET_2` |
| forkless | 可进入 透明分片模式 | 配置加载阶段拒绝（`forkless-infrastructure-enabled is not supported when codis-enabled is yes`） |
| 上游既有差异（非契约） | 含 NUL 的内联垃圾静默 | 回 `Protocol error: embedded NUL byte`（不影响导出契约） |

## 运维提示

- `repl-diskless-sync-delay`：随包 `valkey.conf` 保留上游默认 `5`，副本全量同步会延迟 5 秒启动，本地短时验证需设为 `0` 或等待 > 5 秒，否则会看到 `master_link_status` 短暂为 `down`。
- 随包配置注入：`config/valkey.conf` 由 `extern/valkey-9.2.1/valkey.conf` 在 `databases` 行后注入 `codis-enabled yes` 与两个空迁移认证项并 `grep` 校验；`config/sentinel.conf` 由上游 `sentinel.conf` 注释掉 `sentinel` 行生成。两份都是生成物，改模板请改 `extern/valkey-9.2.1` 下的原始文件。
- `CONFIG REWRITE` 会删掉空的 `codis-migration-auth-user ""` / `-pass ""` 行（`EMPTY_STRING_IS_NULL` 语义），非默认值保留；重启后语义一致。
- `DEBUG CODIS-TAGINDEX-ASSERT` 需要 `enable-debug-command yes`（或 `local`）；`SLOTSCHECK` 与它是全量扫描，适合诊断而非高负载巡检。
- `io-threads` 默认 1；Valkey 9 的 IO 线程按负载动态激活，迁移与导出 client 始终留在主线程。压测确认"IO 线程真的激活"要看 `INFO` 的 `io_threads_active` 等指标（A6）。
- 可选运维能力（`repl-compression`、priority clients、服务端热 key、`maxmemory-scripts`、`extended-redis-compatibility`）默认关闭、随包不开启；开启前需评估资源与兼容性代价。
- 迁移认证建议配置命名用户（`codis-migration-auth-user` / `-pass`），否则所有迁移连接共用 `requirepass`。
- RDB 导出默认关闭；开启后必须设置 auth，并依赖网络隔离、TLS 或外层访问控制，限速只是进程级 body 预算。
- Linux 复验覆盖 `CONFIG REWRITE` 后重载、裸 Valkey 入组拒绝及四个已接入节点的版本识别。开发档离线配置检查不代表生产准入，详见[真机验证脚本](#真机验证脚本)。

## 已知限制

- 迁移只保证 Valkey 9.2 ↔ Valkey 9.2；不做与 Redis 8 的 fragment / RDB / DUMP 兼容，也不混用两种内核。
- tag 索引是运行期辅助视图，不写 RDB/AOF；崩溃恢复或全量加载后依赖 `codisTagIndexRebuild` 重建，故障时只影响按 tag 迁移，不影响数据正确性。
- `SLOTSINFO` 只返回非空 slot，调用方不要假设返回长度等于请求区间。
- [Proxy 转发](../pkg/proxy/forward.go)收到 `SLOTSMGRT-EXEC-WRAPPER` 状态 1 后，知道本次内层命令未执行。从首次状态 1 起在原路由上退避重试，开始切换 slot 或 3 秒重试窗口耗尽时释放旧路由并返回 `TRYAGAIN slot is locked`。窗口限制新一轮重试，已经发出的单次请求仍由后端通信超时约束。状态 0 沿原路由投递目标，状态 2 直接交付源端结果。同步模式的 `SLOTSMGRTTAGONE` 必须返回非负整数才向目标转发。
- 同一 DB 同时只允许一个异步迁移；`SLOTSMGRT-ASYNC-STATUS` / `FENCE` / `CANCEL` 按当前 DB 隔离。
- 透明分片模式不支持 forkless BGSAVE；`bgiteration.c` 的桶判定修正后才可能放开。
- RDB HTTP 导出默认关闭、只导出 `dbfilename`，不支持 Range、断点续传、文件压缩或文件加密，复用 RESP 端口。启用原生 TLS 监听时支持 [HTTPS 拉取](tls_zh.md#后端连接)；限速不承诺多连接公平。
- Proxy 已支持 `HGETDEL` 与 `DELEX`。`MSETEX` 默认拒绝，启用 `same_tag_writes_enabled` 后限同一迁移单元。事务及部分 Cluster 发现命令仅在相应开关下可用，详见[代理命令兼容清单](unsupported_cmds.md)。

## 内核升级核对

更换上游版本或移植定制补丁时，先确定旧版、目标版和本地变更范围。按下列顺序记录结果和未验证项。保留[首次移植清单](valkey9_codis_server_contract_zh.md)作为历史对照，以当前源码和测试裁决实际行为。

| 检查 | 代码与通过条件 |
| --- | --- |
| 版本与补丁 | 对照 `src/version.h`、`src/config.c`、`src/server.h`、`src/slots*.c`、DB 生命周期、复制、持久化、网络和 IO 线程改动。同步核对构建版本断言、准入、配置样例与[进程测试版本检查](../pkg/internal/testvalkey/server.go) |
| 命令与编码 | 比对 `src/commands/` 与重新生成的 `commands.def`、参数个数、键位置、ACL 类别及 RESP 帧。运行 [TestGeneratedKeyTable](../pkg/proxy/internal/commandgen/main_test.go)，审核额外键位和拒绝项。检查 RDB 魔数、DUMP 校验和、类型编码、TTL 及本地 RDB 解析器 |
| slot 与迁移 | 从仓库根运行 `make test-valkey-slots`。核对 RESP2/3 下的空标签、嵌套花括号和二进制键，跨 DB 的 SWAPDB 与重载，批量恢复原子性、重复键和绝对过期时间 |
| 复制与中断 | [原生 Tcl 回归](../extern/valkey-9.2.1/tests/integration/kibikv-slots.tcl)还检查全量复制后的索引、确认后源库与副本删除、目标拒绝 SELECT、同标签写入围栏、取消保留和原目标重试。需同时保留源端、目标端和副本的断言 |
| 线程与跨组件 | 可在已构建的引擎目录运行 `./runtest --single integration/kibikv-slots --clients 1 --io-threads` 核对同组功能。再用本次构建的 Server 按[测试约定](build_and_release_zh.md#测试约定)执行 Go 回归，逐项区分已运行与跳过 |

原生套件在临时目录启动本机进程，只覆盖小规模的确定性功能场景。2026-12-22 在 macOS 用当前 Valkey 9.2.2 源码验证了普通和 IO 线程两种运行方式。哈希用例通过 `HELLO` 切换 RESP2/3。额外的 `--force-resp3 --io-threads` 组合用单独编译的 `SERVER_CFLAGS=-DLOG_REQ_RES` 调试版本通过，普通构建没有测试框架所需的 `client-default-resp` 配置。跨进程强杀、完整 A0–A8、长稳及 Linux 环境仍按下节的独立证据核对。不能从本机结果推导出目标平台发布结论。

## 真机验证脚本

[引擎脚本](../scripts/validation/valkey/run_valkey_engine.py)对应套件的 `valkey` 步骤。完整 A0–A8 使用[一次性验证集群](validation/linux_validation_sop_zh.md#单机验证)，不含性能和 30 分钟长稳。`--standalone-only` 只覆盖 A0–A6。

- A3 重试还覆盖目标写入后源端在 ACK 前退出，分别用 AOF、在途 RDB 和已追平副本恢复，检查同标签缺失键、跨 DB、目标变更、原目标补删与复用连接的成功批次。
- A7 需要至少一个 Proxy 和两个 Group。slot 迁入目标组后，即使读值断言失败也会尝试迁回原组并同步拓扑。 ENV-05 已核对 14 条命令、`MSETEX` 拒绝及 slot 迁移回读。[原双路径测试](../pkg/proxy/key_routes_test.go)使用测试后端。[真实内核补验](validation/env05_linux_regression_zh.md#数据面与迁移)由 [TestValkeyCommandsWhileMigrating](../pkg/topom/valkey_migration_commands_test.go) 对照返回值、排空后的源端和目标数据，两个引擎与两种转发方式共 56 组。
- 当前 11 项用例包括 `valkey-a0-config-and-guards`、`valkey-a1-slot-hash-and-tagindex`、`valkey-a1-replication-swapdb`、`valkey-a2-sync-migration-wrapper`、`valkey-a3-async-migration-fence`、`valkey-a3-async-retry`、`valkey-a4-slotsrestore-types-ttl`、`valkey-a5-mixed-rdb-export-parse`、`valkey-a6-iothreads-coexistence`、`valkey-a7-proxy-valkey-commands`、`valkey-a8-node-admission`。

相关文档：[valkey9_codis_server_contract_zh.md](valkey9_codis_server_contract_zh.md)（契约与验收表）、[valkey9_implementation_record_zh.md](valkey9_implementation_record_zh.md)（实施记录与偏差）、[redis8_codis_server_zh.md](redis8_codis_server_zh.md)（已停用）、[rdb_analysis_zh.md](rdb_analysis_zh.md)（core RDB 分析）、[unsupported_cmds.md](unsupported_cmds.md)（proxy 命令边界）、[tutorial_zh.md](tutorial_zh.md)（集群部署与运维）。
