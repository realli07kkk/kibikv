---
title: OpenTelemetry 指标字典
linkTitle: 指标字典
weight: 65
description: 查询原生 OpenTelemetry 指标的中文含义、单位、类型、标签和缺测条件，按名称找到对应的 Grafana 看板。
---

切换 Master 时先看 `kibikv_core_handoff_pending` 和 `kibikv_core_lease_remaining_seconds`。未就绪的接管耗时见 `kibikv_core_takeover_incomplete_duration_seconds`。部分分组受限时，按 `resource_type` 查看 `kibikv_core_blocked_resources`，再到「Core 高可用」核对受影响的对象。数量为零不能单独证明就绪。

容量试排、调度等待和目录发布放弃按进程统计。`kibikv_core_catalog_placement_steps` 记录每轮试排展开的搜索步数，缓存复用另计。若搜索耗尽，先看[容量碎片](../../operations/managed-core/#处理容量碎片)。入口差额缺测、能力检查受阻或版本不足时按[控制面看板](../grafana/#09-控制面与-etcd)排查。

共享任务按 `cluster_id` 查询。执行中与待核对分别看 `kibikv_core_tasks_running` 和 `kibikv_core_tasks_review`，未确认通知另看 `kibikv_core_task_deliveries_pending`。只有 Master 上报这些数据，缺测时先确认哪个节点是 Master。

共享部署可搜索 `kibikv_core_cluster_online`，结合 [Core 与 etcd 看板](../grafana/#09-控制面与-etcd) 判断单个集群是否停止。租约模式还需按集群跨节点核对 `kibikv_core_leader_ready`，单台备节点返回 0 属于正常情况。

[内置观察](../../operations/managed-core/#内置观察) 启用后，按 Core 实例和集群 ID 核对 `kibikv_core_failover_sample_stale` 及 `kibikv_ha_health_available`。备节点没有活动巡检样本。旧服务身份被拒绝时核对自动拉起和密钥回收。

## 打开看板

需要启动本机环境、导入 JSON 或查看截图时，先读 [Grafana 看板图解](../grafana/)。在面板标题旁的信息图标中找到 `kibikv_` 开头的原始名称，用浏览器页内查找定位下表。看同名指标时，要同时核对组件、范围和属性。

## 从现象选择专题

| 看板 | 先看什么 | 下一步 |
| --- | --- | --- |
| [00 全局总览](../grafana/#00-全局总览) | 采集时效、吞吐、错误率、最慢代理 P99 | 点击顶部读数或右侧专题菜单，保留时间范围 |
| [01 集群健康](../grafana/#01-集群健康) | 在线代理、扩展采集覆盖、主库、异常副本与备份 | 覆盖不足时先区分探测失败和节点真实下线 |
| [02 存储组与 slot](../grafana/#02-存储组与-slot) | 按组比较主库容量和最大复制差距，按 slot 看访问倾斜 | slot 数据不稳定时检查[流量采集](../traffic/) |
| [03 存储节点](../grafana/#03-存储节点) | 主库和副本角色、命中率、I/O 线程、复制与连接接入 | 选择单台节点并对照持久化与内存 |
| [04 持久化与内存](../grafana/#04-持久化与内存) | 碎片、fork、写时复制、RDB 和 AOF | 对齐快照、重写和延迟尖峰的发生时间 |
| [05 代理入口](../grafana/#05-代理入口) | 按地址对比入口速率、管线、事务、缓存和审计 | 区分单个客户端堆积和代理整体堆积 |
| [06 代理进程](../grafana/#06-代理进程) | 采样阶段耗时、后端连接、命令计数、镜像投递 | 选命令和阶段，检查超时对应的连接池 |
| [07 Reactor 调度](../grafana/#07-reactor-调度) | 按循环看滞后、队列和写暂停 | 传统引擎没有这组序列 |
| [08 命令与策略](../grafana/#08-命令与策略) | 命令错误率、规则命中和拒绝、热点错误码 | 观察模式的拟拒绝需和实际拒绝分开 |
| [09 控制面与 etcd](../grafana/#09-控制面与-etcd) | 集群采集、协调器错误码、持锁和续租 | 核对登记开关、租约确认记录和待核对路由 |
| [10 高可用与切换](../grafana/#10-高可用与切换) | HA 健康轮询、故障确认、选举、别名复核与路由确认结果 | 按[主库切换计时口径](../history/#核对主库切换耗时)区分多个观察者 |
| [11 数据迁移](../grafana/#11-数据迁移) | 作业进度、积压、恢复分片和 Shake 吞吐 | 按作业 ID 和启动时间定位同一批次 |
| [12 进程与遥测](../grafana/#12-进程与遥测) | 进程资源、HTTP、操作、采集与导出队列 | 先按服务筛选，再按实例和信号定位 |
| [13 主机与 etcd](../grafana/#13-主机与-etcd) | 操作系统与成员状态 | [外部采集约定](../availability/)，不计入原生指标 |
| [14 备份与恢复](../grafana/#14-备份与恢复) | 组覆盖、恢复候选集、回读与实际恢复 | 在隔离目标集群查看演练结果 |
| [15 业务入口可用性](../grafana/#15-业务入口可用性) | 逐入口、逐预期组的读回结果和耗时 | [独立探测](../availability/)，不计入原生指标 |

{{< include file="shared/otel_metrics_zh.md" >}}
