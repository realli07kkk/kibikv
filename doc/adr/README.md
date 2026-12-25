# 架构决策记录索引

记录已采纳的架构决策、备选项取舍代价、历史依据与范围。每份 ADR 标题后独立标注状态与范围；决策的落地状态以关联事项与[真机验证索引](../validation/README.md)为准，不以 ADR 代替验收。

## 决策列表

- [ADR-0001](0001-core-ha.md) 共享 Core 控制面与分集群高可用 — 共享控制面、按集群选主、原生多地址、管理模式互斥、数据面隔离与分阶段交付；依据 v4.0 + v4.1，范围覆盖五阶段实施，不构成生产自动切换签收。
- [ADR-0002](0002-valkey.md) Codis Server 引擎切换为 Valkey 9.2 — 单引擎替换、版本锁定与命令/配置/准入边界；依据当时的 Valkey 9.2 契约与 ENV-03 签收，不代表 9.3 升级或跨引擎迁移。
- [ADR-0003](0003-etcd.md) Coordinator 切换为外部 etcd 3.7 — 单一 etcd 后端、移除旧驱动与 Jodis、连接/锁/在线注册语义；依据契约 v1.3 与 A6 真机签收，不含存量元数据迁移。

## 相关入口

- [事项索引](../issues/README.md) · [规格索引](../specs/README.md) · [Core HA 归档索引](../specs/core-ha/README.md) · [研发路线图](../roadmap_zh.md) · [流程](../workflow_zh.md)
