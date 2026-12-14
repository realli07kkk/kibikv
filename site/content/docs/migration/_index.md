---
title: 数据迁移
weight: 90
description: 将 Redis 单机、Redis Cluster 或另一个 KibiKV 集群的数据迁入当前产品，并在切流前核对结果。
---

## 先选迁移路径

同一产品内改变槽归属请用[集群均衡](/docs/operations/balance/)。跨集群搬数据时，在控制台选择目标产品，打开「数据集成 → 数据迁移」。每个任务由 Dashboard 启动一个 `kibikv-shake` 进程，直接连接两端的数据节点。

1. 确认[迁移模式](modes/)，核对[过滤、写入限速和重连](tuning/)，根据源选择[单机](standalone/)、[Redis Cluster](redis-cluster/)或[另一个 KibiKV](kibikv/)。仅需一次全量可看[RDB 快照](rdb/)。
2. 核对实例与 DB 范围，在表单点击「只读预检」。预检检查连接、身份、DB 和命令是否存在，不启动复制，也不能代替写权限测试。
3. 在隔离目标演练后再安排正式窗口。按[停写与业务切换](cutover/)结束写入进程，做一次新的[逐键校验](verify/)，再分批切流。

## 开始前的保护措施

- 确认 FE、Dashboard 和 worker 版本匹配，Dashboard 主机可执行 `kibikv-shake`，能直连所有节点并有足够的工作区空间。
- 优先使用空目标并保留可恢复的备份。冻结拓扑，暂停迁槽、提升和 Dashboard 重启。手工拓扑和外部集群需要人工监控。
- 保护任务目录。其中的 `spec.json` 含明文凭据，报告可能含键名。需要复核时先保留任务，删除终态任务会尝试清理目录。
- 任务结束后，Dashboard 会先尝试保存历史，再显示终态。重启前检查工作区是否可写以及日志中有无 `data migration store` 写入警告。重启只恢复已保存的历史，运行中的任务需要重新创建。

> [!WARNING]
> 全量默认按 `rewrite` 覆盖同名键。不要在共享目标上启用 `empty_db_before_sync`，它会对所有目标分片执行 `FLUSHALL`，连过滤范围以外的数据也会删除。
