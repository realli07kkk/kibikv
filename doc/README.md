# KibiKV 文档索引

KibiKV 是基于 Valkey 的分布式内存数据平台。项目介绍见[中文首页](../README_zh.md)和 [English README](../README.md)。

用法：按任务在下面找主题，打开对应文档，再沿文档内的链接到达相关文档或代码锚点。不要在仓库里模糊搜索关键字来定位文档。新增或移动文档时，同步更新本索引或对应子索引。

## 入门与使用

- [kibikv_rename_migration_zh.md](kibikv_rename_migration_zh.md) Codis 与 KibiKV 的关系、组件和变量对照、兼容契约、同代升级检查和回滚流程。
- [tutorial_zh.md](tutorial_zh.md) / [tutorial_en.md](tutorial_en.md)：主线构建、etcd 3.7 前置准备与连接文件、本地启动命令、两 group 建群、拓扑锁与人工恢复、Proxy 在线注册与 CLUSTER NODES、HA；中文教程附 Codis 2.x 元数据迁移历史说明（仅旧线）
- [FAQ_zh.md](FAQ_zh.md) / [FAQ_en.md](FAQ_en.md)：常见问题
- [unsupported_cmds.md](unsupported_cmds.md)：Proxy 不支持与半支持的命令清单

## 架构与能力边界

- [architecture_zh.md](architecture_zh.md)：系统架构总览（组件交互、数据与状态、代码地图、已知约束）
- [capability_boundaries_zh.md](capability_boundaries_zh.md)：各能力域的明确边界（支持什么、不做什么）
- [etcd_3_7_coordinator_contract_zh.md](etcd_3_7_coordinator_contract_zh.md)：新建集群采用 etcd 3.7 单后端的实施交接契约，含实施前 Go/gRPC 依赖调研、配置、锁恢复、Proxy 在线发现和验收用例
- [etcd_3_7_implementation_record_zh.md](etcd_3_7_implementation_record_zh.md)：etcd 3.7 coordinator 实施交付记录（P0 依赖/构建/运行行为调研结论、决策 D1–D10、契约修订建议、实施进度与 A0–A7 验收状态）
- [etcd_3_7_release_notes_zh.md](etcd_3_7_release_notes_zh.md)：etcd 3.7 新线首个版本的发布说明（版本分界与旧线 SHA、新线能力、不兼容变更、升级须知、未适配项与验证状态）

## KibiKV Server（内嵌引擎）

- [valkey_kibikv_server_zh.md](valkey_kibikv_server_zh.md)：**当前引擎的行为与运维文档**：内嵌 Valkey 9.2.2（`extern/valkey-9.2.1/`）的配置面、1024 slot 模型、tag 索引、25 条 `SLOTS*` 命令、同步/异步迁移、ACL、RDB HTTP 导出、线程约束、与 Redis 8 的差异清单与运维提示
- [valkey9_codis_server_contract_zh.md](valkey9_codis_server_contract_zh.md)：Valkey 9.2.1 引擎替换实施契约（基线与范围、决策 D1–D15、补丁移植矩阵、proxy 新命令接入、实施顺序、验收表 A0–A9、未兼容清单）
- [valkey9_implementation_record_zh.md](valkey9_implementation_record_zh.md)：Valkey 9.2 引擎替换实施记录（进度总览与闭环状态、各阶段提交、验证命令与结果、偏差、验收表状态；Linux 真机功能与集成 A0–A8 已于 ENV-03 登记）
- [valkey9_release_notes_zh.md](valkey9_release_notes_zh.md) 说明内嵌 Redis 8 停用后的构建、部署、数据边界与验证入口。
- [redis8_codis_server_zh.md](redis8_codis_server_zh.md) 记录已停用的 Redis 8 内嵌引擎及 Codis 扩展，仅供历史查阅。
- [rdb_analysis_zh.md](rdb_analysis_zh.md)：Dashboard RDB 分析（本地/远程拉取、跨组报告与历史对比、RDB 解析器 fork）

## 历史背景

