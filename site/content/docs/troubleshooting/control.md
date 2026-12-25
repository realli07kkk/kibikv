---
title: 管理锁冲突或任务结果未知
weight: 70
description: 检查 etcd 和当前 Core，核对接管前的操作并处理失败任务。
---

共享任务出现 `task_capacity_exhausted`、`review` 或 `unknown` 时，先查看[原执行记录与通知状态](../../operations/managed-core/#共享任务和归档)。核对原节点、时间和外部系统的执行结果，禁止清理协调器键或直接换号重发。

内置 HA 报告 `sentinel_authority` 或 `migration_review_required` 时，先查原选举或迁移，保留锁与操作记录。按[切换排障](../failover/)确认真实角色，禁止强行切换或手工删锁。

管理面异常时已有路由可能仍在服务。暂停新的拓扑修改，分开核对业务入口与管理能力。

[多节点 Core](/docs/operations/managed-core/#6-多节点-core-演练) 出现 Master 数量异常、接管受阻或容量不足时，先核对每台节点的采集时间、`--leadership` 和集群探针。切换时旧序列可能短暂保留。备节点的 Master 就绪指标为 0，不能据此单独重启。按 `blocked` 核查绑定、结果待确认的操作、复制和 Proxy 准入。切勿对租约锁使用通用解锁。

## 先做只读检查

1. 核对集群、etcd 集群身份、多数派和鉴权。使用 [show-lock](/docs/operations/metadata/) 读取持有者和创建修订，读超时不等于无锁。
2. 检查 [recovery](/docs/operations/recovery/) 中的锁持有者、原锁版本和结果不确定的标记，保留未确认批次与旧进程信息。
3. 按[任务中心](/docs/operations/tasks/)核对执行时刻、目标、阶段和实际执行结果。升级时还要确认Proxy 是否已从外部流量入口移除。

## 处置与停止条件

先恢复协调器并隔离失联的旧进程，确认当前持有者后再按原功能复核。禁止循环删锁、重放结果未知的操作或用新任务覆盖旧记录。

## 如何确认恢复

持有者唯一，拓扑稳定且实际入口匹配。任务的未确认项逐条有处置结论。归档记录不会证明业务动作成功。

[返回故障排查](../) · [健康诊断报告](/docs/monitoring/health/)
