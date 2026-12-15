---
title: 备份归档与恢复演练
weight: 250
description: 配置定时归档，验证各组 RDB 与槽表，演练从备份集恢复到隔离环境。
---

在「RDB 数据分析 → 备份归档」操作。启用控制台分权后使用 DBA 或管理员账号。Dashboard 把各组已有的 RDB 和采集时的拓扑保存成备份集。**快照生成和归档是两项工作**，仅开启定时归档可能每天保存同一份旧文件。

## 按需生成快照或重写 AOF

先按下方流程确认普通归档能读到各主库最新文件。目录来源须直接对应实际文件，推荐使用已验证的远程导出。检查磁盘和写时复制内存余量，避开迁槽、切主、PITR 和其他持久化任务。Dashboard 身份需要 INFO、CONFIG GET、LASTSAVE 和 BGSAVE 权限，重写另需 BGREWRITEAOF。

1. 配置 `backup_snapshot_enabled = true`，按需设置 `backup_maintenance_window = "23:00-04:00"`。窗口按 UTC+8 计算，留空全天。默认一次只向一个组发起任务，`backup_maintenance_parallel` 可设 1 至 8。`backup_maintenance_timeout` 默认每组 30 分钟。重启 Dashboard。
2. 在「备份归档」选择一个组，点「仅生成 RDB」，核对目标和负载后确认。检查回执中的保存计数和 LASTSAVE。单组操作不创建归档。确认演练通过后点「生成并归档全部组」。导出文件过旧、节点重启或期间又发生保存时，先核对来源及其他调度，不要把缺组记录当完整集使用。
3. 需要定时生成时设置非零 `backup_interval` 和 `backup_scheduled_snapshot = true`。仅配置间隔仍会归档已有文件。恢复原行为时先关闭定时生成。窗口外不发起新的保存，运行中的任务会继续。
4. 如需重写，单独启用 `backup_rewrite_enabled = true`。确认该主节点已开启 AOF 后选组并点「重写 AOF」。核对重写计数、写入状态和时长。可以配置 `persistence-failed` 告警。

