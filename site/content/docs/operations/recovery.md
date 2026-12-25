---
title: Core 接管后核对路由与未完成操作
linkTitle: 接管后待核对事项
weight: 275
description: 检查锁持有者、Proxy 实际 slot 表、主库和副本的复制历史，定位丢失确认记录的入口，归档已核实的旧任务。
---

多节点 Core 已启用共享任务时，使用集群密钥、地址列表和 `--cluster`。按[共享任务和归档](../managed-core/#共享任务和归档)区分原操作记录和任务执行记录。维护仍在时禁止归档 PITR。

旧 Core 失联、slot 迁移中断、发布超时或主库切换后，先暂停新的拓扑变更和重复提交。若旧持有者可能仍在运行，按[元数据与锁恢复](../metadata/)隔离旧实例，确认只有一个 Core 持锁。接管查询不会抢锁或自动修复数据。

## 读取现场

使用同版本的 `kibikv-admin` 和 Core 管理地址。开启分权时使用[管理工具子密钥](/docs/security/)。结果包含内部地址、进程标识、复制历史和任务信息，请保存在受控位置。

```sh
./bin/kibikv-admin --core=127.0.0.1:18080 recovery
```

1. 先看 `owner_confirmed` 是否为 `true`。核对 `local_epoch` 与当前锁创建版本。`snapshot_changed`、`journal_uncertain` 或 `operations_uncertain` 为 `true` 表示现场发生变化或写入结果待核对。先确认协调器健康和持有者，再重新采样。
2. 查看 `groups`。主库和所有副本都应为 `matched`。角色不符、上游错误、链路断开或复制历史不一致时，按[复制同步](../groups/)和[主库切换](../ha/)流程核实。即使角色一致，也要核对复制延迟和业务数据。检查维护标记、待处理选举和提升步骤。
3. 逐台检查 `proxies`。核对 `token`、启动时间和 `boot`。`route_drift` 时看 `routes.different_slots`，`master_evidence` 时看 `routes.different_evidence`。`identity_changed` 或 `reinit_required` 需先核实实例身份，再按[上线流程](../proxies/)处理。`legacy` 需要独立核对旧实例的路由和版本。
4. 检查 `pending_assignments`、`slot_actions` 及 `dispatches.pending`，确认哪些[slot 动作](../slots/)还在执行。`dispatches.last` 只代表最近完成的一批。不要用其中一个入口的成功推断其他入口。

每轮查询有总时限。不可达、探测超时或采样中成员改变时，输出可能不完整。看不到某条操作记录也不能证明它没有执行，特别是升级前启动的作业。

## 判断入口能否接流

| 现象 | 处理 |
| --- | --- |
| `not_sent` | 这次没有送出。先核对当前归属，稳定 slot 允许按最新拓扑补发 |
| `unknown` | 可能已执行。先对照实际 slot、角色和进程，避免重复切换主库或重复迁移 |
| `confirmed` | 该入口已对本批次应答。确认之后是否又换过进程、变更过拓扑 |
| `legacy` | 旧版仅返回成功，核对实际 slot 表和真实业务读写 |
| `master_conflict` | 比较 `conflicting_groups`、真实主库及 Sentinel 配置版本。确认新主库并同步受影响组，避免强推旧地址 |

无论最新结果是 `not_sent`、`unknown` 还是 `legacy`，只要还有 `conflicting_groups`，对应组就存在未解除的主库冲突。先核对 Sentinel、主库和各入口，旧入口需升级后重新同步并取得带摘要的确认记录。其他组可独立核对。

`accepting` 表示入口当前允许接收新连接，仍要经过准入限制。`draining` 表示正在排空，`serving` 还要求路由稳定、没有待核对冲突且满足在线条件。旧的 `ready` 可在排空中为真。slot 迁移中 `serving` 可能暂时为假，不能据此自动摘掉全体入口。确认实际路由与目标一致，并从各入口验证测试键后再恢复流量。

## 归档接管前的操作记录

出现 `operation ledger full, reconcile outstanding jobs` 时，协调器中没有可自动淘汰的旧记录。先确认未完成任务，切勿为了腾出空间直接删除记录或批量确认。

查看 `review_operations` 中的 ID，逐条检查 `operations.entries` 中的 `epoch`、`version`、`state`、`stage` 和 `outcome`。`confirmed` 数量只涵盖已确认的目标前缀。先查[任务中心](../tasks/)、[滚动升级](../rollout/)、[数据迁移](/docs/migration/)或 [PITR](../pitr/) 的真实执行结果。保留原主机的日志和文件，检查独立进程是否还在工作。本次接管后发起的操作仍从原功能页面处理。若新任务与待核对记录争用同一发布目标，先核对原记录。更换任务 ID 不会绕过保护。

只有接管前留下、仍标记为待核对且已完成现场核实的记录，才能用下面的命令归档。三个变量取自同一条原始记录，依次是操作 ID、原始 `epoch` 和记录版本 `version`。不要用当前的 `epoch`、全表 revision 或任务尝试次数替代。

```sh
./bin/kibikv-admin --core=127.0.0.1:18080 \
  --recovery-ack="$OPERATION_ID" --record-epoch="$RECORD_EPOCH" \
  --record-version="$RECORD_VERSION" --confirm
```

返回 `OK` 后再次执行 `recovery`，核对该条已关闭并保留原结果。版本变化时重新读取，禁止循环确认。PITR 仍占用维护标记时先走原恢复流程。归档只关闭核对记录，不停止进程、不重放命令、不释放 slot 锁或维护标记，也不会把结果未知改写为成功。
