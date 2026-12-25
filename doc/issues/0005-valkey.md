# KIBI-0005 Valkey 9.2 引擎切换（历史回填）

- 状态：Validating
- 实现：已完成
- 评审：已通过
- 验证：部分通过

## 历史范围与签收口径

- 依据当时契约 [Valkey 9.2 Codis Server 引擎替换实施契约](../valkey9_codis_server_contract_zh.md)（2026-11-29，Q1–Q3 与四项修正已并入）：`make codis-server` 产出 Valkey 9.2.1 + Codis 补丁；新集群纯引擎替换，不做与 Redis 8.6.3 的兼容、数据同步、互为主从或跨引擎 slot 迁移/RDB/DUMP 兼容；不维护双引擎，不做 Redis Cluster 模式；Proxy 只接入 §4 的 14 条单 key 新命令并显式拒绝 `MSETEX`。
- 决策 D1–D15、验收 A0–A9 均以契约为准；实施过程、偏差与逐项状态见[实施记录](../valkey9_implementation_record_zh.md)；版本分界与升级须知见[发布说明](../valkey9_release_notes_zh.md)；真机记录见[验证索引](../validation/README.md)与 [ENV-03 引擎逐项结果](../validation/valkey9_codis_server_zh.md)。
- 当时文档仍使用 Codis 名称与路径；本事项按原资料保留，不改写历史。后续维护引擎为 Valkey 9.2.2，其 ENV-05 验证属当前版本记录，不改变本契约的 9.2.1 范围。

## 签收结果

- P0–P3 完成：P1 引擎（纯导入、构建切换、批次 1–5 补丁与审阅修正）、P2 Go 侧与工具链、P3 文档均按记录完成。
- ENV-03（2026-12-04，Linux 真机）：A0、A1、A2、A3、A4、A5、A7、A8 通过；A6 为**部分通过**，仅验证 `io-threads 4` 下导出、迁移与 PubSub 等功能的并发共存，30 分钟长稳压测与性能基线按要求延后。
- A9 于 2026-12-12 完成：内嵌 Redis 8 与专用构建、脚本入口已移除，历史文档标记停用。
- 因此本事项「实现：已完成、评审：已通过」，但验证保持「部分通过」，不标 `Done`；上述延后项是唯一未闭环的契约验收项。

## 边界与遗留

- 当时记录已知缺口：A7 的 `ForwardSync`/`ForwardSemiAsync` 单测断言待补；A8 的 RedisShake sentinel/cluster 读取器、`PreferReplica`、diskless EOF 帧未验；standalone 守卫实际覆盖 22/25；Codis 模式在配置加载时拒绝 forkless BGSAVE；Path Hash 字段级 RDB 分析推迟 P4。
- 未兼容清单与理由（`MSETEX` 的 `argv[1]` 为 numkeys、`HGETDEL`/`DELEX`、事务类扩展、cluster-only 命令等）见契约 §7；不在此重复整表。
- 本事项是历史回填，不把 9.2.1 的 ENV-03 记录外推为当前 9.2.2 全部验证，也不替代[验证索引](../validation/README.md)。

## 验收标准

- 历史契约 A0–A9 的通过、部分通过与延后项与原始契约、实施记录及 ENV-03 记录一致，不扩大签收范围。
- A6 的 30 分钟长稳与性能基线、arm64/跨网段等遗留项在后续窗口独立验证并登记。
- 不以历史 9.2.1 结果主张当前版本或生产验收；当前引擎 9.2.2 的验证以验证索引为准。

## 证据

- 契约与记录：[Valkey 9.2 Codis Server 引擎替换实施契约](../valkey9_codis_server_contract_zh.md) §9 验收表与执行状态、§7 未兼容清单；[Valkey 9.2 Codis Server 实施记录](../valkey9_implementation_record_zh.md)「进度总览与交接」「验收表状态」「验收后收尾（2026-12-12）」。
- 发布与当前说明：[Valkey 9.2 发布说明](../valkey9_release_notes_zh.md)、[KibiKV Server](../valkey_kibikv_server_zh.md)、[能力边界](../capability_boundaries_zh.md)。
- 真机：[验证索引](../validation/README.md) 的 ENV-03 行与全局未覆盖项；[ENV-03 引擎逐项结果](../validation/valkey9_codis_server_zh.md)。
- 后续版本：ENV-05 的 Valkey 9.2.2 A0–A8 记录见[验证索引](../validation/README.md)，A6 30 分钟长稳与性能基线仍列在全局未覆盖项。

## 下一步

- 历史回填无新增修复。遗留项在后续窗口处理：A6 30 分钟长稳（`active_io_threads_num > 1`）与性能基线、`linux/arm64` 与多机跨网段；P4 项按需评估（`MSETEX`、`HGETDEL`/`DELEX`、Path Hash 字段级分析等）。流程见 [workflow_zh.md](../workflow_zh.md)。

## 关联

- Issue：[KIBI-0001](0001-core-ha.md)（后续架构依赖）· [事项索引](README.md)
- ADR：[ADR-0002](../adr/0002-valkey.md)（引擎选择）· [ADR-0001](../adr/0001-core-ha.md)（后续依赖）· [ADR 索引](../adr/README.md)
- 文档：[契约](../valkey9_codis_server_contract_zh.md) · [实施记录](../valkey9_implementation_record_zh.md) · [发布说明](../valkey9_release_notes_zh.md) · [验证索引](../validation/README.md) · [研发路线图](../roadmap_zh.md) · 流程：[workflow_zh.md](../workflow_zh.md)