取消只会停止后续派发和等待。结果未知时先看[内核诊断](../../monitoring/latency/#查询-valkey-内核)和节点日志。不要重复触发。普通备份集的快照时间按组记录。需要共同停写时，请按下一节操作。

## 停写并协调快照

需要在同一个停写窗口保存所有组时，先在独立环境演练。Dashboard 除主动快照权限外还需要对所有主库执行 CLIENT PAUSE 的权限。维护窗口内所有主库同时生成快照，评估内存、磁盘、客户端超时和重试影响。

1. 在源 Dashboard 配置 `backup_enabled = true`、`backup_snapshot_enabled = true` 和 `backup_coordinated_enabled = true`。确认 `backup_coordinated_max_groups` 能覆盖全部组，默认 8，最多 64。`backup_coordinated_pause` 默认 `"3s"`，可设 1 到 30 秒，按整毫秒填写，要小于维护超时。重启 Dashboard。这个入口只能手工触发。
2. 确认槽全部归属、主库正常，无其他后台保存、切换、迁槽和暂停。**停止应用和直连写入并排空在途请求**，尤其是跨组拆分操作。记录关键业务样本。在「备份归档」点击「停写并协调快照」，核对每台暂停时长、主节点和组数后确认。
3. 各主库会暂停写入、过期和淘汰，在共同暂停时段内启动保存。排队的写入可能超时并在暂停到期后执行。取消操作也需要等待暂停自动解除。遇到超时先核实写入结果，不要盲目重试，也不要并行操作 CLIENT UNPAUSE。
4. 在详情确认每组保留了暂停回执，整批状态已完成，文件、校验和拓扑均正常。任一组超出窗口、保存失败或文件校验失败时不要混用各次文件。确认服务已恢复，排除原因后重新生成整批。停用时关闭 `backup_coordinated_enabled` 再重启。
5. 如需限制[隔离恢复](#在新产品上执行隔离恢复)，在目标端启用恢复功能并设置 `backup_restore_require_coordinated = true`。预检会拒绝未经共同停写或证据不完整的备份集。即使各节点时钟不同，也要核对过期时间和业务样本。跨组应用事务仍由业务自行保证。

## 先手工归档一套

以下是 Dashboard 的目录模式示例。用独立的持久卷，确认容量至少能容纳现有保留集和新一轮，限制服务用户之外的访问。

```toml
backup_enabled = true
backup_directory = "/var/lib/kibikv/backups"
backup_source_directory = "/srv/rdb"
backup_interval = "0"
backup_stale_after = "36h"
backup_retention_days = 7
```

1. 由快照生产方将每个组的完整文件原子替换到 `/srv/rdb/<组号>/dump.rdb`，如 `/srv/rdb/1/dump.rdb`。组目录与文件均不能是符号链接。自行核对文件与主库的对应关系。
2. 若要从各主库直接采集，先配置[远程拉取](../rdb/)，再将 `backup_source_directory` 留空。确认各主库最近的快照已经生成。
3. 让 Dashboard 加载配置后点「立即归档」。核对预期组数、实际成功组数、字节数、RDB 生成时间、采集时间及校验提示。若期间切主或迁槽，等拓扑稳定后重做。

## 定时执行与告警

先验收手工备份，再把 `backup_interval` 改成例如 `"24h"`。非零周期最短 5 分钟，首次调度就会执行。手工归档不重置周期。单产品同一时间只能执行一个操作。

关注 `backup_max_file_bytes`、`backup_max_bytes` 和保留天数。最近完整集、待核对和未送达的备份可能继续占用空间。用[告警中心](/docs/monitoring/alerts/)配置缺失、过期、不可用和失败通知。异地副本见[S3 上传与校验](../s3/)。

升级前为额外一套完整备份和清理时的读盘预留容量。若最新归档存在错槽、缺少 CRC 或快照时间未知等问题，系统还会保留最近符合恢复基本条件的一套。清理过期完整集前会核对替代集的磁盘清单、文件身份和各组 SHA-256。发现 `corrupt` 时先保护旧副本，检查磁盘并重新归档。若清单与记录不符导致 `storage`，备份调度会停止。先保留现场，核对持久卷、文件权限和可信清单，修复后再重启 Dashboard。

## 如何判断能否恢复

1. 选定备份集，执行「重新校验」，查看「恢复前检查」。缺组、格式不符、槽归属变化、生成时间未知或跨度过大时先查清影响。各组文件即使时间相同也没有全局一致性保证。
2. 在受控管理网下载每组文件，比对大小和 SHA-256。保留该备份集的主库与槽归属记录。旧式未分权入口默认禁用原始下载。
3. 准备同版本、隔离、空目录的恢复实例，按原组对应放置 RDB。避免旧 AOF 或自动复制覆盖恢复结果。在隔离环境按备份时的槽表核对每个组，抽查各 DB 的关键数据、过期时间和业务总量，记录恢复耗时与可接受的数据缺口。
4. 恢复前检查不会替你加载文件或切换应用。单独恢复受保护的[元数据](../metadata/)、配置、身份和密钥，确认业务读写、复制和权限后再制定切流计划。不要把备份文件直接覆盖到在线主库。

## 在新产品上执行隔离恢复

只在全新的隔离环境操作。需要完整本地归档，包括原产品的子目录、任务 JSON 和所有组文件。不要直接使用 S3 的上传清单。先核验归档来源及其中的函数库代码。加载函数会执行初始化逻辑。

1. 创建与来源不同的产品。按原来的组号和全部 1024 槽分配，每组仅一个空白的 KibiKV Server 9.2.2 主节点。确认没有地址别名指向原库，关闭外部写入，保持无 Proxy、无副本、无 Sentinel，停止迁移和其他自动化。检查 `codis-enabled yes`、`maxmemory-policy noeviction`、`forkless-policy require-fork`、DB 数、时钟、内存和磁盘。目标的所有 DB 和函数库必须为空。
2. 在目标 Dashboard 使用独立的持久目录，只读挂载可信归档根目录。备份服务账号需要读取 INFO、CONFIG GET、DBSIZE、DUMP、PEXPIRETIME、FUNCTION LIST 和迁移状态，以及 SELECT、SLOTSCHECK、RESTORE、FUNCTION LOAD、BGSAVE 和 LASTSAVE 权限。将变更入口限制在隔离管理网。

```toml
backup_enabled = true
backup_directory = "/var/lib/kibikv/recovery"
backup_snapshot_enabled = true
backup_restore_enabled = true
backup_restore_source_product = "orders-old"
backup_restore_source_directory = "/mnt/readonly/backups"
backup_maintenance_timeout = "2h"
```

3. 重启目标 Dashboard，打开「备份归档 → 恢复到隔离空集群」。填源备份集 ID，点「只读预检」。目标没有开启本机归档来源时，普通归档可能提示不可用，隔离预检独立使用只读挂载。复核组数、键数、函数库数、最早快照和时间差。单个键名或 DUMP 不得超过 64 MiB，最多 1024 个 DB。每组函数库最多 256 个、合计 8 MiB，各组需相同。
4. 十分钟内输入目标产品名，在维护窗口内点「执行隔离恢复」，复核所有地址后确认。按组执行，单次任务受 `backup_maintenance_timeout` 约束。等待所有组保存和最终校验完成。核对写入、过期、回读键数，抽查业务数据与权限。此流程不复制策略、账号或证书，不接入业务。另行补齐元数据、复制和流量验证。
5. 如提示清单、校验、槽表或身份变化，检查来源与目标版本，重新预检。停止、超时或失败时保持隔离，检查每组实际内容和持久化状态。已有写入不会撤销，任务不会自动续跑。使用另一套空白目标重新演练，完成后关闭 `backup_restore_enabled` 并卸载来源。
