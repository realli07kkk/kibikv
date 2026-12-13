---
title: 迁移错误与排查
weight: 80
description: 从任务阶段、错误信息和日志找出失败原因，判断是否需要重建。
---

## 先找失败阶段

记录任务 ID、当前产品、`phase`、退出码和最后一次成功采样时间。详情没有增量日志时，查看 `console_tail` 和 Dashboard 日志。避免发送带有凭据的 `spec.json`。

| 现象 | 优先核对 |
| --- | --- |
| `data migration is disabled` | Dashboard 的 `data_migration_enabled` 和配置生效情况 |
| 找不到 worker | Dashboard 工作目录、`data_migration_shake_bin` 与执行权限 |
| `slots are not assigned` 或 `slot migration action` | 先补齐目标槽或等迁槽结束，重新预览 |
| `WRONGPASS` 或连接超时 | 在 Dashboard 所在网络检查实际分片地址、认证和 TLS |
| `BUSYKEY` 或 `extra_keys` 非零 | 目标是否已有数据、范围和冲突策略。先隔离或备份目标 |
| `CROSSSLOT` | 找出跨分片的多键命令或事务，评估能否调整键设计 |
| `stopped` 但有错误 | 检查强制终止、退出码和各分片最终确认位置 |

## 能否继续上次任务

Dashboard 重启或 worker 退出后不能从原位置跨进程恢复。新建任务会重新读取全量，先检查目标已有写入，避免直接覆盖。增量阶段的有限重连只适用于满足条件的同一进程，不能保证所有断流可恢复。重新运行后按[切换清单](../cutover/)重新核对。
