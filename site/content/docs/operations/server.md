---
title: Server 准入、持久化与槽检查
weight: 145
description: 为新节点准备透明分片、迁槽认证和持久化，区分槽的路由归属与磁盘恢复后的实际数据。
linkTitle: Server 准入与持久化
---

## 新节点为什么加不进组

使用随包的 `kibikv-server` 和独立的 `valkey.conf`。当前版本使用定制 Valkey 9.2.2。Dashboard 同时检查引擎身份与 `SLOTSINFO` 能力。普通 Valkey 或旧 Redis 内核不能直接混入。

1. 核对监听地址、独立端口、数据目录、进程文件和服务身份。保持 `codis-enabled yes`，关闭 `cluster-enabled`。透明分片模式不支持 forkless，配置冲突会阻止启动。
2. 分开验证 Dashboard、Proxy 服务账号和节点间迁槽认证。迁槽使用 `codis-migration-auth-user` 和 `codis-migration-auth-pass`，都为空时回退到 `requirepass`。启用 ACL 时先在隔离组检查源端能通过目标授权。
3. 用有权检查该节点的管理连接查询 `INFO server`、`INFO persistence`、`INFO replication` 和 `SLOTSINFO`。确认无加载、角色与复制关系符合预期，再按[加入 Group](../groups/)的步骤纳管。

## 先验证恢复能力再开放写入

按照容许的数据丢失窗口安排 RDB 和 AOF。核对 `dir`、`dbfilename`、AOF 目录及磁盘余量。检查最后一次落盘结果、文件生成时间和重启后的测试键。RDB 归档只复制已有文件。需要[数据闪回](../pitr/)时，提前开启带时间戳的 AOF 并演练。

透明分片开关、RDB 导出开关与导出密钥变更需要重启。迁槽认证与导出限速可以运行期调整，仍需把期望值保存在受保护的部署配置中。恢复或换代前先验证目标版本可加载文件，不假定跨内核的 RDB、AOF 或 DUMP 可以直接复用。

## 路由与数据对不上

- 在业务入口用 `SLOTSHASHKEY 'cart:{42}'` 算槽号，再用 `SLOTSMAPPING 136` 看该代理的实际路由。开启 ACL 时查询映射需要 `CLUSTER SLOTS` 权限。
- 直连对应 Server，在正确 DB 用 `SLOTSINFO` 检查有键的槽。没有出现在结果中的空槽仍可能归本组负责。必要时用 `SLOTSSCAN 136 0 COUNT 20` 小批检查，保护返回的键名。
- 迁槽期间两侧都可能有数据。先查[动作队列](../slots/)，保留源、目标和副本信息。避免用删槽、改映射或直接在副本写入来修复差异。
