---
title: 安全管理
no_list: true
weight: 70
description: 分别保护控制台、管理接口、业务客户端和后端连接。
---

给应用开账号，请看[ACL 用户、命令权限与 DB 绑定](/docs/operations/acl/)。给同事开通控制台权限，请用本页的「管理账号与授权」。

| 需要保护的对象 | 操作指南 |
| --- | --- |
| 建连与认证 | [IP 白名单](/docs/operations/ip-access/) · [IP 连接保护](/docs/operations/connection-limit/) · [AUTH 防暴破与解锁](/docs/operations/auth-guard/) |
| 业务请求 | [Proxy QPS](/docs/operations/proxy-qps/) · [多维限流](/docs/operations/rate-limit/) · [高危命令管控](/docs/operations/command-control/) |
| 通信与追溯 | [TLS 与证书轮换](tls/) · [审计、查询与导出](audit/) |

## 区分三类身份

| 身份 | 管理位置 | 验收动作 |
| --- | --- | --- |
| 运维人员 | Console 本地账号与集群角色 | 只读用户能查看授权集群，不能改拓扑 |
| 应用 | Proxy 单密码或统一 ACL | 允许的键读写成功，越权请求被拒绝，实际 DB 正确 |
| 内部服务 | Core 网关密钥、服务子密钥、后端和 etcd 凭据 | Proxy 能上线，Core 能采样，未授权访问被拒绝 |

先限制网络可达范围。控制台登录不会替代业务认证，入口 TLS 也不会自动保护后端、etcd 或镜像链路。完成文件分发后，在 Core 和每台 Proxy 上分别做[部署前离线检查](/docs/deployment/preflight/)。

## 共享 Core 的授权范围

[共享 Core](/docs/operations/managed-core/) 需要登录并使用按集群签发的服务子密钥。在「共享集群」中按名称选择，或在授权范围填写 `cluster:<UUID>`，同名集群和 `*` 不授予共享集群权限。全局账号管理员仍能分配权限。多节点 Proxy 另需本集群的 `proxy-control.key` 和校验 Master 身份和选主版本的 etcd 权限。Console 使用签名目录，服务端过滤可见集群。以下通用子密钥和名称优先级适用于单机模式。

## 为新环境启用控制台登录

1. 用同一版本的 Console、Core、Proxy、Admin 和 HA。在 Console 主机准备私有父目录。目标账号目录必须尚不存在。通过受保护文件提供一行 12 至 256 字节的初始口令。

   ```sh
   ./bin/kibikv-console --init-console=/etc/kibikv/console < /protected/initial-password
   ```

2. 将 `gateway.key` 安全分发给受管 Core，并配置 `console_gateway_key_file`。仅向 Admin、HA、Proxy 各自分发 `codis-admin.key`、`codis-ha.key`、`codis-proxy.key`，分别用进程环境变量 `KIBIKV_CORE_KEY_FILE` 指向自己的子密钥。
3. 为浏览器入口配置 HTTPS。保留原监听和发现参数，Console 追加 `--console-auth-dir=/etc/kibikv/console`。协调重启各组件，确认未登录访问 Console 的 `/list` 返回 401，未签名直访 Core 的 `/topom` 返回 403。
4. 用初始 `admin` 登录，在「管理账号与授权」按集群分配角色。日常查看使用 `reader`，诊断处置使用 `operator`，拓扑与数据操作使用 `dba`，审计查询使用 `auditor`。限制全局管理员数量并保留可用的恢复账号。

## 按集群分配角色

只有在 `*` 上拥有 `admin` 权限的全局管理员能新增、停用、重置和删除管理账号。先选集群，再指定一个角色。对单个集群的明确授权优先于 `*`。例如全局只读、仅负责订单集群的运维人员，可以给 `*` 分配 `reader`，给订单集群分配 `operator`。

| 角色 | 主要职责 |
| --- | --- |
| `reader` | 查看授权集群的拓扑、健康、历史与诊断 |
| `operator` | 诊断采集、会话处理、治理策略、QPS、缓存、告警与 AUTH 解锁 |
| `dba` | 修改拓扑、迁移、RDB 备份与 PITR，查看治理状态 |
| `auditor` | 查询审计及基础状态，无变更权限 |
| `admin` | 管理集群 ACL、参数发布、任务操作及审计配置 |

编辑账号时密码留空表示保留，冲突时刷新后重新合并。保留至少一名有效的全局管理员。用新会话核对集群列表，在演练环境分别检查允许和拒绝的操作。账号目录只由一个 Console 实例读写，备份时保护整个目录。轮换管理密钥需协调同一信任域中的 Console、Core 和各服务子密钥。

## 验证业务连接

需要加密时，在 Proxy 配置中分别设置 `tls_cert_file` 和 `tls_key_file`。要求双向 TLS 时再设置 `tls_client_ca_file`。重启后原端口只接受 TLS，同步调整业务客户端与探活。管理端口需要独立配置。

单密码模式使用 `session_auth`。统一 ACL 模式还需准备后端服务身份、用户规则和 Proxy 的 `codis_acl_enabled`，确认各节点已应用同一版本。用新连接执行 `AUTH`，以 `ACL WHOAMI` 和 `CLIENT INFO` 确认身份与绑定 DB。避免把凭据放入命令历史、截图或故障报告。
