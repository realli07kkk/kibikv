# 真机验证脚本的运维覆盖复核

本表与[运维功能清单](../operations_coverage_zh.md)按任务逐行对应。运行 `python3 site/check.py` 可核对当前任务总数和差异。2026-12-15 的[首轮与运维专项回归](functional_regression_zh.md#69-local-2026-12-15)按当时的 57 项统计，新增的接管核对见[后续本地复测](functional_regression_zh.md#610-local-2026-12-15)。本轮结果见 [ENV-05 Linux 功能回归专题](env05_linux_regression_zh.md)，待验项见[验证索引](README.md)。

## 如何读表

- [一键套件](../../scripts/validation/suite/run_suite.py)默认执行 `operations`。浏览器优先使用本机 Ego Lite（`ego-browser`）并单列证据。`--with-browser` 仅用于备用 Playwright，`tls-` 用例和性能用例分别需要 `--with-tls` 和 `--with-benchmark`。用例选择见[独立运维验证](linux_validation_sop_zh.md#独立运维验证)。
- 每行只计一次。表中列出代表性的步骤、用例 ID 或浏览器文件名。一个任务可能包含多项操作，命中一项不等于覆盖整行。该统计只衡量哪些任务有直接断言，不能换算为代码覆盖率、通过率或 Linux 验收比例。
- 只计直接驱动实例或服务并校验结果的断言。排除纯 Mock、静态页面加载、构建检查、单独的 Go 测试和手工验收。仅用于准备数据的 SAVE、测试进程重启等动作也不单独计入。
- 证据定位可从[脚本与文档对照表](../../scripts/validation/README.md)查找脚本，在本轮 `<step>-<suite-run-id>.json` 查 `cases[].id`。Ego Lite 按用例核对本地证据。启用备用 Playwright 步骤时，明细在 `browser-<suite-run-id>.json` 的 `suites` 下。 ENV-05 使用本机 ego-browser，标准远端的 7 项跳过已用[独立服务器夹具复验](env05_linux_regression_zh.md#控制台七项补验)，另见[控制台记录](env05_linux_regression_zh.md#控制台与公网访问)。

## 权限、准入与流量

| 运维任务 | 联调证据 | 验证范围和缺口 |
| --- | --- | --- |
| 受管多入口在线 slot 迁移与结果核对 | [本机多进程联测](../managed_core_zh.md#多入口在线-slot-迁移) | `make test-managed-ha` 覆盖两个独立 Proxy、真实 Admin、同步与半异步、复制期多类业务和发布前证据丢失。Linux 多机断网、断电与部署权限尚未验收。 |
| 多集群集中管理、身份、资源、选主、节点维护、状态条件、能力准入、受限分组、停服证明、多地址、内置巡检和回退 | [共享 Core 本地验证](../managed_core_zh.md#阶段一验证范围)、[内置巡检与隔离](../managed_core_zh.md#本地验证与生产准入) | 本机 Go 集成测试覆盖独立 Topom、真实 etcd 互斥、凭据、两套 Proxy / Server 及[租约与多节点故障](../managed_core_zh.md#第二阶段验证范围)。`make test-managed-ha` 另验本机隔离、受控升主、迟到回执、候选暂停与恢复、无关空分组操作、停服跨选主版本核对和中断保护。状态条件、能力准入与旧响应兼容见[管理端与浏览器](../issues/0009-conditions.md#证据)和[运行前复核](../issues/0013-feature-gates.md#证据)。Linux 联调套件尚未覆盖。 |
| Console 登录、集群角色、服务签名 | `ops-console` | 验证 HTTPS 登录、reader 与 operator 的集群权限、修订冲突、会话失效、直接访问拒绝及签名 CLI。 |
| ACL 摘要、漂移修复和拒绝日志 | `acl-redis-restart-resync` | 模拟重启丢失 ACL 并重新同步。缺摘要巡检、定向修复和拒绝日志。 |
| 原生角色、成员绑定与频道权限 | `ops-acl-roles` | 四节点核对角色成员，跨 Proxy 订阅与发布，验证越权拒绝、悬空引用拒绝和解绑撤权。 |
| 访问控制、改密、固定 DB、ACL 后端重推 | `acl-db-binding`、`acl-password-rotation`、`acl-acl-sync` | 检查权限、固定 DB、改密与后端重推。 |
| Proxy 总 QPS 与节点执行结果 | `qps-stats-propagated`、`qps-backend-writes` | 核对逐节点执行结果、重启重放与被拒请求未写入后端。 |
| 按用户、来源、DB、命令、键、slot、组限制请求和带宽 | `ops-rate` | 逐一改变七个条件确认交集，验证输入带宽拒绝、QPS 突发和下行延迟上限。 |
| 观察、灰度、补发、回滚 | `ops-policy-rollout` | 按 token 观察、执行和对照未选节点，确认补发保留计数，回滚后写入成功。 |
| IP 地址组、名单试算、每 IP 并发与建连速率 | `ops-ip-access` | 试算内外网地址与不匹配的白名单，验证新旧连接差异、并发回收和速率恢复。 |
| 危险命令拦截、AUTH 失败锁定与精确解锁 | `proxy-auth-guard` | 覆盖失败锁定和到期解锁。缺精确解锁与危险命令规则发布。 |
| 读副本、写后读主与恢复主库读取的条件 | `ops-read-routing` | 启用 ReplicaGroup，核对副本命中、同连接写后读主、禁用后的回主和严格拒绝。 |
| 静态缓存、临时规则、清理与自动准入 | `proxy-hot-key-cache`、`cache-rules.spec.js` | 静态缓存、跨节点失效及临时规则撤销。缺自动准入。 |
| 影子环境、投递和丢弃 | `mirror-baseline-write`、`mirror-fault-stop-backpressure` | 覆盖同机投递、过滤、故障隔离、背压、恢复和 ACL 联动。 |
| 外连信任库、握手预检与热重载 | `tls-reload` | Core 和一个 Proxy 拒绝错误 CA、无效证明和过期代际，重载新信任库和客户端证书并重新握手。 |
| 后端连接、镜像和 Sentinel 的 TLS 与迁移 | `tls-backend` | 禁用明文后端端口，检查复制、镜像、RDB HTTPS、半异步 slot 迁移与 Sentinel 发现。 |
| 多入口 TLS 与证书轮换 | `ops-ingress-tls` | 核对 Console、Core、Proxy 管理和业务入口的双向认证。重启轮换 Proxy 证书，比较实际握手和模型指纹。 |
| 账号、管理与业务审计 | `ops-audit` | 核对 Console 登录、签名拒绝、管理员操作前后状态和业务写审计，按 DB 和命令导出并检查脱敏。 |

## 拓扑、配置与发布

| 运维任务 | 联调证据 | 验证范围和缺口 |
| --- | --- | --- |
| 双组建群、客户端读写、命令预检 | `setup`、`cluster-routing` | 搭建双组，按库和分片核对数据。离线命令预检另有独立脚本。 |
| 控制台场景演练与高风险操作核对 | 暂无真机联调断言 | [浏览器用例](../../scripts/validation/browser/tests/console.spec.js)逐一核对场景与六类记录的导出和边界，只覆盖本机页面与模拟回执。 |
| 参考拓扑与集群就绪核对 | 暂无真机联调断言 | [Admin 清单](../../cmd/admin/cluster_plan_test.go)与[路由读取](../../pkg/topom/recovery_test.go)覆盖离线校验、只读采样和异常状态。[ENV-05 三机](env05_linux_regression_zh.md#环境与边界)手工核对了初始布局和恢复后的就绪状态，不计入脚本覆盖。 |
| Core 与 Proxy 部署前离线检查 | 暂无真机联调断言 | [离线 CLI 用例](../../cmd/admin/deployment_test.go)和[服务渲染测试](../../deploy/test_render.py)覆盖本机拒绝路径和两份配置的注册开关组合，[Ansible 替身测试](../../ansible/test_preflight.py)核对工作目录和重启顺序。[ENV-05](env05_linux_regression_zh.md#部署与观测)另验三机开发档、隔离 Ansible 安装和 systemd 模板，未验证预发和生产安装。 |
| Console 静态清单、动态发现与集群缺失 | `setup` | 动态发现后核对 Console `/list` 集群名。尚未覆盖集群缺失和静态清单异常。 |
| Proxy 接入、重初始化、下线与客户端发现 | `cluster-proxy-online-registry`、`cluster-proxy-remove-readd`、`proxy-discovery` | 核对摘除、重新上线和客户端视图。缺显式重初始化失败恢复。 |
| 独享配额、Pipeline、并行度与内存 | `proxy-stateful` | 验证流水线内 HELLO 切换和回复顺序。缺配额、并行度和内存边界。 |
| 版本、命令及参数差异与严格准入 | `valkey-a0-config-and-guards`、`valkey-a8-node-admission` | 验证版本、配置冲突与裸 Valkey 拒绝。缺混合版本变更流程。 |
| Server 准入、持久化、Group 和复制动作 | `setup`、`valkey-a1-replication-swapdb`、`valkey-a4-slotsrestore-types-ttl` | 覆盖纳管、复制上游、全量同步与持久化数据。 |
| 计划切换、Sentinel 协调选举和结果核对 | `ops-failover` | 一组直接计划切换，另一组由三个同机 Sentinel 协调，复核主库和副本的复制关系、选举结果及双 Proxy 读写。 |
| Sentinel、HA 巡检、手动提升与原主库处置 | `ha-promotes-replica`、`ha-restores-topology` | 验证单副本故障提升和原主库恢复。[整机及管理链路故障](env05_linux_regression_zh.md#高可用与恢复)由三机手工验证。缺多候选选择与多机 Sentinel 故障联动。 |
| 全局 SCAN、DBSIZE、INFO 和内存查询 | `proxy-global-queries` | 按真实 slot 归属选择不同主库，核对跨组查询。缺内存查询分支。 |
| 自动 Rebalance、计划扩缩容 | `cluster-rebalance` | 核对再均衡与 slot 归属。缺计划扩缩容。 |
| 客户端跟踪、失效与连接预算 | `proxy-stateful` | 验证另一客户端写入后的失效推送。缺连接预算耗尽与断连。 |
| WAIT 和 WAITAOF 确认与连接配额 | `proxy-stateful` | 有副本时验证 WAIT，开启 AOF 后验证 WAITAOF。缺独享配额耗尽。 |
| RESET 与 CLIENT UNBLOCK | `proxy-stateful` | 检查解阻塞命中与重复请求、RESET 后会话 ID、名称和 DB。 |
| slot 归属巡检、节点索引检查、异步批次状态与控制 | `valkey-a1-slot-hash-and-tagindex`、`valkey-a3-async-migration-fence` | 核对索引、批次状态和迁移围栏。缺控制台巡检操作。 |
| 按数量或区间迁移 slot、动作暂停、阻塞与取消 | `cluster-slot-migrate-single`、`cluster-slot-migrate-range-under-load` | 验证单 slot 和范围迁移。缺 Core 动作暂停、阻塞和取消。 |
| 容量预测、缩容模拟、压测对比 | `perf-summary` | 比较直连和经 Proxy 的吞吐及 P99。缺容量预测和缩容模拟。 |
| 智能均衡、一次性提交与效果复核 | `ops-balance` | 双组 RDB 容量证据、加权计划、凭据重放拒绝、单 slot 键迁移和效果对照。未验证持续流量下的综合模式。 |
| slot 迁移窗口、固定与自适应调速 | `ops-pace` | 检查窗口外动作保持 pending、固定间隔放行、自适应缺样暂停、双 Proxy 采样后恢复以及配置回滚。 |
| 函数库灰度、差异、补发、回滚和扩容 | `ops-functions` | 按组发布并在四节点核对摘要，删除托管库制造漂移，补发、回滚并验证新增组首主自动补齐。 |
| Valkey 分批变更与回滚 | `ops-valkey-batch` | 按组分两批变更 hz，拒绝旧版本，逐批回滚，每次直连四节点回读。未执行 CONFIG REWRITE。 |
| 参数差异、动态覆盖、模板与回滚 | `ops-parameters` | 模板保存、单 Proxy 与 Core 动态覆盖、差异和补发，回滚后核对各自启动值。 |
| 定时任务、批量探测、配置补发、通知及待核对 | `ops-tasks` | 定时双节点探测、幂等创建、按摘要补发，掉线后恢复并核对归档，接收成功和失败通知。共享任务、重新选主与归档另见[本机进程测试](../managed_core_zh.md#本地验证)，现有脚本未覆盖多机接管。 |
| 同代升级、受控排空与异常处置 | `ops-rollout` | 同一源码另编制品，模拟从流量入口移除 Proxy 失败并核对归档，验证受控排空、制品替换、进程启动标识变化和重新读写。自动化使用本机钩子，另有[真实 HAProxy 和两版 Proxy 双向切换](env05_linux_regression_zh.md#部署与观测)。 |
| 接管后待核对事项、未完成记录与确认归档 | `ops-recovery` | 让 PITR 在锁定 slot 后因关机权限不足失败。重启 Core 后回读原记录，核对维护中禁止归档。显式解除维护后检查错误版本与重复确认被拒、归档保留原锁版本和未知结果，复核主库进程与数据。未覆盖跨机接管。 |
| 管理端查询、日志级别、统计重置、拓扑刷新与进程控制 | `cluster-topology-view`、`mirror-baseline-write` | 覆盖管理查询、拓扑和统计重置。缺日志级别等管理分支。 |

## 数据保护与诊断

| 运维任务 | 联调证据 | 验证范围和缺口 |
| --- | --- | --- |
| RDB 上传、远端拉取、联合分析和历史对比 | `rdb-remote-fetch`、`rdb-upload`、`rdb-group-history` | 验证多组来源、两期逐键变化及不一致组拒绝。缺大文件和索引超额。 |
| 主库主动快照、维护窗口、AOF 重写 | `ops-persistence` | 核对窗口、拓扑拒绝、单组 BGSAVE 与 AOF 重写计数、双组主动快照。窗口外拒绝见归档用例。 |
| 跨组停写、协调快照与恢复准入 | `ops-coordinated` | 核对共同暂停预算、复制水位、恢复写入，以及只接受协调集的隔离目标拒绝普通集。 |
| 新集群隔离恢复、预检与回读 | `ops-restore` | 新集群不接 Proxy、副本或 Sentinel，拒绝错误确认和非空目标。恢复两组两个 DB，核对值和绝对过期时间。 |
| 归档、保留、S3、读回校验、恢复演练 | `ops-archive` | 本机 S3 小对象接收器检查条件写入、全量读回及等长损坏。对独立副本模拟过期，核对旧集清理和最新集保护。未联调云厂商及分片上传。 |
| AOF 时间点恢复、维护锁和失败处置 | `pitr-happy-path`、`pitr-lock-until-remove`、`pitr-cancel-before`、`pitr-cancel-in-truncate` | 核对截断结果、全部副本和维护锁范围。S17 [两个取消窗口](env05_linux_regression_zh.md#闪回与恢复)均检查快照、停服、slot 锁和拒绝重复任务。 |
| etcd 预检、持久锁、拓扑导入导出 | `setup`、`env-cluster` | 校验命名空间、集群标识和拓扑锁。缺导入导出。失去多数派及恢复见[三成员 A6 手工验证](env05_linux_regression_zh.md#协调器)。 |
| 数据迁移外部端点的证书校验 | `tls-migration` | 独立外部 CA 预检拒绝不受信来源，确认两端启用校验，执行 scan 迁移及终态逐键核对。 |
| 数据迁移模式、预检、逐键核对、停写切换 | `migration-standalone-to-codis-scan` 及 rdb、sync 两种模式 | 覆盖三种模式、逐键校验和报告。缺真实停写窗口与切换回退。 |
| 迁移过滤、目标限速、断流恢复 | `ops-migration-tuning` | 按 DB、前缀和命令过滤，测四车道共享写入预算，切断复制后核对同一进程部分续传、非幂等计数和逐键报告。 |
| Valkey 内核延迟、复制压缩与持久化指标 | `ops-engine` | 核对四类 LATENCY 回执、GET 直方图、真实 LZ4 复制压缩及 INFO 持久化指标。 |
| 健康报告、延迟采样、慢请求 | `diagnostics.spec.js` | 验证各 Proxy 的延迟采样、脱敏和停止。缺完整健康报告与慢请求串联。 |
| 热力图、大小请求、候选内存与条件追踪 | `diagnostics.spec.js` | 验证 slot 热力图、热点候选和读写归因。缺条件追踪和大小请求全流程。 |
| 会话分组、短连、独享连接和批量终止 | `ops-sessions` | 核对完整秒短连、DB 分组和阻塞会话的独享连接。验证过期目标拒绝、批量关闭和未选连接存活。 |
| Server 慢日志和大请求日志 | `ops-server-logs` | 触发慢命令、大请求和大回复，逐项与内核日志 ID、值和节点对照，检查阈值过滤和脱敏。 |
| 历史对比、快照、CSV、Prometheus 与主动上报 | `ops-history` | 两个采样周期、快照、前期对比、CSV 与 Prometheus，回环接收双 Proxy 的 JSON 主动上报。未联调 InfluxDB、StatsD。 |
| 业务入口探测、外部告警与恢复目标 | 暂无真机联调断言 | [探测用例](../../cmd/admin/probe_test.go)和[规则与时间线](../../deploy/observability/test_availability.py)验证本地证据边界。ENV-05 的[跨机手工探测](env05_linux_regression_zh.md#高可用与恢复)不计入脚本覆盖。 |
| 监控链路与采集覆盖 | 暂无真机联调断言 | [独立专项](env05_linux_regression_zh.md#部署与观测)验证六组件向 Collector 上报、停采恢复、InfluxDB 和 StatsD 收数，不计入套件自动覆盖。 |
| 告警、静默、抑制、通知与恢复 | `ops-alerts` | 真实连接触发父子规则，检查静默、抑制、解除、认领、恢复和回环 Webhook。[跨机回执专项](env05_linux_regression_zh.md#部署与观测)实测成功和失败响应，未投递到真实通知平台。 |

## 下一轮优先验证

1. 按 [SOP 的单机流程](linux_validation_sop_zh.md#单机验证)复验当前版本，确认 Linux Reactor 实际启用、双引擎会话顺序一致、slot 迁移后主库和副本的数据完整、故障提升后原主库仍受管。使用 Ego Lite 从本机直连 Linux Console。7 个 `@serverOnly` 用例另需服务器夹具，备用 Playwright 的普通远端模式会跳过，应单列记录。
2. 单独验证跨主机隔离恢复、真实 S3 服务的分片上传、从上游负载均衡移除 Proxy 及回退、长连接证书轮换，以及表中仍缺少的失败和容量边界。使用独立验证凭据和存储空间。
3. 按三机契约另行验证协调器故障、多副本选主、跨机复制与断流重连。性能数据按[性能方案](performance_10x_zh.md)固定环境、对照基线和持续时间后再作判定。
