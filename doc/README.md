# KibiKV 文档索引

KibiKV 是基于 Valkey 的分布式内存数据平台。项目介绍见[中文首页](../README_zh.md)和 [English README](../README.md)。

想使用 KibiKV，请从[用户指南](../site/README.md)进入[快速开始](../site/content/docs/quick-start/_index.md)、[应用接入](../site/content/docs/development/_index.md)或[数据迁移](../site/content/docs/migration/_index.md)。要修改实现，按本索引的主题打开工程文档，沿文档里的链接找到相关说明和代码锚点。不要在仓库里模糊搜索关键字来定位文档。

## 研发与交接

- **工程改进与验收**　从 [SPEC-0002](specs/0002-engineering-contracts.md) 查 11 项改动、反例、联合场景与[本机复测](specs/0002-engineering-contracts.md#本机复测)，从 [ADR-0004](adr/0004-engineering-boundaries.md) 查借鉴 Kubernetes 的取舍。实施依赖见[路线图](roadmap_zh.md#工程改进提案)。
- **接续工作**：[研发路线图](roadmap_zh.md)按依赖说明先做什么；[事项索引](issues/README.md)列出在办与归档。共享 Core 从 [KIBI-0001](issues/0001-core-ha.md) 查五阶段提交、三个复现的本机签收、接管增量与未签收范围。
- **准备变更**：按[规格驱动流程](workflow_zh.md)选择[模板](templates/README.md)。[规格索引](specs/README.md)说明承诺和验收条件，[架构决策索引](adr/README.md)解释取舍。Core 的[原始设计、评审与验收资料](specs/core-ha/README.md)留在工程库内。
- **检查与阅读**：在仓库根目录运行 `python3 doc/check.py` 核对链接、状态与归档，`python3 doc/portal/portal.py check` 核对[内部阅读站](portal/README.md)。本机预览用 `python3 doc/portal/portal.py serve --port 1414`。阅读站从工程稿生成，不是第三套文档源。

## 两套文档的维护机制

修改界面、命令帮助、诊断、告警、看板、配置注释和文档前，先查阅[术语规范](terminology_zh.md)。新增概念时先在规范中明确含义和推荐名称，再同步各处用词。

| 内容 | 在哪里维护 | 另一边如何使用 |
| --- | --- | --- |
| 架构、设计取舍、代码锚点、实施记录、历史兼容、真机计划与证据 | 仅在 `doc/`，面向维护者和开发 Agent | 对外只说明当前可用行为、适用版本和限制。验收状态以[真机索引](validation/README.md)为准 |
| 入门、按任务操作、控制台教程、故障处理 | 新内容写入 `site/content/docs/`，供应用开发者、DBA、运维人员和外部 Agent 使用 | 工程页链接对应指南。保留已有中英文教程、手册与历史章节，维护其中仍适用的工程说明，不再平行新增同一套操作步骤 |
| 配置默认值、命令边界、接口清单、指标字典 | 先核实当前版本代码、配置和测试。默认值来自组件配置源，公共参考表在下方列出的单一文件维护 | 工程页使用相对链接。站点按文件挂载，按字段取值或用 OINK `include` 嵌入，不复制整表 |

### 变更时怎么做

1. **判断读者是否受影响。** 改命令、开关、默认值、返回错误、权限、控制台入口、部署或升级步骤时，在同一变更里检查两边。纯内部重构只更新受影响的工程说明。只改用户措辞时检查事实，不要求工程页跟着改写。
2. **检查指标影响。** 新增功能、调整行为或修复缺陷时，即使没改埋点，也要按[指标检查清单](opentelemetry_zh.md#变更时的指标检查)核对[指标字典](shared/otel_metrics_zh.md)是否仍符合实际统计口径，评估新路径和失败场景是否需要新增指标。在同一变更中补齐受影响的埋点、测试、字典、看板和用户说明。
3. **先改事实来源。** 配置改组件的 `DefaultConfig`，按[构建说明](build_and_release_zh.md)刷新示例并检查差异。站点只取 [defaults.html](../site/layouts/_shortcodes/defaults.html) 列出的布尔、数值和通过格式检查的非敏感字段。共同限制、接口和默认值只维护一次，用户示例明确标注自选值。发现历史文档与当前实现冲突时保留历史版本标识，修正现行说明。
4. **按用途补齐上下文。** 工程页说明实现、约束和回归依据，用户页说明前置条件、操作、成功条件、失败处置和兼容影响。例如改镜像触发条件时核对[工程手册](proxy_mirror_zh.md)、[能力边界](capability_boundaries_zh.md)与[影子流量指南](../site/content/docs/operations/mirror.md)。设计稿和真机记录仍保留原时间与版本。
5. **维护入口。** 工程文档和共享片段新增、移动或删除时同步更新本索引或子索引。用户页在所属栏目的 `_index.md` 下按 `weight` 排序，维护标题、摘要、前后链接。增删、移动页面或栏目时同步[站点目录](../site/README.md)。涉及首页入口时核对 `site/data/home.yaml` 和首页 Markdown。变更控制台、管理命令、治理策略或运维开关时，按[运维覆盖清单](operations_coverage_zh.md)检查[运维首页](../site/content/docs/operations/_index.md)与[控制台导航](../site/content/docs/console/_index.md)。
6. **验证并交代结果。** 复测受影响的示例。站点或共享输入有变更时，执行 `python3 site/check.py`，预览并用中文搜索相关词。核对网页、搜索、单页 Markdown、`llms.txt`、`navigation.json`、`docs/llms-full.txt`。交付说明两边改了什么，只有一边需要改时写明原因，列出未验证的行为。系统性的漂移核对按[文档 Review 记录](documentation_review_zh.md#核对方法)执行，历次结果与待修复项也在该页登记。

### 共享来源与发布范围

- [shared/proxy_commands_zh.md](shared/proxy_commands_zh.md) 维护[能力边界](capability_boundaries_zh.md#协议兼容)与[用户命令参考](../site/content/docs/reference/commands.md)共用的协议限制表。详细拒绝项与例外仍查 [unsupported_cmds.md](unsupported_cmds.md)。
- [shared/migration_api_zh.md](shared/migration_api_zh.md) 维护[工程迁移说明](data_migration_zh.md#http-api)与[用户 API 参考](../site/content/docs/migration/api.md)共用的 HTTP 接口表。
- [shared/otel_metrics_zh.md](shared/otel_metrics_zh.md) 按指标名查含义、类型、单位和标签，供[用户参考](../site/content/docs/monitoring/metrics.md)和 [Grafana 看板生成器](../deploy/observability/dashboards.py)共用。
- [站点构建与检查](../site/README.md) 说明 Hugo Module、挂载清单、链接与图片路径、预览及发布前检查。仅 `site/content/` 是页面源。禁止把整个 `doc/`、配置目录、工程索引或验收资料挂载到公开内容和静态文件中。搜索排除选项无法控制 Agent 索引。

## 入门与使用

- [kibikv_rename_migration_zh.md](kibikv_rename_migration_zh.md) Codis 与 KibiKV 的关系、Core 和 Console 改名、命令与环境变量对照、兼容契约、同代升级检查和回滚流程。
- [中文教程](tutorial_zh.md) / [English tutorial](tutorial_en.md) 从构建、etcd 连接与双组建群到锁恢复、在线注册和 HA。中文附 Codis 2.x 历史升级说明。
- [FAQ_zh.md](FAQ_zh.md) / [FAQ_en.md](FAQ_en.md)：常见问题（英文为中文的子集，缺"直接迁移""与 Redis Cluster 区别""扩缩容""队列""MSET/事务/Lua""故障与扩缩容影响""Core Ops 为 0""崩溃后 CLUSTER NODES 消失时间""编译或版本异常""性能"等条目）
- [unsupported_cmds.md](unsupported_cmds.md)：Proxy 不支持与半支持的命令清单

## 架构与能力边界

- [runtime_and_recovery_zh.md](runtime_and_recovery_zh.md) 主库顺序与选举、slot 依赖、资源预算、路由确认结果和任务接管核对。
- [architecture_zh.md](architecture_zh.md)：系统架构总览（组件交互、数据与状态、代码地图、已知约束）
- [capability_boundaries_zh.md](capability_boundaries_zh.md)：各能力域的明确边界（支持什么、不做什么）
- [etcd_3_7_release_notes_zh.md](etcd_3_7_release_notes_zh.md) 协调器切换的版本分界、兼容性和旧线入口。实施材料见[历史背景](#历史背景)。

## KibiKV Server（内嵌引擎）

- [KibiKV Server](valkey_kibikv_server_zh.md) 说明内嵌 Valkey 9.2.2（`extern/valkey-9.2.1/`）的配置、slot 与标签、迁移命令、ACL、RDB 导出、线程约束和[内核升级核对](valkey_kibikv_server_zh.md#内核升级核对)。
- [valkey9_release_notes_zh.md](valkey9_release_notes_zh.md) 说明内嵌 Redis 8 停用后的构建、部署、数据边界与验证入口。
- [rdb_analysis_zh.md](rdb_analysis_zh.md)：Core RDB 分析（本地/远程拉取、跨组报告与历史对比、RDB 解析器 fork）

## Proxy 能力

- [proxy_stateful_zh.md](proxy_stateful_zh.md) Proxy 独享后端连接、身份与 DB 绑定、配额限制、回收、阻塞命令、发布订阅、同标签事务、RESP3 协商及占用诊断。
- [read_routing_zh.md](read_routing_zh.md) 按账号、命令与键分配主库和副本的读流量，说明样本时效、严格副本与写后读主窗口。
- [协议扩展](proxy_protocol_extensions_zh.md) 涵盖客户端会话、发现、全局查询、脚本与函数、同标签写入、跨 slot 运算和命令预检。
- [proxy_hot_key_cache_zh.md](proxy_hot_key_cache_zh.md) 热键缓存、按 DB 灰度的临时规则、自动热点准入和退出、驻留字节预算、条目清理与命中统计。
- [proxy_qps_rate_limit_zh.md](proxy_qps_rate_limit_zh.md) 单 Proxy QPS、多维请求和带宽限流、IP 连接保护、地址组与准入、高危命令及策略版本管理。
- [proxy_session_auth_bruteforce_zh.md](proxy_session_auth_bruteforce_zh.md)：AUTH 防暴力破解
- [proxy_mirror_zh.md](proxy_mirror_zh.md) 命令镜像的触发时机、ACL 约束、队列、故障隔离和排障。

## 管理与运维

- [managed_core_zh.md](managed_core_zh.md) 共享 Core 的持久管理、分集群租约选主、接管限制、原生多地址、内置巡检、[多入口在线 slot 迁移](managed_core_zh.md#多入口在线-slot-迁移)、共享任务、在线添加集群、Console 高可用视图、RDB 归档、历史操作核对、隔离演练和回退。

- [console_operations_zh.md](console_operations_zh.md) 控制台演练数据、当前页面帮助和统一变更记录的采集、脱敏与验收边界。
- [cluster_plans_zh.md](cluster_plans_zh.md) 场景清单、离线拓扑检查与单次只读核对的依据、失败条件和人工边界。

- [operations_coverage_zh.md](operations_coverage_zh.md) 按控制台、管理命令和配置任务查工程依据与用户指南。
- [backup_zh.md](backup_zh.md) RDB 主动快照与归档、AOF 重写、定时窗口、S3 兼容上传与读回校验、下载、恢复检查与独立空集群恢复。
- [planned_failover_zh.md](planned_failover_zh.md) 主库计划切换、Sentinel 协调选举、slot 锁和重启后的结果复核。
- [smart_balance_zh.md](smart_balance_zh.md) 按访问、流量、权重、容量或综合成本规划，校验 RDB 依据和一次性提交，按延迟调速并对比执行效果。
- [capacity_zh.md](capacity_zh.md) Group 容量排行、连续窗口增长预测、缩容模拟与热点 slot。
- [tasks_zh.md](tasks_zh.md) 运维队列、定时调度、结果通知、状态汇总与重启核对。
- [parameters_zh.md](parameters_zh.md) 参数目录、跨节点对比、动态参数组、模板、Valkey 函数库发布与补齐、版本差异与回滚。
- [tls_zh.md](tls_zh.md) Proxy、Core、Console 入口、Valkey 后端、Sentinel、镜像 TLS、双向认证及证书轮换。
- [console_roles_zh.md](console_roles_zh.md) 控制台登录、集群角色、管理路由权限核对、内部服务签名及账号审计。
- [audit_zh.md](audit_zh.md) 管理变更和业务请求审计、临时过滤、文件轮转、缺口与检索导出。
- [alerts_zh.md](alerts_zh.md) 告警规则、抑制与恢复、通知渠道配置、本地存储和处理历史。
- [history_monitoring_zh.md](history_monitoring_zh.md) 历史趋势、资源对比、诊断快照、事件、CSV 导出和 Prometheus 抓取。
- [opentelemetry_zh.md](opentelemetry_zh.md) 六个 Go 组件的原生 OTLP 信号、指标字典、Grafana 模板维护、采样和数据边界、故障行为与本机联调。
- [online_diagnostics_zh.md](online_diagnostics_zh.md) 实例健康报告、在线延迟分布、慢请求、slot 热力图、热键、业务流量、客户端会话及节点采样边界。
- [kibikv_acl_zh.md](kibikv_acl_zh.md) KibiKV 统一 ACL 管理、revision 同步、DB 绑定与运维恢复。
- [pitr_flashback_zh.md](pitr_flashback_zh.md)：PITR 数据闪回（AOF 时间点恢复、9 步状态机、切换步骤与运维须知）
- [data_migration_zh.md](data_migration_zh.md)：数据集成控制台 / 数据迁移（内嵌 RedisShake 内核、三种源/目标、只读预检、逐键校验、任务状态与安全边界）

## 构建与验证

- [build_and_release_zh.md](build_and_release_zh.md) 根模块及独立压测模块、八个组件、Proxy 的 jemalloc 绑定、Valkey 工具、许可打包、多平台构建和[部署前离线检查](build_and_release_zh.md#部署前离线检查)。
- [Mac 原生观测环境](../deploy/observability/README.md) 下载、启动和停止本地 Collector、Victoria 三个后端与 Grafana，验证 OTLP 读写并区分在线存储与 S3 归档。
- [Linux 真机功能验证 SOP](validation/linux_validation_sop_zh.md) 单机与三机部署、就绪条件、[SPEC-0002 工程改进专项](validation/linux_validation_sop_zh.md#spec-0002-工程改进专项)、故障恢复、回收和[报告模板](validation/linux_validation_sop_zh.md#标准报告模板)的唯一维护入口。
- [文档 Review 记录](documentation_review_zh.md) 按轮次登记文档漂移核对的 commit、范围、通过项、待修复项与未覆盖项，附可复用的[核对方法](documentation_review_zh.md#核对方法)。

## 真机验证

- [验证索引](validation/README.md) 查看当前版本待验项、历史环境及专项报告。浏览器验证[优先使用 Ego Lite，Playwright 备用](validation/linux_validation_sop_zh.md#本地-runner-执行)。旧环境记录只适用于当轮版本。
- [ENV-05 Linux 功能回归专题](validation/env05_linux_regression_zh.md) 记录三机分区恢复、迁移、备份、运维与观测补验，列出单机功能、ego-browser 和后置 TLS 的实测范围及剩余边界。
- [功能回归记录](validation/functional_regression_zh.md#6-验证记录长期追加) 按轮次追加脱敏结果，区分本地预检和 Linux 实测。
- [运维验证脚本覆盖表](validation/script_coverage_zh.md) 按运维任务查找脚本断言、可选步骤与待验证分支。

## 性能

- [Mac 单次功能性能对照](validation/mac_functional_10x_zh.md) 以当前架构为基线，列出排除固定标签扫描后的 17 项功能、普通共享连接配对和两项回退的实测结果。
- [压测与容量基线](../site/content/docs/operations/benchmark.md) 隔离集群、编写清单、预检和结果判读。工具参数见 [kibikv-bench](../tools/kibikv-bench/README.md)。
- [验证索引](validation/README.md) 区分旧版局部实测、未完成的性能专项与当前版本待验基线。

## 历史背景

以下文档按当时版本保留，查现行行为优先阅读上方专题。

- 原项目的 Codis Server 曾在 Redis 3.2 上增加管理和迁移 1024 个 slot 的 SLOTS 系列命令。Redis 3.2 和[内嵌 Redis 8](redis8_codis_server_zh.md)均已退役。[Redis 3 旧入口](redis_change_zh.md)供旧链接跳转，[Redis 8 验证](redis8_validation_zh.md)记录当时的切换过程。
- 引擎切换的 [Valkey 实施契约](valkey9_codis_server_contract_zh.md)与[实施记录](valkey9_implementation_record_zh.md)保留补丁矩阵、设计决策和验收偏差。
- 协调器切换的 [etcd 实施契约](etcd_3_7_coordinator_contract_zh.md)与[实施记录](etcd_3_7_implementation_record_zh.md)保留依赖调研、锁和发现设计。旧线另见 [ZooKeeper SDK 迁移](zookeeper_sdk_migration_zh.md)。
- [Go 现代化计划](go_modernization_zh.md)、[镜像一期设计](proxy_mirror_design_zh.md)和[性能优化设计](performance_10x_optimization_design_zh.md)记录改名前的方案和回归矩阵。
- [2015–2016 基准测试](benchmark.md)的图表源文件在 [bench1/](bench1/) 和 [bench2/](bench2/)。
- 旧 Codis 控制台的[添加 Group](pictures/history/addgroup.jpg)和[slot 均衡](pictures/history/rebalance_slots.jpg)截图仅作归档。当前界面见[控制台实拍](../cmd/console/assets/README.md#控制台截图)。

## 项目来源与许可

- [AUTHORS.md](../AUTHORS.md) 原项目、历史贡献者与独立维护记录。
- [THIRD_PARTY_NOTICES.md](../THIRD_PARTY_NOTICES.md) 项目与第三方组件的许可声明、来源和发行包随附文件。

## 仓库内的其他 README

不在 `doc/` 下但承载专项知识的文档：

- [../assets/brand/README.md](../assets/brand/README.md) KibiKV 图标和字标的适用场景、透明 PNG 母版、矢量字标与导出命令。
- [../extern/README.md](../extern/README.md) 说明内嵌引擎目录和构建入口。
- [../pkg/shake/README.md](../pkg/shake/README.md)：内嵌 RedisShake 内核的来源版本、与上游的差异、为什么每个迁移任务一个进程、升级上游的流程
- [../third_party/jemalloc-5.2.1/INSTALL.md](../third_party/jemalloc-5.2.1/INSTALL.md) Proxy 使用的上游 C 分配器编译选项。项目入口见[构建指南](build_and_release_zh.md)。
- [../third_party/rdb/README.md](../third_party/rdb/README.md) 说明 RDB 解析器对 Valkey v81 与 Redis v13 文件的支持。
- [../cmd/console/assets/README.md](../cmd/console/assets/README.md) KibiKV Console 前端结构、部署、内置 Mock、监控、图表依赖和截图生成。
- [验证脚本开发索引](../scripts/validation/README.md)列出脚本接口、用例和证据字段，Linux 执行按[统一 SOP](validation/linux_validation_sop_zh.md)。
- [压测工具说明](../tools/kibikv-bench/README.md)介绍实时 slot 归属、多 Proxy 统计、独立认证、TLS 及交替对比。
