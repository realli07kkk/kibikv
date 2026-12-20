# 真机验证进度索引

**当前版本**　KibiKV 更名后的 Valkey 9.2.2 尚未登记 Linux 真机验收或完整性能基线。旧版有局部性能实测，见[真机环境记录](#真机环境记录)。各轮结论仅适用于当时的 commit、补丁和拓扑。名称变化见[升级说明](../kibikv_rename_migration_zh.md)。

[Linux 真机功能验证 SOP](linux_validation_sop_zh.md) · [脚本索引](../../scripts/validation/README.md) · [任务与断言](script_coverage_zh.md) · [逐轮回归记录](functional_regression_zh.md#6-验证记录长期追加)

## 全局未覆盖项（2026-12-15）

下表汇总当前版本待复验的能力和仍缺的专项场景。脚本已覆盖的路径仍需在目标 Linux 环境执行。

| 类别 | 未覆盖项 | 现状 / 影响 | 记录位置 |
| --- | --- | --- | --- |
| 构建和部署 | 更名、Valkey 9.2.2、自有 `internal/jemalloc` 绑定、Linux 原生配置探测、无 CGO 产物、许可检查和 ECharts | 旧版构建、FE 和依赖审计结论不覆盖新产物 | [构建指南](../build_and_release_zh.md) |
| Proxy 数据面 | Legacy 与 Reactor、原始帧、流水线、迁槽、断连失效、临时和自动热键缓存、读路由与副本降权、镜像背压 | 需联合验证会话顺序、跨节点失效、灰度和回滚 | [能力边界](../capability_boundaries_zh.md) |
| 协议 | RESP3、事务、发布订阅、阻塞与独享连接、全局查询、客户端发现、脚本与函数、同标签写入与跨槽运算 | 脚本已增加客户端发现、同标签写、全局查询、有状态会话、角色频道授权和函数发布回滚。Linux 双引擎、脚本和函数仍需专项复验 | [有状态命令](../proxy_stateful_zh.md)、[协议扩展](../proxy_protocol_extensions_zh.md) |
| 安全 | 入口 TLS、Proxy 管理端双向 TLS、控制台分权与签名、审计、AUTH 饱和和解锁、IP 访问与连接保护、命令管控和多维限流 | 已补多入口双向 TLS、控制台签名与审计、IP 和限流策略。待 Linux 复验，尚缺精确解锁和危险命令规则发布 | [控制台角色](../console_roles_zh.md)、[流量治理](../proxy_qps_rate_limit_zh.md) |
| 观测 | 历史监控、采样与追踪、慢请求、热键与槽流量、会话诊断、告警及通知 | 已补历史对比、慢日志、会话终止及回环通知。待 Linux 复验，尚缺采样缺口、容量限制及重启恢复 | [在线诊断](../online_diagnostics_zh.md)、[告警](../alerts_zh.md) |
| 运维 | 参数组、任务与滚动升级、容量分析、智能均衡和迁移调速、HA 与拓扑恢复 | 已补参数回滚、任务异常、同源码滚动升级、加权均衡和调速。待 Linux 复验，尚缺外部摘流与跨版本回退 | [任务中心](../tasks_zh.md)、[智能均衡](../smart_balance_zh.md) |
| 接管 | 旧任期操作记录、维护互斥与归档 | `ops-recovery` 已在本机核对 PITR 拒绝关机后的接管。待 Linux 复验及跨机隔离场景 | [接管机制](../runtime_and_recovery_zh.md) |
| 数据 | RDB 多组与历史对比、定时备份、S3 上传与复核、迁移预检与校验、断流重连 | 已补两期 RDB、协调快照、隔离恢复、回环 S3 校验和断流部分续传。待 Linux 复验，尚缺定时触发、云厂商与分片上传 | [备份](../backup_zh.md)、[迁移](../data_migration_zh.md) |
| 性能 | Valkey 9.2.2 吞吐与 P50/P99 基线、阈值判定 | 已指定随机键空间，需在同一拓扑和负载下复测 | [压测指南](../../site/content/docs/operations/benchmark.md) · [历史局部结果](performance_10x_zh.md#13-执行记录) |
| 性能 | Mirror 主路径 P50/P99 延迟对比 | 一期功能已验证，延迟影响未测 | [proxy_mirror_zh.md](proxy_mirror_zh.md) §3 |
| 稳定性 | A6 30 分钟长稳压测（`active_io_threads_num > 1`） | 只验证了 `io-threads 4` 下的功能并发共存 | [valkey9_codis_server_zh.md](valkey9_codis_server_zh.md) §5 |
| 平台 | `linux/arm64` 发布构建 / 交叉工具链 | 只在 `linux/amd64` 验证 | [ENV-03 构建记录](valkey9_codis_server_zh.md) |
| 部署 | `ansible/` 角色与 `deploy/` 模板的 Linux 实装、pidfile 命名 | ENV-03 用 `setup_cluster.py` 拉集群，未走部署包装 | [scripts/validation/README.md](../../scripts/validation/README.md)「限制」 |
| 网络 | 多机跨网段布局与跨机迁移 | 本套件只在单机创建业务组件，历史多机记录不能证明当前跨机迁移 | [functional_regression_zh.md](functional_regression_zh.md) §6.7 |
| 安全 | TLS：`BUILD_TLS`、proxy TLS、etcd HTTPS/mTLS 的 Linux 行为 | ENV-02 用 HTTP + RBAC；mTLS 只在本地单成员验证 | [etcd_3_7_release_notes_zh.md](../etcd_3_7_release_notes_zh.md) §6 |
| 集成 | RedisShake sentinel/cluster 读取器、`PreferReplica`、diskless EOF 帧 | A8 允许的「部分通过」项 | [capability_boundaries_zh.md](../capability_boundaries_zh.md)「已知缺口」 |
| 集成 | 14 条 Valkey 命令在 `ForwardSync` / `ForwardSemiAsync` 路径的扩展 A7 | [TestKeyRoutesMigration](../../pkg/proxy/key_routes_test.go) 已覆盖两种迁移路径，仍需 Linux 复验 | [valkey9_implementation_record_zh.md](../valkey9_implementation_record_zh.md) 验收表 A7 |
| 功能 | PITR `pitr-cancel-in-truncate`（S17）与 `stepResync` 复制结果核对 | S17 固定跳过。已新增主从探针、上游和锁定范围核对，待 Linux 复验 | [pitr_flashback_zh.md](../pitr_flashback_zh.md) |
| 功能 | QPS 被拒请求的后端 `commandstats` delta | 已由 `qps-backend-writes` 对照主库 INCR 增量，待 Linux 复验 | [proxy_qps_rate_limit_zh.md](../proxy_qps_rate_limit_zh.md) |
| 功能 | Mirror Proxy→Proxy 目标、跨机抖动、二期动态开关 | 一期只验证同机 standalone 目标 | [proxy_mirror_zh.md](proxy_mirror_zh.md) §3 |
| 功能 | HA 多副本选择策略、dashboard 的 server/proxy 修复路径 | 不在 `ha/run_ha.py` 范围 | [architecture_zh.md](../architecture_zh.md)「真机验证脚本」 |
| 功能 | Valkey sentinel 模式（`config/sentinel.conf`） | `ops-failover` 已用三个同机 Sentinel 验证协调选举，`tls-backend` 验证加密发现。使用临时配置，待 Linux 复验 | [计划切换](../planned_failover_zh.md) |
| 功能 | 同标签 MSETEX、排序及地理目标、批量恢复 | 本地双分片用例已覆盖，待 Linux 复验 | [目标键回归](../../pkg/topom/proxy_destination_test.go) |
| 测试债务 | `TestACLDBUnboundUserSelectTakesEffect` Linux flaky（7/10） | ENV-03 唯一 failed，已确认非本次回归 | [functional_regression_zh.md](functional_regression_zh.md) §6.7 |

**不属于验证缺口的不支持项**：Codis 模式 forkless BGSAVE 在配置层拒绝。Path Hash 的字段级 RDB 分析推迟到 P4（格式消费与 key 计数已覆盖）。

## 本地预检

以下结果只用于定位实现与回归用例，不计入 Linux 验收。

- [Mac 单次功能性能对照](mac_functional_10x_zh.md)记录不含固定标签扫描的 17 项本地功能、普通连接配对、分项回退和未验证项。
- [Valkey 9.2.2 管控与 Proxy 本机验收](valkey9_adaptation_local_zh.md)记录 `0612fe3c` 的实现、命令契约和待验场景。
- 2026-12-15 的[首轮复核](functional_regression_zh.md#68-local-2026-12-15)和[运维专项回归](functional_regression_zh.md#69-local-2026-12-15)对应当时的脚本集合。新增接管场景见[接管与权限复测](functional_regression_zh.md#610-local-2026-12-15)。

## 真机环境记录

按执行时间登记。环境状态为当轮结束时的记录，复用前须重新确认。ENV-04 为已占用的候选编号。

| 编号与日期 | 环境、版本与资源状态 | 结论及例外 | 证据 |
| --- | --- | --- | --- |
| ENV-01 · 2026-11-21 | 华为云 cn-east-3，Ubuntu 22.04 双机，`c99592b1`，filesystem、Redis 8.6.3，已销毁 | 引擎、迁槽、RDB、ACL、QPS 与 FE 的历史功能通过。PITR 部分通过，HA、性能未跑 | [双机报告](functional_regression_zh.md#62-env-012026-11-21linux-双机filesystem-coordinator) |
| ENV-02 · 2026-11-28 | 华为云 cn-east-3a，Ubuntu 22.04.5 三机，`3a5890d4`（该 SHA 已随历史改写，当前对应 `f9d7524e`）加工作树，etcd 3.7.4、Redis 8.6.3。当轮保留主机和 etcd，业务组件已停 | 三成员故障场景通过，使用 HTTP 和 RBAC。单机套件另有同日阶段一、二记录 | [协调器 A6](etcd_3_7_coordinator_a6_zh.md) · [同日回归与性能记录](functional_regression_zh.md#65-linux-2026-11-28-host1阶段一linux-单机套件浏览器待本地直连) |
| ENV-03 · 2026-12-04 | 华为云 cn-east-3a，Ubuntu 22.04.5，三台中一台执行单机套件，`c667a504` 加修复与脚本工作树，Valkey 9.2.1，已销毁 | 引擎 A0–A8 功能与集成、镜像、迁移及远端 FE 已登记。A6 长稳、性能和 arm64 未验。保留一项 Linux 偶发失败、PITR S17 与浏览器跳过项 | [引擎逐项结果](valkey9_codis_server_zh.md#3-a0a8-逐项结果) · [镜像](proxy_mirror_zh.md) · [全量记录](functional_regression_zh.md#67-linux-2026-12-04-env-03valkey-921--proxy-命令镜像一期全量回归4-轮收敛) |
| ENV-04 候选 · 2026-12-06 | 华为云两台 `ac9.8xlarge.2`，Valkey 9.2.1，实际对照 `21f0b174` 与 `4d9c56eb`，已释放 | 首次基线无效，重跑取得部分有效 A/B 数据。微基准仍有未达项，V4/V5 中止、V6–V8 未执行。不能外推当前版本 | [性能执行记录](performance_10x_zh.md#13-执行记录) |

[旧部署契约](deployment_contract_zh.md)和 [ENV-03 当轮清单](realmachine_checklist_zh.md)保留历史布局。压测工具的原始需求见[采集与样本判定要求](perf_harness_requirements_zh.md)。

## 状态定义

| 状态 | 含义 |
| --- | --- |
| 未验证 | 明确没有在真机上跑过，或只有本地回归 |
| 部分通过 | 真机上跑过主要路径，但有未闭环项、跳过项或未覆盖的场景 |
| 已通过 | 真机上验证通过，遗留项已闭环或有明确记录的接受理由 |
| 待确认 | 本索引没有记录，需负责人确认后填写 |

## 维护流程

按 [SOP 的判定口径](linux_validation_sop_zh.md#判定口径)与[归档要求](linux_validation_sop_zh.md#归档与维护)追加脱敏报告，在本页更新版本、拓扑、状态、遗留项和报告链接。部署、执行、回收与报告模板只在 SOP 维护。
