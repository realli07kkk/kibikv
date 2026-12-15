---
title: 客户端连接与读写
linkTitle: 应用开发
weight: 40
description: 复用普通 Redis 客户端，验证连接地址、协议、DB 和键的分片规则。
---

## 先确认连接的是 Proxy

在[本地双组集群](/docs/quick-start/cluster/)中，应用连接 `127.0.0.1:19000`。`11080` 提供代理管理接口，`6379` 与 `6479` 是存储节点。应用直连这些节点会绕过路由和入口策略。

```sh
./bin/valkey-cli -h 127.0.0.1 -p 19000 PING
./bin/valkey-cli -h 127.0.0.1 -p 19000 CLIENT INFO
```

期望看到 `PONG` 和当前会话。核对 `db`，特别是使用绑定 DB 的 ACL 账号时。连接池中的每条连接都要按实际部署完成认证。初次接入选普通连接、RESP2，核实客户端是否自动发送 `HELLO`、`CLIENT SETINFO`、`SELECT` 等命令。

## 给有关联的键加标签

下面用同一位顾客的两份清单求交集。请在演练环境运行，确保下列两个键尚未使用。

```sh
./bin/valkey-cli -p 19000 SADD 'basket:{42}' milk tea
./bin/valkey-cli -p 19000 SADD 'saved:{42}' tea
./bin/valkey-cli -p 19000 SINTER 'basket:{42}' 'saved:{42}'
./bin/valkey-cli -p 19000 SLOTSHASHKEY 'basket:{42}' 'saved:{42}'
```

两份清单都含 `tea`。两键共享标签 `42`，槽号均为 136。把其中一个标签改为 `0`，默认配置下 `SINTER` 会返回 `CROSSSLOT`。即使不同标签碰巧落入同一个槽，也不满足同标签约束。

## 拆分请求与失败处理

- `MGET` 可以跨槽读取，结果按输入键顺序返回。跨分片读取没有全局快照。
- 同一条 `MSET` 中多次写同一个键，成功时以最后一个值为准。使用多条并行后端连接时，这一顺序只适用于单条命令内的重复键。滚动升级期间，仍有旧版 Proxy 时应先在客户端合并重复键。
- `MSET`、`DEL` 等可以分发到多组，失败时可能有部分组已经执行。超时后先核对数据，尤其要避免盲目重试计数、出队等操作。
- 要求相关键一起执行时，先核对[命令兼容性](/docs/reference/commands/)。事务依赖显式开关、同一迁移单元和同一条连接。脚本应声明所有访问的键。
