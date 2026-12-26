# 运维功能与用户指南覆盖清单

维护用户可见功能时，先从[集群运维](../site/content/docs/operations/_index.md)或[控制台菜单](../site/content/docs/console/_index.md)检查用户能否找到具体操作，再查下表定位工程依据。表格只做索引。步骤、示例和故障处理由用户站维护，协议限制与默认值按[共享来源](README.md#共享来源与发布范围)维护。

## 核对范围

建站基线见 `d589584b`。当时按“已有步骤、仅概述、缺指引”记录补充前的情况。下表只列当前任务、工程依据和用户入口。对应联调断言及未覆盖分支见[脚本覆盖表](validation/script_coverage_zh.md)，实测版本与环境见[验证索引](validation/README.md)。

- 对照 [Console 侧栏](../cmd/console/assets/shell.js) 的 13 项菜单、右上角账号入口、[安全页](../cmd/console/assets/acl.js)、[六类治理策略](../cmd/console/assets/policies.js)、[在线诊断](../cmd/console/assets/diagnostics.js)及各资源子页。区分开关、集群角色与模拟页面。
- 按 HTTP 方法和路径核对 [Core](../pkg/topom/topom_api.go) 与 [Proxy](../pkg/proxy/proxy_api.go) 的管理路由。把同一操作的预览、提交和查询归到一份指南。心跳、分发和租约等内部动作通过可观察状态说明。调试接口、内部 RPC 和旧式兼容路由不作为常规操作入口。
- 对照 [Admin 用法](../cmd/admin/main.go) 的主操作、[HA](../cmd/ha/main.go)、[Console 发现](../cmd/console/main.go)、[Proxy 启动配置](../config/proxy.toml)与[Core 启动配置](../config/core.toml)。核对命令行和部署时才能启用的能力。以下是按任务组织的覆盖范围，不逐字段复刻 HTTP API。

## 权限、准入与流量

| 控制台或部署任务 | 工程依据 | 用户指南 |
| --- | --- | --- |
| 受管多入口在线 slot 迁移与结果核对 | [迁移阶段](managed_core_zh.md#多入口在线-slot-迁移) | [发起与查证](../site/content/docs/operations/managed-core.md#在线-slot-迁移) |
| 多集群集中管理、身份、资源、选主、节点维护、状态条件、能力准入、受限分组、停服证明、多地址、内置巡检和回退 | [共享 Core](managed_core_zh.md)、[在线添加集群和高可用视图](managed_core_zh.md#第五阶段在线添加集群与值班视图) | [部署与核对](../site/content/docs/operations/managed-core.md)、[处理容量碎片](../site/content/docs/operations/managed-core.md#处理容量碎片) |
| Console 登录、集群角色、服务签名 | [管理分权](console_roles_zh.md) | [管理账号与角色](../site/content/docs/security/_index.md) |
| ACL 摘要、漂移修复和拒绝日志 | [巡检接口](kibikv_acl_zh.md#摘要巡检和定向修复) | [核对节点](../site/content/docs/operations/acl.md#核对节点授权) |
| 原生角色、成员绑定与频道权限 | [角色](kibikv_acl_zh.md#原生角色与频道授权) | [管理角色](../site/content/docs/operations/acl.md#复用角色和限制频道) |
| 访问控制、改密、固定 DB、ACL 后端重推 | [ACL](kibikv_acl_zh.md) | [ACL 用户与 DB 绑定](../site/content/docs/operations/acl.md) |
| Proxy 总 QPS 与节点执行结果 | [QPS](proxy_qps_rate_limit_zh.md) | [Proxy 限流](../site/content/docs/operations/proxy-qps.md) |
| 按用户、来源、DB、命令、键、slot、组限制请求和带宽 | [多维限流](proxy_qps_rate_limit_zh.md#多维限流) · [策略表单](../cmd/console/assets/policies.js) | [多维限流](../site/content/docs/operations/rate-limit.md) |
| 观察、灰度、补发、回滚 | [策略发布](../cmd/console/assets/policies.js) | [治理策略](../site/content/docs/operations/policies.md) |
| IP 地址组、名单试算、每 IP 并发与建连速率 | [准入策略](../cmd/console/assets/policies.js) | [IP 访问控制](../site/content/docs/operations/ip-access.md) · [连接保护](../site/content/docs/operations/connection-limit.md) |
| 危险命令拦截、AUTH 失败锁定与精确解锁 | [治理策略](../cmd/console/assets/policies.js) · [AUTH](proxy_session_auth_bruteforce_zh.md) | [命令管控](../site/content/docs/operations/command-control.md) · [AUTH 防暴破](../site/content/docs/operations/auth-guard.md) |
| 读副本、写后读主与恢复主库读取的条件 | [读路由](read_routing_zh.md) | [智能读写分离](../site/content/docs/operations/read-routing.md) |
| 静态缓存、临时规则、清理与自动准入 | [热键缓存](proxy_hot_key_cache_zh.md) | [限时缓存](../site/content/docs/operations/hot-key-cache.md) · [自动缓存](../site/content/docs/operations/auto-cache.md) |
| 影子环境、投递和丢弃 | [镜像手册](proxy_mirror_zh.md) | [命令镜像](../site/content/docs/operations/mirror.md) |
| 外连信任库、握手预检与热重载 | [证书重载](tls_zh.md#外连证书预检与重载) | [验证和重载](../site/content/docs/security/tls.md#验证和重载外连证书) |
| 后端连接、镜像和 Sentinel 的 TLS 与迁移 | [外连 TLS](tls_zh.md#后端连接) | [后端加密](../site/content/docs/security/tls.md#加密后端连接) |
| 多入口 TLS 与证书轮换 | [TLS](tls_zh.md) | [TLS 与轮换](../site/content/docs/security/tls.md) |
| 账号、管理与业务审计 | [审计](audit_zh.md) | [审计查询与导出](../site/content/docs/security/audit.md) |

## 拓扑、配置与发布

| 控制台或部署任务 | 工程依据 | 用户指南 |
| --- | --- | --- |
| 双组建群、客户端读写、命令预检 | [入门](tutorial_zh.md) · [能力边界](capability_boundaries_zh.md) | [建群](../site/content/docs/quick-start/cluster.md) · [命令检查](../site/content/docs/reference/commands.md) |
| 控制台场景演练与高风险操作核对 | [控制台运维](console_operations_zh.md) | [演练场景](../site/content/docs/quick-start/console.md) · [操作计划与结果核对单](../site/content/docs/console/records.md) · [运维助手](../site/content/docs/reference/agent.md) |
| 参考拓扑与集群就绪核对 | [集群清单](cluster_plans_zh.md) | [参考拓扑](../site/content/docs/deployment/plans.md) |
| Core 与 Proxy 部署前离线检查 | [部署档位](build_and_release_zh.md#部署前离线检查) · [Admin](../cmd/admin/deployment.go) | [部署前离线检查](../site/content/docs/deployment/preflight.md) |
| Console 静态清单、动态发现与集群缺失 | [Console](../cmd/console/main.go) | [集群发现](../site/content/docs/deployment/discovery.md) |
| Proxy 接入、重初始化、下线与客户端发现 | [资源操作](../cmd/console/assets/resources.js) · [协议扩展](proxy_protocol_extensions_zh.md) | [接入与下线](../site/content/docs/operations/proxies.md) · [注册与发现](../site/content/docs/operations/discovery.md) |
| 独享配额、Pipeline、并行度与内存 | [有状态连接](proxy_stateful_zh.md) · [Proxy 配置](../config/proxy.toml) | [连接与调优](../site/content/docs/operations/proxy-tuning.md) |
| 版本、命令及参数差异与严格准入 | [兼容性检查](valkey_kibikv_server_zh.md#版本差异与严格准入) | [检查内核兼容性](../site/content/docs/operations/server.md#检查内核兼容性) |
| Server 准入、持久化、Group 和复制动作 | [引擎](valkey_kibikv_server_zh.md) · [资源操作](../cmd/console/assets/resources.js) | [Server](../site/content/docs/operations/server.md) · [Group](../site/content/docs/operations/groups.md) |
| 计划切换、Sentinel 协调选举和结果核对 | [切换状态](planned_failover_zh.md) · [OTLP 分段计时](opentelemetry_zh.md#协调器与故障切换) | [发起计划切换](../site/content/docs/operations/ha.md#发起计划切换) · [耗时核对](../site/content/docs/monitoring/history.md#核对主库切换耗时) |
| Sentinel、HA 巡检、手动提升与原主库处置 | [HA](../cmd/ha/main.go) · [拓扑](architecture_zh.md) | [主库切换](../site/content/docs/operations/ha.md) |
| 全局 SCAN、DBSIZE、INFO 和内存查询 | [协议扩展](proxy_protocol_extensions_zh.md) | [逻辑库巡查](../site/content/docs/operations/inspection.md) |
| 自动 Rebalance、计划扩缩容 | [slot 分片](../cmd/console/assets/slots.js) | [扩容与缩容](../site/content/docs/operations/scale.md) |
| 客户端跟踪、失效与连接预算 | [跟踪协议](proxy_stateful_zh.md#客户端缓存失效) | [使用客户端缓存](../site/content/docs/operations/proxy-tuning.md#启用客户端缓存失效) |
| WAIT 和 WAITAOF 确认与连接配额 | [复制和落盘确认](proxy_stateful_zh.md#复制和落盘确认) | [使用确认命令](../site/content/docs/operations/proxy-tuning.md#确认复制和落盘) |
| RESET 与 CLIENT UNBLOCK | [会话](proxy_stateful_zh.md#会话重置和解除阻塞) | [解除等待](../site/content/docs/monitoring/sessions.md#解除等待或重置会话) |
| slot 归属巡检、节点索引检查、异步批次状态与控制 | [引擎巡检](online_diagnostics_zh.md#slot-归属巡检与异步批次) | [slot 归属与异步批次](../site/content/docs/operations/slots.md#检查-slot-归属与异步批次) |
| 按数量或区间迁移 slot、动作暂停、阻塞与取消 | [slot 分片](../cmd/console/assets/slots.js) · [引擎迁移](valkey_kibikv_server_zh.md) | [手动 slot 迁移](../site/content/docs/operations/slots.md) |
| 容量预测、缩容模拟、压测对比 | [容量](capacity_zh.md) · [压测工具](../tools/kibikv-bench/README.md) | [容量预测](../site/content/docs/operations/capacity.md) · [压测基线](../site/content/docs/operations/benchmark.md) |
| 智能均衡、一次性提交与效果复核 | [智能均衡](smart_balance_zh.md) | [智能均衡](../site/content/docs/operations/balance.md) |
| slot 迁移窗口、固定与自适应调速 | [调速](smart_balance_zh.md) | [slot 迁移调速](../site/content/docs/operations/migration-pace.md) |
| 函数库灰度、差异、补发、回滚和扩容 | [版本与分组](parameters_zh.md#valkey-函数库) | [函数库](../site/content/docs/operations/parameters.md#管理-valkey-函数库) |
| Valkey 分批变更与回滚 | [内核参数](parameters_zh.md#valkey-在线参数) | [分批变更](../site/content/docs/operations/parameters.md#分批修改-valkey-在线参数) |
| 参数差异、动态覆盖、模板与回滚 | [参数管理](parameters_zh.md) | [参数组](../site/content/docs/operations/parameters.md) |
| 定时任务、批量探测、配置补发、通知及待核对 | [任务](tasks_zh.md)、[共享调度](managed_core_zh.md#第四阶段运维接管) | [任务中心](../site/content/docs/operations/tasks.md)、[多节点接管](../site/content/docs/operations/managed-core.md#共享任务和归档) |
| 同代升级、受控排空与异常处置 | [计划退出](runtime_and_recovery_zh.md#计划退出与停服确认) · [升级](kibikv_rename_migration_zh.md) · [发布](tasks_zh.md) | [同代升级](../site/content/docs/deployment/upgrade.md) · [滚动升级](../site/content/docs/operations/rollout.md) |
| 接管后待核对事项、未完成记录与确认归档 | [路由和接管](runtime_and_recovery_zh.md) · [Admin](../cmd/admin/core.go) | [接管后待核对事项](../site/content/docs/operations/recovery.md) |
| 管理端查询、日志级别、统计重置、拓扑刷新与进程控制 | [Admin](../cmd/admin/main.go) | [命令速查](../site/content/docs/operations/admin.md) |

## 数据保护与诊断

| 控制台或部署任务 | 工程依据 | 用户指南 |
| --- | --- | --- |
| RDB 上传、远端拉取、联合分析和历史对比 | [分析](rdb_analysis_zh.md) | [RDB 分析](../site/content/docs/operations/rdb.md) |
| 主库主动快照、维护窗口、AOF 重写 | [持久化任务](backup_zh.md#主动快照与重写) | [主动生成](../site/content/docs/operations/backup.md#按需生成快照或重写-aof) |
| 跨组停写、协调快照与恢复准入 | [协调快照](backup_zh.md#协调快照) | [停写并协调快照](../site/content/docs/operations/backup.md#停写并协调快照) |
| 新集群隔离恢复、预检与回读 | [备份](backup_zh.md#独立集群恢复) | [隔离恢复](../site/content/docs/operations/backup.md#在新集群上执行隔离恢复) |
| 归档、保留、S3、读回校验、恢复演练 | [备份](backup_zh.md) | [备份归档](../site/content/docs/operations/backup.md) · [S3 校验](../site/content/docs/operations/s3.md) |
| AOF 时间点恢复、维护锁和失败处置 | [PITR](pitr_flashback_zh.md) | [数据闪回](../site/content/docs/operations/pitr.md) |
| etcd 预检、持久锁、拓扑导入导出 | [协调器](etcd_3_7_implementation_record_zh.md) · [恢复步骤](tutorial_zh.md) | [元数据与锁](../site/content/docs/operations/metadata.md) |
| 数据迁移外部端点的证书校验 | [迁移配置](data_migration_zh.md) | [外部端点 TLS](../site/content/docs/migration/_index.md#外部端点-tls) |
| 数据迁移模式、预检、逐键核对、停写切换 | [迁移](data_migration_zh.md) | [迁移流程](../site/content/docs/migration/_index.md) · [接口](../site/content/docs/migration/api.md) |
| 迁移过滤、目标限速、断流恢复 | [迁移调优](data_migration_zh.md) | [迁移高级选项](../site/content/docs/migration/tuning.md) |
| Valkey 内核延迟、复制压缩与持久化指标 | [内核诊断](online_diagnostics_zh.md#valkey-内核诊断) | [节点指标](../site/content/docs/monitoring/latency.md#查询-valkey-内核) |
| 健康报告、延迟采样、慢请求 | [在线诊断](online_diagnostics_zh.md) | [巡检](../site/content/docs/monitoring/health.md) · [延迟](../site/content/docs/monitoring/latency.md) |
| 热力图、大小请求、候选内存与条件追踪 | [在线诊断](online_diagnostics_zh.md) | [流量](../site/content/docs/monitoring/traffic.md) · [追踪](../site/content/docs/monitoring/trace.md) |
| 会话分组、短连、独享连接和批量终止 | [在线诊断](online_diagnostics_zh.md) | [客户端会话](../site/content/docs/monitoring/sessions.md) |
| Server 慢日志和大请求日志 | [在线诊断](online_diagnostics_zh.md) | [Server 日志](../site/content/docs/monitoring/server-logs.md) |
| 历史对比、快照、CSV、Prometheus 与主动上报 | [监控](history_monitoring_zh.md) · [OpenTelemetry](opentelemetry_zh.md) | [历史与指标](../site/content/docs/monitoring/history.md) · [Grafana 看板图解](../site/content/docs/monitoring/grafana.md) · [指标字典](../site/content/docs/monitoring/metrics.md) |
| 业务入口探测、外部告警与恢复目标 | [独立探测](cluster_plans_zh.md) · [监控](opentelemetry_zh.md) | [独立业务探测](../site/content/docs/monitoring/availability.md) · [恢复复盘](../site/content/docs/operations/resilience.md) |
| 监控链路与采集覆盖 | [健康与缺测](online_diagnostics_zh.md) · [告警记录](alerts_zh.md) | [监控链路](../site/content/docs/monitoring/coverage.md) |
| 告警、静默、抑制、通知与恢复 | [告警](alerts_zh.md) | [告警中心](../site/content/docs/monitoring/alerts.md) |

## 后续增量检查

1. 变更侧栏、子页、策略、管理路由、Admin 操作或启动开关时，按任务调整本表和[脚本覆盖表](validation/script_coverage_zh.md)，保持任务名和顺序一致。没有联调断言时明确登记缺口。纯内部变更无需增加公开页面。
2. 确认指南回答入口、权限与前置条件、操作、成功条件、失败和恢复。共用边界链接到[同一来源](README.md#共享来源与发布范围)。由其他栏目主讲的任务，从运维首页直接链接。
3. 更新[站点目录](../site/README.md)，运行 `python3 site/check.py` 核对任务名、运维、监控和安全子页的目录可达性与本清单的链接。用 `python3 -B -m unittest scripts/validation/operations/test_operations.py` 复核任务顺序和用例登记。新增功能、角色权限和操作结果仍需对照实现与实际执行结果。
