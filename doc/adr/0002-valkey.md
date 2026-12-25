# ADR-0002 Codis Server 引擎切换为 Valkey 9.2

- 状态：已采纳
- 范围：Codis Server 内核从 Redis 8.6.3 切换为 Valkey 9.2（契约基线 `9.2.1`；后续维护版本为 9.2.2）。范围为当时契约与 ENV-03 签收，不代表升级到 9.3 或跨引擎数据迁移。

## 背景与历史依据

- 契约：[Valkey 9.2 Codis Server 引擎替换实施契约](../valkey9_codis_server_contract_zh.md)（2026-11-29，Q1–Q3 与四项修正已并入）；实施过程与验收状态见[实施记录](../valkey9_implementation_record_zh.md)；版本分界与升级须知见[发布说明](../valkey9_release_notes_zh.md)。
- 版本墙事实：Valkey 9.2 写 RDB v81、魔数 `VALKEY`，Redis 8.6.3 写 v13、魔数 `REDIS`；Valkey 默认 `rdb-version-check strict` 拒绝 12–79 的 foreign 版本；DUMP/RESTORE 编码版本 81 与 13 双向互拒；Redis 8.6 专有 RDB 类型在 Valkey 没有加载器。因此跨引擎 slot 迁移、互为主从均不可行。
- 签收：ENV-03（2026-12-04）A0–A5、A7、A8 Linux 通过，A6 部分通过（30 分钟长稳与性能基线延后）；A9 于 2026-12-12 完成并移除内嵌 Redis 8。当前引擎 9.2.2 的 ENV-05 验证见[验证索引](../validation/README.md)，不并入本决策的历史范围。

## 决策与备选项

| 议题 | 采用 | 备选与代价 | 依据 |
|---|---|---|---|
| 引擎路线 | 单引擎替换：`make codis-server` 只产出 Valkey 9.2.1 + Codis 补丁，新集群直接以 Valkey 为后端 | 不做与 Redis 8.6.3 的兼容、数据同步、互为主从、跨引擎 slot 迁移/RDB/DUMP 兼容或同集群混用；理由为版本墙事实。双引擎会双倍维护补丁，契约 D2 明确不维护双引擎；Redis 8 树仅作移植参考，A0–A8 真机通过后删除 | 契约 §0、§1.2、D2 |
| 基线版本 | 锁定 tag `9.2.1`（commit `d1a55172`） | 不跟 `unstable`：已超出约 330 个提交，属 9.3 dev；选择正式 tag 以获得 release notes 与可复现性 | 契约 §1.1、D1 |
| 二进制与配置命名 | 主二进制仍为 `bin/codis-server`；配套工具改 `bin/valkey-*`；随包 `valkey.conf`/`sentinel.conf` | 上游二进制已改名，不保留 `redis-*` 旧名；Codis 的 `codis-*` 配置名与语义保持不变，随包使用 Valkey 原生配置名 | 契约 D3、D11 |
| slot 与 tag 索引 | 按 Valkey 9.2 的 `kvstore`、`objectGet*` 与 fbtree `OrderedIndex` 实现 Codis slot/tag 索引，随 keyspace 一起交换 | Redis 8 的 zskiplist 与 `robj` 布局在 9.2 已变化；禁直接访问 `o->ptr`/`o->type` | 契约 D4–D6 |
| 新命令接入 | Proxy 只接入 §4 的 14 条单 key 新命令 | `MSETEX` 显式拒绝：`argv[1]` 是 numkeys，透传会按数字路由到错误分片；`HGETDEL`/`DELEX` 与事务类扩展不接入；其余未兼容项列契约 §7，不在本次范围 | 契约 D13、§4、§7 |
| 线程与 RDB 导出 | 新增 `clientMustStayOnMainThread`；HTTP 首包沿用两段式识别；RDB HTTP 导出只接受 `VALKEY` 魔数，不再接受 `REDIS` | 9.x IO 线程动态激活，新连接请求可能被 IO 线程接管，需把导出与迁移客户端钉在主线程；无兼容需求 | 契约 D9、D10 |
| 节点准入 | `GroupAddServer` 同时校验 `server_name=valkey` 与 `SLOTSINFO` 能力，迁移前再次校验 | 单引擎约束在准入层落实；裸 Valkey 与旧 Redis 8 codis-server 都不能进集群，避免旧节点进入复制/HA；`redis_version` 恒为 7.2.4，不能代表引擎版本 | 契约 D12、A8 |
| 许可 | 删除 Redis 8 树后保留 Valkey `COPYING`（BSD-3）与 `LICENSES/`，Codis 自身 MIT 不变 | Redis 8.6.3 树默认编译 RSALv2/SSPLv1 的 vector-sets 模块；单引擎路线移除了这部分代码 | 契约 D14 |
| forkless BGSAVE | Codis 模式在配置加载时拒绝 | `bgiteration.c:598` 的 `fullScanIteratorHasPassedItem` 按 cluster slot 取桶，Codis 模式会把所有 key 当 0 号桶，并发写入可能生成错误快照；支持需先修正桶判定并补真机验证 | 契约 §7 |
| ACL 补齐 | `SLOTSMGRT-EXEC-WRAPPER` 内层命令/键/channel 走 ACL 检查；`SLOTSDEL` 与批量迁移逐 key 校验 | Redis 8 wrapper 内层 `call()` 跳过 ACL、批量命令不按 key 授权，属继承缺口，在 Valkey 侧补齐 | 契约 D15 |

未列入上表的备选，材料没有给出被否决理由；不补充推断。

## 范围与后果

- 当时验收：A0–A8 功能与集成于 ENV-03 登记；A6 30 分钟长稳与性能基线延后；A9 完成。遗留包括 A6 长稳/性能、`linux/arm64` 与多机跨网段、A7 的 `ForwardSync`/`ForwardSemiAsync` 单测断言、A8 的 RedisShake sentinel/cluster 读取器、`PreferReplica` 与 diskless EOF 帧、standalone 守卫覆盖 22/25、Path Hash 字段级分析（P4）。详见 [KIBI-0005](../issues/0005-valkey.md)。
- 风险：内核 API 持续漂移，每次基线升级需重做对照；`ClientFlags` 128 位硬预算与 IO 线程动态激活使空闲/负载行为不同；第三方工具对 v81 支持存在不确定性；macOS 无法验证 jemalloc 与 TLS。
- 后续维护版本 9.2.2 与 ENV-05 的 A0–A8 记录属当前验证，不改变本 ADR 的 9.2.1 契约范围；9.3 及以上属独立“基线升级”变更，需另走契约。

## 关联

- Issue：[KIBI-0005](../issues/0005-valkey.md)（历史回填）· [KIBI-0001](../issues/0001-core-ha.md)（后续架构依赖）· [事项索引](../issues/README.md)
- ADR：[ADR-0001](0001-core-ha.md)（后续依赖）· [ADR 索引](README.md)
- 文档：[契约](../valkey9_codis_server_contract_zh.md) · [实施记录](../valkey9_implementation_record_zh.md) · [发布说明](../valkey9_release_notes_zh.md) · [KibiKV Server](../valkey_kibikv_server_zh.md) · [真机验证索引](../validation/README.md) · [研发路线图](../roadmap_zh.md) · 流程：[workflow_zh.md](../workflow_zh.md)
