# 研发事项索引

按在办与归档登记研发事项，一项一行。状态、实现、评审、验证口径见各事项标题下的四行；流程与交接见 [workflow_zh.md](../workflow_zh.md)。整体依赖与验收门槛见[研发路线图](../roadmap_zh.md)。

## 在办

- [KIBI-0001](0001-core-ha.md) Core 多集群高可用：五阶段提交、E01–E55 证据、复测与剩余工作。
- [KIBI-0005](0005-valkey.md) Valkey 引擎切换（历史回填）：A6 长稳与性能待专项验证。
- [KIBI-0015](0015-request-cost.md) 计量 Proxy 多键请求的实际后端工作量，评估在途保护。
- [KIBI-0016](0016-shutdown.md) 核实计划维护的退出顺序、失权停写与停服回执。

## 归档

- [KIBI-0002](0002-directory.md) 高：目录同步落后引起集群发现与 Console 路由抖动。
- [KIBI-0003](0003-deploy.md) 高：纯动态清单无法生成服务文件，影响首次部署。
- [KIBI-0004](0004-deadline.md) 中：总时限仅 1 秒时首地址慢拨号耗尽换址时间。
- [KIBI-0006](0006-etcd.md) etcd 3.7 协调器切换（历史回填）：按原契约 A0–A7 和三成员 Linux A6 签收。
- [KIBI-0007](0007-placement.md) 区分容量试排无解、搜索超限和恢复名额占满，核对迁出条件。
- [KIBI-0008](0008-conformance.md) 用必验清单核对共享 Core 专项的选例、实际执行与遗漏。
- [KIBI-0009](0009-conditions.md) 让 Core、Admin 和 Console 统一说明就绪、受限与未确认的依据。
- [KIBI-0010](0010-reconcile.md) 合并重复核对，按集群轮转普通工作，保留独立租约监督。
- [KIBI-0011](0011-consistency.md) 分开核实提交、快照应用与各入口确认的版本。
- [KIBI-0012](0012-compatibility.md) 用历史样本检查跨版本读取、安全回写和回退。
- [KIBI-0013](0013-feature-gates.md) 核对能力阶段、配置依赖及运行准入，保留部署限制。
- [KIBI-0014](0014-metric-stability.md) 以历史契约、实收样本和旧查询识别指标漂移。
- [KIBI-0017](0017-import-boundaries.md) 分别检查生产包、驱动适配层和测试的直接及传递依赖。

## 相关入口

- [ADR 索引](../adr/README.md) · [规格索引](../specs/README.md) · [Core HA 归档索引](../specs/core-ha/README.md) · [研发路线图](../roadmap_zh.md) · [流程](../workflow_zh.md)
