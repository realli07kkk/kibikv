---
title: Proxy 注册与客户端发现
weight: 132
description: 检查 SDK 获取的地址和逻辑 slot，区分 Cluster 发现、Sentinel 发现与实际故障转移。
---

普通客户端直接连接[已上线的 Proxy](../proxies/)。当 SDK 启动时要求拉取节点列表，先记录它使用的发现命令，再按最小范围开启。所有公布的地址都必须从应用网络可达。

## 先让单个入口可用

以下是对支持 Cluster 发现的客户端做隔离演练的 Proxy 配置。修改后重启该节点。

```toml
cluster_nodes_compat = "self"
cluster_discovery_enabled = true
```

先用测试连接核对 `CLUSTER NODES`、`CLUSTER SLOTS` 或 `CLUSTER SHARDS`，再测试 SDK 初始化、读写、重连。只依赖 NODES 时无需开启额外的发现命令。`READONLY` 和 `READWRITE` 完成握手，副本选择仍由[读写分离](../read-routing/)控制。

客户端看到的 16384 个逻辑 slot 只用于选择入口，真实存储仍使用 1024 个 slot。检查真实归属用 `SLOTSHASHKEY` 和 `SLOTSMAPPING`。SDK 依赖重定向、真实副本拓扑或按逻辑 slot 做多键判断时，先查[命令兼容性](/docs/reference/commands/)并实测。

## 多个 Proxy 互相发现

1. 给各入口配置同集群的 etcd 在线注册和必要权限，设置 `etcd_register_online = true`。核对通告地址和 TLS。不要在同一个列表混合明文和 TLS 入口。
2. 将 `cluster_nodes_compat` 改成 `"all"`。等待上线注册与 `cluster_nodes_refresh_period` 刷新，逐台回读列表并从应用侧验证每个地址。
3. 进程崩溃后，在线记录等租约过期才会消失，其他 Proxy 在下一次成功刷新后移除该入口。若 etcd 持续读取失败，旧地址可能长期保留。将 Proxy 从流量入口移除时逐台核对列表和客户端实际连接，不要按固定时间判断完成。`cluster_state:ok` 只说明发现视图覆盖完整。失联或列表不一致时检查 etcd、租约与实际业务探活。

## 客户端只会查询 Sentinel

可以单独开启 `sentinel_discovery_enabled`。在该 Proxy 上用 `SENTINEL get-master-addr-by-name 集群名` 或 `SENTINEL get-primary-addr-by-name 集群名` 查询，集群名完全匹配时返回当前 Proxy 的业务地址。不会订阅故障转移或选主。要保护真实主库，请部署[Sentinel 高可用](../ha/)。

撤回发现能力前先让应用改用可用入口并刷新连接池和缓存地址，再逐台关闭对应开关。
