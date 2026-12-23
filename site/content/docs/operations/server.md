---
title: Server 准入、持久化与 slot 检查
weight: 145
description: 为新节点准备透明分片、slot 迁移认证和持久化，区分 slot 的路由归属与磁盘恢复后的实际数据。
linkTitle: Server 准入与持久化
---

## 新节点为什么加不进组

使用随包的 `kibikv-server` 和独立的 `valkey.conf`。当前版本使用定制 Valkey 9.2.2。Dashboard 同时检查引擎身份与 `SLOTSINFO` 能力。普通 Valkey 或旧 Redis 内核不能直接混入。

1. 核对监听地址、独立端口、数据目录、进程文件和服务身份。保持 `codis-enabled yes`，关闭 `cluster-enabled`。透明分片模式不支持 forkless，配置冲突会阻止启动。
2. 分开验证 Dashboard、Proxy 服务账号和节点间 slot 迁移认证。slot 迁移使用 `codis-migration-auth-user` 和 `codis-migration-auth-pass`，都为空时回退到 `requirepass`。启用 ACL 时先在隔离组检查源端能通过目标授权。
3. 用有权检查该节点的管理连接查询 `INFO server`、`INFO persistence`、`INFO replication` 和 `SLOTSINFO`。确认无加载、角色与复制关系符合预期，再按[加入 Group](../groups/)的步骤纳管。

## 检查内核兼容性

1. 进入「Group 与 Server → 内核兼容性」，点「检查内核差异」。填写 Group ID 或留空检查整个产品，点击「开始检查」。启用分权时需要 DBA 或管理员。Dashboard 服务身份需要 INFO、SLOTSINFO、COMMAND INFO、COMMAND LIST、CONFIG INFO 和 CONFIG GET 权限。
2. 确认对照主库可用，再看各节点版本、DB 数和命令数。组内与逻辑主库比较，跨组与第一个非空组的主库比较。每页最多 32 行，拓扑变化时从头检查。发现「不可用」先看连接、证书和权限。「存在差异」时核对命令描述和[参数管理](../parameters/)中的灰度值。不会直接覆盖配置。
3. 「不兼容」表示未满足严格基线。核对 `valkey_version` 为 9.2.2，进程加载结束，`codis-enabled yes`、`cluster-enabled no`、`forkless-infrastructure-enabled no`，各节点 DB 数符合预期。对缺失或参数个数不符的命令，检查是否重命名、被禁用或版本不同。检查包含 450 个数据进程命令及子命令。参数中心受管的 38 项也需要能识别和读回。额外命令只计数。
4. 默认维持基础准入。需要强制执行时，先在 Dashboard 将 `valkey_admission_databases` 设为实际 DB 数，默认 16，再启用 `valkey_strict_admission_enabled = true` 并重启。先用测试组验证加主库、加副本和 slot 迁移，注意大批 slot 迁移的元数据查询开销。准入失败时补齐检查权限和引擎能力再试。确认恢复基础检查的风险后，可关闭严格开关并重启。已有成员不会被自动移除。

巡检只检查节点声明的能力，并不证明某个应用账号可执行命令。应用还需满足 [Proxy 命令边界](../../reference/commands/)和 ACL 规则。

## 先验证恢复能力再开放写入

按照容许的数据丢失窗口安排 RDB 和 AOF。核对 `dir`、`dbfilename`、AOF 目录及磁盘余量。检查最后一次落盘结果、文件生成时间和重启后的测试键。普通归档复制已有 RDB。需要新快照时在备份任务中显式选择主动快照。需要[数据闪回](../pitr/)时，提前开启带时间戳的 AOF 并演练。

透明分片开关、RDB 导出开关与导出密钥变更需要重启。slot 迁移认证与导出限速可以运行期调整，仍需把期望值保存在受保护的部署配置中。恢复或换代前先验证目标版本可加载文件，不假定跨内核的 RDB、AOF 或 DUMP 可以直接复用。

## 路由与数据对不上

- 在业务入口用 `SLOTSHASHKEY 'cart:{42}'` 算 slot ID，再用 `SLOTSMAPPING 136` 看该代理的实际路由。开启 ACL 时查询映射需要 `CLUSTER SLOTS` 权限。
- 直连对应 Server，在正确 DB 用 `SLOTSINFO` 检查有键的 slot。没有出现在结果中的空 slot 仍可能归本组负责。必要时用 `SLOTSSCAN 136 0 COUNT 20` 小批检查，保护返回的键名。
- slot 迁移期间两侧都可能有数据。先查[动作队列](../slots/)，保留源、目标和副本信息。避免用删除 slot、改映射或直接在副本写入来修复差异。
