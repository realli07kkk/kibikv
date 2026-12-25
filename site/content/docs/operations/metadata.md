---
title: etcd 元数据与 Core 锁恢复
weight: 270
description: 检查集群命名空间、备份和恢复拓扑，安全处理活动 Core 冲突与异常遗留锁。
linkTitle: etcd 元数据与锁恢复
---

单节点模式下，每个集群只运行一个 Core 管理实例。多节点模式下，每个集群同一时刻最多有一个 Master，禁止手动删除租约锁。以下命令在管理机执行，请先把示例文件路径和集群名替换为实际值。优先检查[连接文件](/docs/deployment/)、凭据、集群 ID 和端点版本。

```sh
ETCD_CONFIG=/etc/kibikv/etcd.toml
PRODUCT=orders-test
./bin/kibikv-admin --etcd-config="$ETCD_CONFIG" --product="$PRODUCT" --etcd-preflight
./bin/kibikv-admin --etcd-config="$ETCD_CONFIG" --core-list
./bin/kibikv-admin --etcd-config="$ETCD_CONFIG" --product="$PRODUCT" --show-lock
```

[共享 Core](../managed-core/) 即使没有运行锁，也可能仍受管理目录保护。解除孤锁后仍须按原身份启动。停止管理需要显式交接，不能删除目录或名称记录。多节点的租约锁禁止通用解锁，按[选主与回退](../managed-core/#6-多节点-core-演练)核对 Master、排空操作 ID 及目录版本。

## Core 提示已有持有者

持久锁不会因进程失联自动过期。正常停止后查到 `null` 才表示当前没有锁。无 quorum、鉴权失败、读取超时都属于状态未知。

1. 记录 `admin_addr`、`owner_id`、`create_revision`。确认是否重复部署、正在升级或网络分区。能正常停止的实例先正常停机，再回读。
2. 只有确认旧实例已退出、已隔离且不会被拉起，才处理遗留锁。在现场重新读取并核对上述三项。持有者变更时停止，不要追着新版本删锁。
3. 对确认失效的锁，保留集群名称和连接文件，将查询命令中的 `--show-lock` 换成 `--remove-lock --expected-revision=原锁创建版本 --confirm`。使用 **create_revision**，不填其他 revision。结果未知或版本冲突时先重新调查，禁止循环重试。
4. 确认状态后只启动一个 Core。按[接管后待核对事项](../recovery/)复查持有者、组、slot、各入口实际路由和未完成动作。拓扑意外为空时先排查连错环境，避免初始化。

## Core 无法加载拓扑

缺失的 slot 键允许表示未分配。已存在的空值、`null`、与路径不符的 slot ID、分组 ID 或 Proxy token 会阻止加载。Core 锁、ACL、Sentinel 和 Proxy QPS 限制记录也不能用 `null` 代替有效对象。升级前若曾手工修改元数据，先核对这些记录及组成员、slot 迁移和主库切换状态。

重载失败时，查询仍可能看到上一份完整快照。暂停拓扑变更，按报错核对集群、键路径和最近一次可信备份。保留现场，避免删除异常键来绕过检查。恢复记录后重新加载，核对主库、slot 归属和待同步状态。

## 导出拓扑和预演恢复

冻结拓扑变更，在新的私有目录执行。导出在一次只读事务中取得组、slot 和 Proxy，不含业务数据、ACL、QPS、Sentinel、在线租约、路由下发记录和任务接管后待核对事项。保留单独的 etcd 和[业务备份](../backup/)。

```sh
umask 077
./bin/kibikv-admin --etcd-config="$ETCD_CONFIG" --product="$PRODUCT" --config-dump > topology.json
./bin/kibikv-admin --etcd-config="$ETCD_CONFIG" --product="$PRODUCT" --config-restore=topology.json
```

第二条命令缺少 `--confirm`，只校验并打印。组内已确认的主库配置版本保留。遇到 `invalid or unresolved master evidence` 时回到原集群检查是否仍有未完成选举或待确认的主库下发。先核实并完成同步，再重新导出。不要手工删除配置版本字段。检查输出和源文件完整性。`--config-convert=FILE` 仅用于旧文件离线转换，不能搬运业务数据。

## 在空目标恢复

停止目标集群的所有旧组件，确保不会自动启动。改用目标连接文件和目标集群名重新预检，首次恢复要求 `namespace_keys` 为 0。确认导出的节点地址不会连接到仍在提供服务的原集群。再次预演无误后，才在恢复命令末尾加 `--confirm` 写入。

中断时保留恢复进度标记，用同一个文件、同一目标重试已确认的恢复。不要手删进度键或切换旧版进程。完成后核对拓扑、补齐身份和治理配置，确认数据、复制、路由及全部业务入口，再分批切流。
