# 研发事项索引

按在办与归档登记研发事项，一项一行。状态、实现、评审、验证口径见各事项标题下的四行；流程与交接见 [workflow_zh.md](../workflow_zh.md)。整体依赖与验收门槛见[研发路线图](../roadmap_zh.md)。

## 在办

- [KIBI-0001](0001-core-ha.md) Core 多集群高可用：五阶段提交、E01–E55 证据、复测与剩余工作。
- [KIBI-0002](0002-directory.md) 高：目录同步落后引起集群发现与 Console 路由抖动。 本机回归通过，待独立评审。
- [KIBI-0003](0003-deploy.md) 高：纯动态清单无法生成服务文件，影响首次部署。 本机回归通过，待独立评审。
- [KIBI-0004](0004-deadline.md) 中：总时限仅 1 秒时首地址慢拨号耗尽换址时间。 本机回归通过，待独立评审。
- [KIBI-0005](0005-valkey.md) Valkey 引擎切换（历史回填）：A6 长稳与性能待专项验证。

## 归档

- [KIBI-0006](0006-etcd.md) etcd 3.7 协调器切换（历史回填）：按原契约 A0–A7 和三成员 Linux A6 签收。

## 相关入口

- [ADR 索引](../adr/README.md) · [规格索引](../specs/README.md) · [Core HA 归档索引](../specs/core-ha/README.md) · [研发路线图](../roadmap_zh.md) · [流程](../workflow_zh.md)
