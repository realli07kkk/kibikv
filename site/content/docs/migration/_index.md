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
- 任务结束后，Dashboard 会先尝试保存历史，再显示终态。重启前检查工作区是否可写以及日志中有无 `data migration store` 写入警告。重启恢复已保存的历史。先用[接管核对](/docs/operations/recovery/)查看最后记录的进度与停止原因，核实旧进程已结束，再对账并决定是否重建任务。记录可能滞后，不能把写入计数当作可续传的位置。

> [!WARNING]
> 全量默认按 `rewrite` 覆盖同名键。不要在共享目标上启用 `empty_db_before_sync`，它会对所有目标分片执行 `FLUSHALL`，连过滤范围以外的数据也会删除。

## 外部端点 TLS

手填单机、Redis Cluster 或 KibiKV 分片时，可单独指定外部服务器的信任库。当前产品自动使用 [Dashboard 后端身份](kibikv/#后端-tls)。

1. 同步升级 Dashboard 和 `kibikv-shake`。在 Dashboard 配置 `data_migration_external_tls_ca_file = "/etc/kibikv/tls/external-ca.pem"`，也可选择 `"system"` 使用系统信任库。确保两个进程都能读取。新建任务前重启 Dashboard。
2. 在源端或目标端填写实际 TLS 端口，勾选该端的 TLS。各手填端点共用上述信任库，不发送产品的客户端证书。若外部服务要求双向认证，这条路径无法连接。
3. 点击「只读预检」。证书必须覆盖每个实际拨号地址，包括发现的 IP 和副本。握手失败时核对 CA、有效期和地址。遇到未验证证书的警告时，先检查信任库和进程版本，再创建任务。

留空沿用旧行为，手填 TLS 端点首次连接不校验服务端证书。未勾选 TLS 的手填端点仍走明文。旧任务保留原配置，变更后请重新创建任务。
