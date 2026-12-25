---
title: 全局 SCAN、键数与内存排查
weight: 155
description: 只读巡查逻辑 DB，理解物理键数与按 slot 归属统计的差异，处理过期游标和不稳定拓扑。
linkTitle: 全局扫描与内存排查
---

通过 Proxy 业务端口执行以下检查。用 `CLIENT INFO` 核对实际 DB，启用统一 ACL 时再用 `ACL WHOAMI` 确认用户。按需在受控入口开启对应选项并重启。全局查询可能访问所有主库，先限制并发，确保数据来自同一稳定拓扑。

## 两种键数为什么不一致

| 想知道什么 | 查询和开关 | 结果含义 |
| --- | --- | --- |
| 逻辑 DB 实际负责多少键 | `DBSIZE` 需要 `global_dbsize_enabled` | 按主库和所负责的 slot 汇总，排除其他组的残留 |
| 主库上物理存放多少键 | `INFO AGGREGATE KEYSPACE` 需要 `global_info_enabled` | 当前 DB 的物理计数可能包含错分片残留。无参 INFO 不能替代汇总 |
| 一个存储节点的状态 | `INFO 主库地址 replication` 或 `SLOTSINFO 主库地址` | 地址必须是当前路由表中的实际地址，查询在当前 DB 执行 |

两种统计都没有跨主库的快照保证。先排除并发过期、写入、slot 迁移和主库切换。权限不足、缺 slot、拓扑不稳定或单个主库异常时，不要把失败解读为零。授权前评估用户能否查看其他前缀的数量或名称。

## 分页检查指定前缀

开启 `global_scan_enabled`，确认全部 slot 已分配且无迁移。统一 ACL 需核对 `SCAN`、`SLOTSSCAN` 和 `TYPE` 权限。

```text
SCAN 0 MATCH order:* COUNT 200 TYPE string
```

1. 用返回的十进制游标替换下一次请求的 `0`。中途返回空页仍要继续，只有游标为 `0` 才结束。`COUNT` 是提示值。
2. 保持同一 Proxy 进程、账号、ACL 版本、DB、匹配模式和类型。游标有效期为 5 分钟，也可能提前被淘汰。过期、换入口或收到拓扑变更的 `TRYAGAIN` 后，等状态稳定再从头开始。
3. 读取端按原始键去重。单页过大时减小 COUNT 或简化模式。不要依据一次扫描直接批量删键。

### 按订单号查找同一组键

如果业务键原本就带有相同的哈希标签，例如 `order:{42}:status` 和 `order:{42}:total`，可以把完整标签写在第一个通配符之前。

```text
SCAN 0 MATCH order:{42}:* COUNT 200 TYPE string
```

共享身份下，Proxy 可直接扫描这个标签所在的 slot。精确键名也适用。若使用 `order:{4?}:*`、`*{42}:*` 等不能确定首个标签的模式，或会话使用统一 ACL，仍按全表扫描。即使只查一个 slot，也需要完整稳定的 slot 表，并继续翻页到游标为 `0`。切勿为加快扫描直接修改存量键名，改变标签可能改变数据归属。

## 确认内存与对象

先对已知键执行 `MEMORY USAGE order:sample`，再按需使用 `object_enabled` 下的 `OBJECT ENCODING`。`memory_extensions_enabled` 下的 `MEMORY STATS` 汇总各主库、覆盖所有 DB，`MEMORY DOCTOR` 需指定主库地址。

开启 `global_randomkey_enabled` 后可在当前 DB 做加权抽样。若要系统找出大键和增长来源，优先做[RDB 对比](../rdb/)。
