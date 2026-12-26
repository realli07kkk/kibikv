# 规格索引

规格记录验收条款、冲突覆盖与验收引用。草案供评审，已冻结的条款按各自范围执行。原始设计与评审的逐字归档在 `core-ha/` 子目录，由归档维护者管理，本目录不修改其内容。

## 规格列表

- [SPEC-0001](0001-core-ha.md) Core 多集群高可用规格（v4.0 + v4.1）— 状态 `冻结`；范围覆盖 v4.0 与 v4.1（重叠以 v4.1 为准）、E01–E45 与 E46–E55、第五阶段按共享 Core 专题定义；不构成生产自动切换或 Linux 三机验收。 另附目录证明、计划切换、容量重排、停服凭据、受限迁移与隔离执行的本机实施补充。
- [SPEC-0002](0002-engineering-contracts.md) 控制面可靠性与工程验收，冻结 11 项改进的实施边界和验收条件，附五组联合场景与[本机复测](0002-engineering-contracts.md#本机复测)。
- [Core HA 原始资料归档索引](core-ha/README.md) — v4.0、v4.1、v3.0、v2.0、v1.0 设计稿，评审 review-v3.md/review-v4.md，两次交付核对及复现材料；保留原 Markdown 名称，按归档说明查阅。

## 相关入口

- [事项索引](../issues/README.md) · [ADR 索引](../adr/README.md) · [研发路线图](../roadmap_zh.md) · [共享 Core 专题](../managed_core_zh.md) · [真机验证索引](../validation/README.md) · [流程](../workflow_zh.md)
