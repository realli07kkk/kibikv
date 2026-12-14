---
title: 用命令镜像观察影子流量
linkTitle: 命令镜像
weight: 120
description: 向隔离目标投递请求，检查丢弃和目标错误，判断何时停止演练。
---

镜像只投递实际转发到后端且符合过滤条件的命令。它不回填历史数据，投递至多一次，多个客户端的命令顺序也可能不同。需要迁移业务数据时使用[全量和增量同步](/docs/migration/modes/)。

## 在一台 Proxy 上试用

先准备允许接收测试数据的隔离实例。排除目标回连源集群、NAT 转回和双向镜像。镜像默认使用明文 TCP。按[后端 TLS](../../security/tls/#加密后端连接)独立配置 `mirror_tls_ca_file` 以及可选的客户端证书，避免传入敏感业务请求。示例地址仅用于说明。

```toml
mirror_enabled = true
mirror_addr = "shadow.example.internal:6379"
mirror_mode = "write"
mirror_trigger = "success"
```

修改独立的 Proxy 配置，在变更窗口重启该代理。配置按 DB 分开连接，目标需支持相应 DB。如使用认证，目标账号还需执行 `CLIENT INFO` 核对实际 DB。启用统一 ACL 时只允许 `success`。

## 确认镜像是否在工作

通过该 Proxy 写一条带短 TTL 的测试数据，在目标的相同 DB 抽查。用 [kibikv-admin](../admin/) 的 `--proxy=管理地址 stats` 或受保护的 `/api/proxy/stats/{xauth}` 查看 `mirror` 区块。

| 现象 | 下一步 |
| --- | --- |
| `commands` 未增长 | 确认请求到达这台代理、实际转发且符合写入和成功条件 |
| `connect_errors` 或 `redis_errors` 上升 | 核对地址、认证、DB 和目标命令兼容性 |
| `queued` 持续上涨或 `dropped`、`lost` 增长 | 停止扩大流量，核对目标吞吐和网络，不能假定丢失命令会补发 |

结束时将 `mirror_enabled` 设为 `false`，按原发布流程重启并确认目标流量停止。