- 旧 Codis 控制台的[添加 Group](pictures/history/addgroup.jpg)和[槽均衡](pictures/history/rebalance_slots.jpg)截图仅作历史归档。当前界面见[控制台实拍](../cmd/fe/assets/README.md#控制台截图)。

- [redis_change_zh.md](redis_change_zh.md)：项目早期曾基于 Redis 3.2 内核，当前版本已移除 Redis 3 支持

## Proxy 能力

- [proxy_stateful_zh.md](proxy_stateful_zh.md) Proxy 独享后端连接、身份与 DB 绑定、配额限制、回收、阻塞命令、发布订阅、同标签事务、RESP3 协商及占用诊断。
- [read_routing_zh.md](read_routing_zh.md) 按账号、命令与键分配主副本读流量，说明样本时效、严格副本与写后读主窗口。
- [proxy_protocol_extensions_zh.md](proxy_protocol_extensions_zh.md)：协议扩展（CLIENT 与本地回复背压、SLOTSMAPPING、全局 SCAN / DBSIZE / INFO、内存和对象查询、Cluster 客户端发现、SCRIPT、Functions、Stream、Hash 字段 TTL、同标签多键校验、跨槽运算限制、离线命令预检）
- [proxy_hot_key_cache_zh.md](proxy_hot_key_cache_zh.md) 热键缓存、按 DB 灰度的临时规则、自动热点准入和退出、驻留字节预算、条目清理与命中统计。
- [proxy_qps_rate_limit_zh.md](proxy_qps_rate_limit_zh.md)：QPS 限流
- [proxy_session_auth_bruteforce_zh.md](proxy_session_auth_bruteforce_zh.md)：AUTH 防暴力破解
- [proxy_mirror_design_zh.md](proxy_mirror_design_zh.md)：命令镜像（Mirror）技术设计方案（历史设计稿，含 Envoy 对照、触发时机与 ACL 边界、有界队列与防死锁传输层、分期与验证方案）
- [proxy_mirror_zh.md](proxy_mirror_zh.md)：命令镜像（Mirror）使用手册（一期已实现：配置项、触发时机与过滤口径、统计字段与排障、使用禁忌与上线步骤；Linux 真机功能与 ACL 联动已于 ENV-03 通过）

## 管理与运维

- [backup_zh.md](backup_zh.md) 已有 RDB 的集群备份集、定时归档、S3 兼容上传与读回校验、下载和恢复检查。
- [smart_balance_zh.md](smart_balance_zh.md) 按访问、流量、权重、容量或综合成本规划，校验 RDB 依据和一次性提交，按延迟调速并对比执行效果。
- [capacity_zh.md](capacity_zh.md) Group 容量排行、连续窗口增长预测、缩容模拟与热点槽。
- [tasks_zh.md](tasks_zh.md) 运维队列、定时调度、结果通知、状态汇总与重启核对。
- [parameters_zh.md](parameters_zh.md) 参数目录、跨节点对比、动态参数组、模板、版本差异与回滚。
- [tls_zh.md](tls_zh.md) Proxy 客户端、Dashboard 和 FE 的 TLS、双向认证及证书轮换。
- [console_roles_zh.md](console_roles_zh.md) 控制台登录、产品角色、内部服务签名及账号审计。
- [audit_zh.md](audit_zh.md) 管理变更和业务请求审计、临时过滤、文件轮转、缺口与检索导出。
- [alerts_zh.md](alerts_zh.md) 告警规则、抑制与恢复、通知渠道配置、本地存储和处理历史。
- [history_monitoring_zh.md](history_monitoring_zh.md) 历史趋势、资源对比、诊断快照、事件、CSV 导出和 Prometheus 抓取。

- [online_diagnostics_zh.md](online_diagnostics_zh.md) 实例健康报告、在线延迟分布、慢请求、槽热力图、热键、业务流量、客户端会话及节点采样边界。

- [kibikv_acl_zh.md](kibikv_acl_zh.md) KibiKV 统一 ACL 管理、revision 同步、DB 绑定与运维恢复。
- [pitr_flashback_zh.md](pitr_flashback_zh.md)：PITR 数据闪回（AOF 时间点恢复、9 步状态机、切换手顺与运维须知）
- [data_migration_zh.md](data_migration_zh.md)：数据集成控制台 / 数据迁移（内嵌 RedisShake 内核、三种源/目标、只读预检、逐键校验、任务状态与安全边界）

## 构建与验证

- [build_and_release_zh.md](build_and_release_zh.md) 根模块及独立压测模块、八个组件、Proxy 的 jemalloc 绑定、Valkey 工具、许可打包与多平台构建。
- [go_modernization_zh.md](go_modernization_zh.md)：历史文档。Go 现代化改造计划、行为兼容边界与逐项回归矩阵（含 etcd 移除前的历史约束）；etcd 3.7 新线以 [发布说明](etcd_3_7_release_notes_zh.md) 与新线文档为准
- [redis8_validation_zh.md](redis8_validation_zh.md) 保留已停用的 Redis 8 验证流程与切换记录。现行流程见[验证脚本索引](../scripts/validation/README.md)。
- [zookeeper_sdk_migration_zh.md](zookeeper_sdk_migration_zh.md)：历史文档（仅旧线 ≤ `c635ade0424a1448fb251f32b88d64ca7cf9a555` 适用）。ZooKeeper Go SDK 迁移说明

## 真机验证

- [validation/deployment_contract_zh.md](validation/deployment_contract_zh.md)：Linux 真机验证部署契约（开机前选型、单机与三机角色和端口、建群顺序、验收与回收），后续部署按此执行。
- [validation/README.md](validation/README.md)：真机验证进度索引（各能力在 Linux 真机上的验证状态、环境记录与遗留项；每个能力的详细验证记录在 `validation/` 下单独开文档）。真机验证脚本索引见 [scripts/validation/README.md](../scripts/validation/README.md)。
- [validation/functional_regression_zh.md](validation/functional_regression_zh.md)：真机整体功能回归手册：模块↔脚本总表、一键套件、验证记录（长期维护）。
- [validation/realmachine_checklist_zh.md](validation/realmachine_checklist_zh.md)：2026-12-04 轮次真机脚本验证清单与执行顺序（已于 ENV-03 执行完毕，结果见 6.7 节；不含性能测试），保留为可重复执行的参考。
- [validation/performance_10x_zh.md](validation/performance_10x_zh.md)：10x 性能优化（M1–M4，基线 `21f0b174` → 待测 `284f016e`）的 Linux 真机验证方案与**第 1 轮执行记录**（P0–P8 阶段、V0-Pre–V8 判据、A/B 对照设计、第 1 轮「只记录不修改」纪律、行为变化观察清单、门禁）。**第 1 轮已部分执行**（2026-12-06，ENV-04 候选）：P0/P1/P2 通过、P3 产出可信结论、P4 判据 4/5 MET、P6 V4/V5 中止、V6–V8 未开始；20 条问题记录见其 §13。
- [validation/perf_harness_requirements_zh.md](validation/perf_harness_requirements_zh.md)：自研性能压测工具的需求文档（「每个数字都必须能自证有效」的硬要求、负载真实性/样本有效性/状态确定性/压测端性能四类需求）；最终以 Go 实现交付为 `tools/kibikv-bench`。
- [validation/valkey9_codis_server_zh.md](validation/valkey9_codis_server_zh.md)：Valkey 9.2.1 Codis Server A0–A8 的 Linux 真机验证记录（ENV-03，含两处真机发现并修复的产品缺陷与遗留边界）。
- [validation/proxy_mirror_zh.md](validation/proxy_mirror_zh.md)：Proxy 命令镜像（Mirror）一期的 Linux 真机验证记录（ENV-03，含零丢失基线、故障隔离与 ACL 联动）。
- [validation/etcd_3_7_coordinator_a6_zh.md](validation/etcd_3_7_coordinator_a6_zh.md)：etcd 3.7 coordinator A6 三成员 Linux 真机故障注入验收记录（ENV-02）。

## 性能

- [performance_10x_optimization_design_zh.md](performance_10x_optimization_design_zh.md) 改名前的性能优化设计与验证矩阵，文中二进制、基线与方案保留历史名称。
- [benchmark.md](benchmark.md)：2015–2016 年的历史基准测试（图表源文件在 [bench1/](bench1/)、[bench2/](bench2/)）。Linux 性能数字只有 Redis 8.6.3 切换期记录（见[回归手册](validation/functional_regression_zh.md) §6.5/§6.6）；Valkey 9.2.1 性能基线尚未执行，状态见[真机验证索引](validation/README.md)

## 项目来源与许可

- [AUTHORS.md](../AUTHORS.md) 原项目、历史贡献者与独立维护记录。
- [THIRD_PARTY_NOTICES.md](../THIRD_PARTY_NOTICES.md) 项目与第三方组件的许可声明、来源和发行包随附文件。

## 仓库内的其他 README

不在 `doc/` 下但承载专项知识的文档：

- [../assets/brand/README.md](../assets/brand/README.md) KibiKV 图标和字标的适用场景、SVG 源文件与导出命令。
- [../extern/README.md](../extern/README.md) 说明内嵌引擎目录和构建入口。
- [../pkg/shake/README.md](../pkg/shake/README.md)：内嵌 RedisShake 内核的来源版本、与上游的差异、为什么每个迁移任务一个进程、升级上游的流程
- [../third_party/jemalloc-5.2.1/INSTALL.md](../third_party/jemalloc-5.2.1/INSTALL.md) Proxy 使用的上游 C 分配器编译选项。项目入口见[构建指南](build_and_release_zh.md)。
- [../third_party/rdb/README.md](../third_party/rdb/README.md) 说明 RDB 解析器对 Valkey v81 与 Redis v13 文件的支持。
- [../cmd/fe/assets/README.md](../cmd/fe/assets/README.md) KibiKV Console 前端结构、部署、内置 Mock、监控、图表依赖和截图生成。
- [../scripts/validation/README.md](../scripts/validation/README.md)：真机验证脚本总索引（环境搭建 / 采集 / 清理、各能力场景脚本、Playwright 浏览器用例、证据约定）
- [../tools/kibikv-bench/README.md](../tools/kibikv-bench/README.md)：独立 Go 性能压测组件（`kibikv-bench`）：零依赖跨平台编译、1024-slot 覆盖自证、噪声与持久化干扰检测、11 个测量项与 ABAB 交替对比
