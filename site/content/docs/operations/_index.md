---
title: 集群运维
weight: 60
description: 从 ACL、限流和热点排查，到主库切换、扩缩容、发布、备份和恢复，按任务找到对应控制台入口。
no_list: true
---

从业务现象选择操作。先在控制台确认集群和环境，变更前保存当前版本和节点状态。找不到按钮时先核对[集群角色](/docs/security/)和功能开关。

同一套 Core 需要管理多个数据集群时，先看[共享 Core 的持久管理、多节点接入与回退](managed-core/)。租约模式下的分组间调整见[在线 slot 迁移](managed-core/#在线-slot-迁移)。

## 访问控制与限流

| 要解决的问题 | 操作指南 | 控制台入口 |
| --- | --- | --- |
| 开通账号、改密、限制键或固定 DB | [ACL 用户与 DB 绑定](acl/) | 安全与限流 → 访问控制 |
| 整台代理过载，出现 `qps limit exceeded` | [Proxy QPS 限流](proxy-qps/) | 安全与限流 → Proxy 限流 |
| 只限某个用户、命令、键或分片 | [多维限流与带宽控制](rate-limit/) | 治理策略 → 多维限流 |
| 限制来源网段、试算白名单 | [IP 访问控制与地址组](ip-access/) | 治理策略 → IP 访问控制 |
| 短连接激增、单个 IP 占满连接 | [IP 连接保护](connection-limit/) | 治理策略 → IP 连接保护 |
| 临时拦截删除等操作 | [高危命令管控](command-control/) | 治理策略 → 高危命令管控 |
| 连续认证失败、误锁 NAT 出口 | [AUTH 防暴破与解锁](auth-guard/) | 安全与限流 → AUTH 防暴破 |

「治理策略」位于「安全与限流」。初次发布先看[灰度、补发与回滚](policies/)。管理账号、加密和事后核查分别见[控制台分权](/docs/security/)、[TLS 证书轮换](/docs/security/tls/)和[审计日志](/docs/security/audit/)。

## 热点、读写分离与镜像

- **让报表读副本**。先检查复制与 Replica Group，再配置[智能读写分离](read-routing/)，决定副本落后时回主还是拒绝。
- **单个键过热**。在[热点与流量](/docs/monitoring/traffic/)核对 DB 和读写比例。已知键使用[限时热键缓存](hot-key-cache/)，热点频繁变化时评估[自动热点缓存](auto-cache/)。
- **验证影子环境**。用[命令镜像](mirror/)复制选定请求。要搬运存量数据或切换业务，使用[数据迁移](/docs/migration/)。

## 节点与高可用

| 任务 | 从这里开始 |
| --- | --- |
| 接入 Proxy、停止分配流量或下线 Proxy | [Proxy 接入与下线](proxies/) · [注册与客户端发现](discovery/) · [连接配额与 Pipeline](proxy-tuning/) |
| 新建存储组、增加副本、检查复制方向 | [Server 准入与持久化](server/) · [Group 与复制同步](groups/) |
| 评估故障影响、计算业务 RTO 与 RPO | [恢复目标与演练复盘](resilience/) · [入口探测](/docs/monitoring/availability/) |
| 主库失联、主库计划切换或接入自动故障转移 | [Sentinel、HA 与主库切换](ha/) |
| 核对键数、扫描前缀与查看内存 | [全局 SCAN、DBSIZE 与 INFO](inspection/) |

## 容量与 slot 迁移

1. 在「slot 分片」做[容量预测与缩容模拟](capacity/)，结合隔离环境的[拓扑预检与压测基线](benchmark/)，判断是否需要[扩容或缩容](scale/)。
2. 已知范围时用[手动 slot 迁移与 Action 队列](slots/)。按 QPS、带宽或内存规划时用[智能均衡](balance/)。
3. 设置[slot 迁移调速与暂停条件](migration-pace/)，对比执行前后业务延迟、复制和负载。

## 配置变更与发布

- 在「参数管理」[比较节点差异、下发参数组或回滚](parameters/)。
- 在「任务中心」[安排定时任务与结果通知](tasks/)，处理重启后待核对的任务。
- 变更版本前检查[同代升级与回退](/docs/deployment/upgrade/)，满足排空条件后分批做[Proxy 滚动升级](rollout/)。
- 替换配置或重启前，先做[部署前离线检查](/docs/deployment/preflight/)。需要从命令行排障或维护，查阅[kibikv-admin 命令速查](admin/)。

## 备份、分析与恢复

| 任务 | 操作入口 | 先确认 |
| --- | --- | --- |
| 找大键、比较多个组和不同日期 | [RDB 分析与历史对比](rdb/) | 文件来源、时间与过滤条件 |
| 留存快照、检查完整性、演练恢复 | [备份归档](backup/) · [S3 异地校验](s3/) | 每组已有 RDB，归档不触发生成快照 |
| 将一个组恢复到误操作之前 | [PITR 数据闪回](pitr/) | 停写窗口、带时间戳的 AOF 和进程管理 |
| Core 换机、路由下发或任务中断 | [接管后待核对事项](recovery/) | 当前持有者、实际复制关系和各 Proxy 的确认结果 |
| 导出拓扑、排查 Core 持久锁 | [etcd 元数据与锁恢复](metadata/) | 集群名、活动实例和锁的创建版本 |

## 巡检、告警与故障定位

日常从[健康诊断报告](/docs/monitoring/health/)和[告警中心](/docs/monitoring/alerts/)开始。出现延迟尖峰时，对照[历史快照与指标](/docs/monitoring/history/)、[请求延迟](/docs/monitoring/latency/)和[后端日志](/docs/monitoring/server-logs/)。影响范围集中时使用[条件追踪](/docs/monitoring/trace/)或[客户端会话](/docs/monitoring/sessions/)定位。
