---
title: 用户指南
description: 面向应用开发者、DBA 和运维人员，适用于当前使用 Valkey 9.2.2 和外部 etcd 3.7.x 的 KibiKV。
outputs: [HTML, markdown, print, LLMSFULL]
---

**手册版本　{{% edition %}}** · [确认适用版本](reference/versions/) · [按症状排障](troubleshooting/)

第一次使用，先看[请求如何找到分片](introduction/)，再按[快速开始](quick-start/)完成一次读写。已有 Redis 应用可以先[检查命令](reference/commands/)，再[规划迁移](migration/)。

维护现有集群时，从[集群运维](operations/)按任务找入口。常用操作包括[开通 ACL 账号](operations/acl/)、[设置 QPS](operations/proxy-qps/)、[按用户限流](operations/rate-limit/)、[主副本切换](operations/ha/)和[备份恢复](operations/backup/)。

准备变更可先看[操作计划与结果核对单](console/records/)。委托助手排查时，先明确[只读范围和停止条件](reference/agent/)。
