---
title: 常用配置默认值
weight: 20
description: 查阅当前版本的协议、连接、ACL、限流、监控、任务、备份与迁移配置示例值。
---

以下值取自当前版本随附的示例配置。请按部署版本和实际加载的文件核对。修改启动配置前复制一份到独立路径，安排在维护窗口重启相应组件。示例文件中的 `product_name` 与旧配置省略该项时的取值可能不同。

## Proxy 协议、连接与治理

{{% defaults "proxy" %}}

字节预算、ACL 共享连接、后端并行度和运行时模式见[连接配额与 Pipeline](/docs/operations/proxy-tuning/)。未知扩展见[命令参考](../commands/)。开启有状态命令时，同时检查进程、账号和后端节点三个维度的独享连接上限。先达到的上限生效。具体适用条件见[命令兼容性](../commands/)。

在控制台发布的[限流目标](/docs/operations/proxy-qps/)和[参数组](/docs/operations/parameters/)会影响运行值。判断是否生效，请查看目标节点的回执和实际读数。

## Dashboard 监控、任务与数据保护

{{% defaults "dashboard" %}}

历史采集、迁移任务和终态记录各有独立配置。并发上限针对非终态任务。降低保留数量前先导出需要的报告，旧任务被淘汰时可能清理对应目录。详见[监控与诊断](/docs/monitoring/)和[数据迁移](/docs/migration/)。
