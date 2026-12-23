---
title: KibiKV 是什么
linkTitle: 产品介绍
weight: 10
description: 了解 Proxy、slot 和 Group 如何协作，再判断业务是否适合透明分片。
---

KibiKV 把多个基于 Valkey 的存储组组合成一个逻辑数据库。应用把命令发给 Proxy，扩容时可以继续使用原来的业务地址。一个产品名对应一套独立的集群元数据。

## 一次 GET 会到哪里

![Proxy 把购物车请求路由到 slot 136，Dashboard 负责更新映射]({{% image-url "architecture.png" %}})

1. 客户端向 Proxy 发送 `GET cart:{42}`。Proxy 取出标签 `42`，计算 `CRC32("42") % 1024`，得到 slot 136。
2. Proxy 查本地 slot 表，找到这个 slot 对应的 Group。图中它属于 Group 1。组内的 KibiKV Server 负责存储、复制和持久化。
3. 运维人员通过控制台或命令行调整 slot 分布。Dashboard 在外部 etcd 保存拓扑和产品锁，向 Proxy 下发新 slot 表。日常读写无需逐次查询 etcd。

## 什么时候适合使用

- **缓存容量随业务增长**。按用户或订单分散键，扩容时把部分 slot 移到新组。一个大键仍由一个分片承载，增加组数无法拆开它。
- **关联数据需要一起操作**。把同一用户的购物车和优惠券放在同一标签下。避免给全站用户使用同一个标签。
- **需要统一观察和管理多个分片**。用控制台核对拓扑、比较代理延迟、规划迁移。监控采集和故障转移需要单独配置。

如果业务依赖跨分片原子事务、任意模块命令或原生 Cluster 重定向，请先做[命令预检](/docs/reference/commands/)。准备试用时，从[快速开始](/docs/quick-start/)选择路径。
