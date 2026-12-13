---
title: 过滤、迁移限速与断流处理
weight: 55
description: 限定迁移范围和同名键处理方式，控制目标分片写入速度，判断能否继续增量复制。
---

## 先限定范围

创建前核对 `filter` 的前缀、DB 和命令条件。可在 `allow_key_prefix`、`block_key_prefix`、`allow_db`、`block_db`、`allow_command`、`block_command` 中指定范围。先用匹配和不匹配的样本演练全量与增量，检查多键命令和依赖键是否仍完整。

`restore_behavior` 的 `rewrite`、`skip`、`panic` 分别对应全量 RESTORE 时覆盖、跳过或遇冲突失败。增量发生 `BUSYKEY` 会终止。**启用 `empty_db_before_sync` 会清空所有目标分片的全部 DB**，过滤条件无法保护其他数据。

## 目标写入太快或追平太慢

- `target_redis_max_qps` 约束每个目标分片的所有写连接。两片各限 2000，均匀分布时合计约 4000。控制台填 0 表示沿用默认值。迁移直连数据节点，[Proxy 限流](/docs/operations/proxy-qps/)不控制这条链路。
- `writer_parallel` 控制每个目标分片的有序写连接数，`pipeline_count_limit` 控制 Pipeline。先看目标延迟和待确认的 `pending_entries`，再逐项调整并演练。
- `scan` 模式可用 `scan_count` 控制扫描批量，`scan_dump_parallel` 控制 DUMP 读取并发，`scan_queue_size` 限制队列。源端延迟升高时先降低读取压力。

## 增量断开后的决定

`sync` 的「高级选项」可设置 `source_reconnect_attempts`，每个源分片整个任务累计最多 5 次，0 关闭。仅在两端都是单机或固定分片主库、未优先读副本、全量已确认且原进程仍处于增量阶段时考虑。需支持 PSYNC2 并能核对两端身份与复制信息。

只有源端位置连续、所有写入已确认且能继续部分复制时才恢复。观察 `reconnect_attempts`、`reconnects` 和 `recovering`。只要还有分片在恢复，即使 `aof_lag_bytes` 很小也不能切流。配置[迁移告警](/docs/monitoring/alerts/)，保存完成报告。

worker 退出、任务已停或 Dashboard 重启后不能跨进程续传。复核已写入数据与目标冲突策略，再决定是否从头开始。切换前按[停写核对](../cutover/)与[逐键校验](../verify/)验收。
