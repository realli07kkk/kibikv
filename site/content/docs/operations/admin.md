---
title: kibikv-admin 运维命令速查
weight: 280
description: 从命令行查询拓扑、调整日志、维护 Proxy、分组与 slot，识别哪些动作需要先隔离。
linkTitle: 管理命令速查
---

管理租约集群的任务时使用 `--core=地址列表 --cluster=集群名`，配合 `--tasks`、`--task-change`、`--task-audit` 或 `--task-check`。示例和核对步骤见[共享任务和归档](../managed-core/#共享任务和归档)。

使用与集群版本配套的 `kibikv-admin`。在管理网运行，先用 `--version` 和 `--help` 核对版本与完整参数。一个命令只选一个操作。下面列出操作名，实际地址、组号和 token 按现场填写。

使用[共享 Core 的持久模式](../managed-core/) 时，把 `--core` 改为 `主机:端口/clusters/集群名` 并使用该集群的签名子密钥。`--shutdown` 只停止目标集群。进程日志级别、Sentinel 及跨端点操作受限。

[多节点模式](../managed-core/#6-多节点-core-演练)使用 `--core=主机A:端口,主机B:端口 --cluster=名称`。用 `--leadership` 检查当前 Master 和选主版本（`leader.epoch`）。需要手动[切换 Master](../managed-core/#连接和核对)时使用 `--switch-master --record-epoch=N --confirm`，原 `--step-down` 仍兼容。结果未知时用 `--operation=操作 ID` 查询。只读演练期间禁止普通管理写，不能直接执行本页的后端操作。

## 兼容旧集群名

单机 Core 和 Proxy 可用 `cluster_name`、`cluster_auth` 读取原 `product_name`、`product_auth` 的值。Core 恢复来源可用 `backup_restore_source_cluster`。命令行可用 `--cluster-name`、`--cluster-auth`，仍接受旧拼写。凭据优先放在受保护的配置文件。不要对 `--clusters` 使用全局名称或口令。

Admin 离线预检、锁诊断、配置导入导出接受 `--cluster` 或原 `--product`。同层新旧项同时指定时必须完全相同。冲突时先核实原名称与凭据。先升级全部读端，再换输入字段，回退前恢复旧拼写。不得改动原名称大小写、etcd 路径或存量备份前缀。

## 只读排查从哪里开始

需要独立监控业务入口时，将 `--cluster-plan` 与 [`--probe=keys|sample|metrics`](/docs/monitoring/availability/) 配合使用。它与 Core 在线核对互斥。

用 [`--cluster-plan`](/docs/deployment/plans/) 检查整套布局。显式追加 `--core` 可核对实际路由和副本。

服务尚未启动时，用 [`--deployment-preflight` 检查本机配置](/docs/deployment/preflight/)。需要核对实际 etcd 集群与数据集群的命名空间时，另用 [`--etcd-preflight`](../metadata/)。

```sh
./bin/kibikv-admin --core=127.0.0.1:18080 model
./bin/kibikv-admin --core=127.0.0.1:18080 recovery
./bin/kibikv-admin --core=127.0.0.1:18080 --group-status
./bin/kibikv-admin --core=127.0.0.1:18080 --proxy-status
./bin/kibikv-admin --core=127.0.0.1:18080 --slots-status
./bin/kibikv-admin --proxy=127.0.0.1:11080 stats
```

`--core=ADDR` 和 `--proxy=ADDR` 都指定管理地址。二者都能查 `config`、`model`、`stats`、`slots`。Core 还能查 `group`、`proxy` 和 [`recovery`](../recovery/)。开启分权时用[Admin 子密钥](/docs/security/)签名。直连 Proxy 时核对集群认证，保护 `--auth`、配置输出及调试日志。

## 通过 Core 执行

| 操作对象 | 命令入口 |
| --- | --- |
| [接管后归档](../recovery/) | `--recovery-ack` 需同时指定原记录的 `--record-epoch`、`--record-version` 与 `--confirm`。先核对目标实际状态 |
| [代理接入](../proxies/) | `--list-proxy`、`--create-proxy`、`--online-proxy`、`--reinit-proxy`、`--remove-proxy` |
| [存储组和复制](../groups/) | `--list-group`、`--create-group`、`--group-add`、`--sync-action`、`--resync-group`、`--replica-groups`、`--group-del`、`--remove-group` |
| [主库切换与高可用](../ha/) | `--promote-server`、`--sentinel-add`、`--sentinel-del`、`--sentinel-resync` |
| [slot 与队列](../slots/) | `--slot-action` 的 `--create`、`--create-some`、`--create-range`、`--remove`、`--disabled`、`--interval`。`--rebalance` 默认预览。`--slots-assign` 只改映射 |
| [ACL](../acl/) | `--acl` 回读，`--acl-set=FILE` 先预览，`--acl-sync` 重推当前版本 |
| [远端 RDB](../rdb/) | `--rdb-analysis-remote-fetch` 发起拉取与分析 |
| [PITR](../pitr/) | `--pitr-list`、`--pitr-get` 查状态。`--pitr-create`、`--pitr-cancel`、`--pitr-remove` 会影响恢复流程或解除维护 |

## 进程操作有什么影响

- 单机 Core 和直连 Proxy 都支持 `--log-level=LEVEL` 与 `--shutdown`。临时调高日志级别时记录原值，采集后调回。关闭前移除流量入口、协调进程管理器，Core 还需确认后台任务和拓扑锁。若关闭返回 EOF，先看实际进程和日志。
- Core 的 `--reload` 刷新拓扑缓存并处理待同步路由，不会重新读取启动 TOML。先核对正在进行的动作，配置修改按[参数管理](../parameters/)的生效方式操作。
- 直连 Proxy 的 `--reset-stats` 影响计数基线，`--forcegc` 可能增加请求延迟。先保存现场，避免例行触发。`--fillslots=FILE` 可配合 `--locked` 直接装载路由，`--start` 启动代理服务。仅在已隔离且明确由人工维护路由时使用。

## 直接连接 etcd

`--etcd-preflight`、`--core-list`、`--show-lock` 用于核对端点、集群和持有者。`--config-dump` 导出拓扑，`--config-convert` 只转换本地文件。`--config-restore` 与 `--remove-lock` 的前置条件见[元数据恢复](../metadata/)。不要给所有命令统一追加 `--force` 或 `--confirm`。
