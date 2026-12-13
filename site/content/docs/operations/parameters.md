---
title: 参数对比、模板与回滚
linkTitle: 参数、模板与回滚
weight: 210
description: 核对节点的启动值、目标值和实际运行值，按实例灰度发布动态参数组。
---

在「运维工具 → 参数管理」按组件或参数名检索，勾选「仅显示差异」，展开到具体节点。开启分权后管理员可发布、补发和回滚，运维与 DBA 可查看。

## 先判断是否能在线修改

| 对象 | 支持项 | 何时生效 |
| --- | --- | --- |
| Proxy | `proxy_max_clients`、`session_max_pipeline`、`session_recv_timeout`、`session_send_timeout`、`proxy_raw_passthrough` | 新连接。超时按毫秒填写，调低连接数不会断开存量连接 |
| Dashboard | `migration_parallel_slots` | 下一轮选择迁槽任务 |
| Dashboard | `migration_async_maxbulks`、`migration_async_maxbytes`、`migration_async_numkeys` | 下一次构造半异步迁槽操作 |
| Valkey | 已采集的内存、连接、淘汰策略和 AOF 状态 | 只读 INFO 样本，缺测时没有值 |

其他启动参数按部署流程更新文件并重启。`proxy_qps_limit` 走独立的[Proxy 限流](../proxy-qps/)入口。

## 灰度调整一个参数

1. 记录节点当前启动值、运行值和目标值。无覆盖项时以节点自己的启动值为准，不能只与版本默认值比较。
2. 点「新增参数组」，选择 Proxy，勾选一个需要覆盖的参数，例如 `session_max_pipeline`。先限定一台测试代理。不指定目标会包括当前和后续加入的所有节点。
3. 「仅保存为模板」可以保留方案，不改变运行值。使用模板时重新核对范围。同一节点的同一参数不能重复覆盖。
4. 「预览配置差异」后确认发布。用新连接验证，核对目标与运行值、节点版本和回执。对已确认落后的节点使用「重新下发」。

## 撤销

在配置历史中选择两个版本比较。移除某个覆盖项会恢复各节点自己的启动值。版本回滚作用于整套参数组和模板，不会改动启动文件、ACL、独立治理策略或中止已经开始的迁移。
