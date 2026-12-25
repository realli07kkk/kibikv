---
title: 某些键不可访问或 slot 被锁定
weight: 20
description: 排查 TRYAGAIN、未分配 slot、路由偏差和未完成 slot 迁移。
---

`PING` 正常仍可能只有一部分 slot 可用。先记录错误入口、DB、slot ID、时间和变更批次，反馈时隐藏原键。

## 先做只读检查

1. 通过相同业务入口用 `SLOTSHASHKEY` 核对目标 slot。对照「slot 分片」中的组、动作阶段和锁。
2. [接管后待核对事项](/docs/operations/recovery/)中逐个入口比对进程、不同 slot 数和 `dispatches.pending`。`unknown` 表示动作可能已送达。
3. 只有某个组异常时检查组上是否存在提升、维护或复制动作。主地址冲突先按[主库切换流程](../failover/)处理。

## 处置与停止条件

迁移同时出现积压时暂停新增动作，核对源目标的容量和复制。按[slot 操作说明](/docs/operations/slots/)处理原动作。不要重写归属、强制删除维护标记或整条重放拆分写。

## 如何确认恢复

所有预期 slot 有唯一归属。确认原动作与 Proxy 的确认结果已收敛，从各入口检查受影响组和对照组的业务样本。无法排除错位数据时暂停相关写入并保留记录。

[返回故障排查](../) · [健康诊断报告](/docs/monitoring/health/)
