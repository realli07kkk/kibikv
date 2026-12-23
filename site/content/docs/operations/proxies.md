---
title: Proxy 上线、重初始化与下线
linkTitle: Proxy 上线与下线
weight: 130
description: 选择自动或手动纳管方式，区分在线注册与可用性，安全移除异常代理。
---

## 新增业务入口

先核对产品名、后端身份、管理签名、证书和业务及管理两组地址。Dashboard 需要访问 Proxy **管理端口**，应用访问业务端口。下面的地址仅适用于本地示例。

| 启动选择 | 适用情况 |
| --- | --- |
| `--dashboard=127.0.0.1:18080` | 已知活动 Dashboard，启动时请求上线 |
| `--etcd=…` | 从 etcd 中发现该产品的 Dashboard |
| 省略以上参数和 `--fillslots` | 等待在「Proxy 实例 → 创建 Proxy」输入管理地址，或通过 Admin 纳管 |
| `--fillslots=FILE` | 使用受控的离线 slot 表。无法自动跟随在线拓扑变更，不用于普通扩容 |

三种显式上线方式互斥。`--etcd-config` 可单独提供连接参数。手工纳管前确认 Proxy 进程已运行。首次创建使用 `--create-proxy`，重复 token 会被拒绝。`--online-proxy` 可更新同 token 的注册信息并重新初始化，先确认实际进程与地址。

```sh
./bin/kibikv-admin --dashboard=127.0.0.1:18080 --list-proxy
./bin/kibikv-admin --dashboard=127.0.0.1:18080 --proxy-status
./bin/kibikv-admin --proxy=127.0.0.1:11080 slots
```

核对路由与 Dashboard 一致，检查 ACL、限流、治理策略回执，再通过新业务地址做读写抽查。监控错误率后才增加权重。

## 在线列表与健康检查

在线租约仅说明入口能更新登记。接管、切主或重启后，按[接管核对](../recovery/)检查 `accepting`、`draining`、`serving`、启动标识与实际路由。注册成功仍需通过业务端口读写已知测试键。

启用 `etcd_register_online` 后，Proxy 上线后异步维护带租约的记录。`cluster_nodes_compat = "all"` 要求开启注册。客户端发现视图可能因注册延迟、租约未到期或 etcd 不可用而陈旧。它只提供连接入口，仍需对业务端口做独立探测。

SDK 的握手配置、在线地址核对与回退步骤见[Proxy 注册与客户端发现](../discovery/)。

## 异常修复与移除

- 进程存在但配置或 slot 表未确认时，检查管理地址、签名、TLS 和产品身份。必要时选定一个 token 执行 `--reinit-proxy`。该操作会重新下发配置，可能影响连接。等状态和应用请求恢复后再处理下一台。
- 计划下线时先从业务入口摘流，核对[活动会话](/docs/monitoring/sessions/)与剩余容量。确认对象后在控制台移除，再核实进程、注册记录和业务入口。
- 强制移除只用于已经隔离、确认不会再启动的异常实例。关停失败后还需业务和管理端口都明确拒绝连接。超时或分区不能证明已退出。遇到 `reinit_required` 时先恢复管理连通性，核查重新初始化结果，暂缓冲突的路由变更。

逐节点换版本时参考[滚动升级](../rollout/)。
