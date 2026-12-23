---
title: 与 Redis、Redis Cluster 和 Codis 的区别
weight: 10
description: 从客户端连接、分片规则和存量系统迁移三个角度选择接入方式。
---

## 按现有系统判断改动

| 现有系统 | 接入 KibiKV 时先检查什么 | 容易忽略的差异 |
| --- | --- | --- |
| 单机 Redis | 把测试客户端指向 Proxy，先用普通连接和 RESP2 | 代理会限制管理命令。某些多键操作会拆分，另一些要求共享标签 |
| Redis Cluster | 列出 SDK 启动时使用的发现命令和重定向行为 | Cluster 客户端看到的 16384 个逻辑 slot 与 KibiKV 的 1024 个真实 slot 不能互换 |
| Codis | 先确认协调器、存储引擎和数据格式，再决定升级还是迁移 | KibiKV 继承代理分片模型，当前版本使用独立维护的 Valkey 和外部 etcd 3.7.x |

## 客户端已经启用 Cluster 模式

优先在测试环境用普通连接池对接 Proxy。若 SDK 强制执行发现握手，核对[支持的发现命令](/docs/reference/commands/)，测试新建连接和断线重连。发现视图只发布 Proxy，无法依赖它完成后端选主或处理 `MOVED`、`ASK`。

## 从 Codis 过渡

同代更名升级时保留已有的 `product_name`、etcd 命名空间、凭据、数据与工作目录。旧命令名的兼容链接只解决启动入口问题。使用 ZooKeeper、Consul、filesystem 或 Jodis 的部署需要另行规划元数据和服务发现，不能靠替换程序迁入。

跨引擎时先用一份有代表性的数据做[迁移演练](/docs/migration/)，覆盖过期时间、Stream 和脚本。避免把不同引擎的 RDB 或 AOF 直接放入新实例的数据目录。
