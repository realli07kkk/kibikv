# 原生 OpenTelemetry

六个 Go 组件在本进程创建独立的 OpenTelemetry SDK Provider，经 OTLP/gRPC 或 OTLP/HTTP protobuf 推送给 Collector。部署步骤、环境变量和查询示例见[用户指南](../site/content/docs/monitoring/history.md#接入-opentelemetry)。本地验证见 [Mac 原生观测环境](../deploy/observability/README.md)。不需要额外的 KibiKV 监听端口。

Core 和 Console 更名后，`service.name` 为 `kibikv-core` 和 `kibikv-console`，`kibikv.component` 为 `core` 和 `console`。指标名称、单位和统计范围保持不变，含 `kibikv_dashboard_*` 的指标仍由 Core 上报。配套 Grafana 查询和告警规则同时匹配 `kibikv-core` 和 `kibikv-dashboard`。升级时检查自定义服务过滤器、告警条件以及 `admin.core`、`core.task`、`core.event` 等操作名。

## 启动和生命周期

- [配置解析](../pkg/telemetry/config.go)是开关、协议、周期和采样的实现入口。默认不创建 Provider。仅设置标准 OTEL 变量不会开启 KibiKV 上报。显式启用后，按信号读取 exporter 和端点，单信号设置优先。校验不通过时启动失败，错误中不回显 URL。凭据、证书和自定义请求头由对应 SDK 导出器处理。配置和依赖版本分别见源码与 [go.mod](../go.mod)。
- [Open](../pkg/telemetry/provider.go) 创建独立的 MeterProvider、TracerProvider 和 LoggerProvider，避免同进程多实例相互替换。资源包含 `service.name`、`service.version`、本次初始化的 `service.instance.id` 和 `kibikv.component`。Proxy 和 Core 还标记 `kibikv.product`。编译时未注入版本会显示占位版本。
- 指标按周期导出，日志、链路使用 SDK 有界批处理。Collector 无需在组件前就绪。关闭时并发尝试最后一次导出，共用 2 秒超时。网络故障和超时会丢失数据。无磁盘队列，强制退出不保证刷新。Admin 在既有日志退出路径完成操作记录后保留原退出码。
- [指标快照](../pkg/telemetry/snapshot.go)使用 SDK 的外部 Producer。每轮生成新的 Gauge、累计单调 Sum 和累计 Histogram，缺测资源不沿用上轮值。计数回退时更新对应序列的起始时间。请求和操作直方图由 SDK 聚合，事件循环、后端和控制面使用[固定桶](../pkg/telemetry/measure.go)，只在导出时生成标签。外部快照有点数和估算字节预算，超出计入 `kibikv_otel_snapshot_dropped`。桶、标签和资源编码还会占用空间，该预算不保证接收端一定接受请求。

## 覆盖范围

| 组件 | 采集路径与边界 |
| --- | --- |
| [Proxy](../pkg/proxy/telemetry.go) | 复用 Stats 与连接统计，覆盖请求、命令、连接与流量、资源、流水线、ACL、限流、缓存和镜像。可选功能未活动时部分序列缺失。原有计数刷新、手动重置和进程内共享语义保留 |
| [Core](../pkg/topom/telemetry.go) | 拓扑、代理、服务节点和作业的最新数值，slot 队列、探测延后与跳过。协调器实现 `CoordinatorReporter` 时导出 RPC 耗时、请求、超时、拒绝和写入结果。记录受限运维事件和[控制台任务](../pkg/topom/tasks.go) |
| [HA](../cmd/ha/main.go) | 最近成功轮询的代理存活数、服务节点同步就绪数和总数。失败后只标记样本不可用。模型读取、健康轮询、定向探测和提升操作记录耗时和结果 |
| [Console](../cmd/console/main.go) | 静态入口、列表、控制台与 API 分类，按方法和状态记录耗时。通过 W3C Trace Context 关联转发到 Core 的请求 |
| [Admin](../cmd/admin/main.go) | 按 Proxy、Core 或协调器区分一次 CLI 操作，不记录参数。解析失败、帮助、版本和 `--deployment-preflight` 在初始化之前退出。离线预检只输出本机 JSON，不生成 OTLP 数据 |
| [Shake](../cmd/shake/main.go) | 实际迁移 worker 记录任务时长、成功状态、[读写条目总数和速率](../pkg/shake/status/status.go)。不导出源、目标和任务文件，离线检查不启动上报 |

### Proxy 的采样口径

[延迟记录器](../pkg/proxy/latency.go)的计时点由传统引擎和 Reactor 共用。OTel 独立按概率采样，若同时命中在线诊断则复用计时对象。客户端输出完成后只把固定命令名、结果分类、受限错误码和时间放入有界队列。后台生成 `redis <命令>` 服务端 span 和 `kibikv_proxy_request_duration_seconds` 直方图。排队失败或未完成样本计入 `kibikv_proxy_samples_dropped_total`，该值不含 SDK 或后端丢弃。

- `stage` 区分 total、route、queue、roundtrip、ordered_wait、write。纯本地请求只含 total、route、write。多分支命令以最后完成的后端分支计算关键路径。各分位数不可直接相加。
- 采样直方图不能替代总请求计数。请求不携带自定义 Redis 追踪字段，Proxy span 从本进程开始，不会自动连接到应用或 Valkey 内核。没有修改 Valkey 源码。
- [HTTP 和操作埋点](../pkg/telemetry/operations.go)只使用已注册模板或固定类别。日志包括启动、停止、受限事件和失败摘要，不复制原业务日志、访问审计、键值、令牌、客户端地址、URL 查询串或原始错误。错误日志在可用时附带 trace ID 和 span ID。

[请求成本](proxy_qps_rate_limit_zh.md#后端工作量与入口计费)按准入后的前端请求统计，与日志及链路抽样比例无关。路径只用五个固定值。每个 Proxy 进程在配套存储口径下增加至多 397 条序列（3 × 5 × 18 个计数桶展开序列、5 × 23 个时长展开序列、10 个累计值与 2 个当前或峰值）。[实收测试](../pkg/proxy/request_cost_test.go)同时核对后端与 OTLP，拒绝按键名、地址或请求号展开。

### Core 的采集口径

[采集入口](../pkg/topom/topom_history.go)复用现有 [Proxy 监控](../pkg/topom/history_proxy.go)和 [Server INFO、拓扑与迁移快照](../pkg/topom/history_servers.go)。只开 OTLP 指标会定期读取 Proxy 监控接口，带来额外管理请求。历史或告警已开启时共用一轮采集。OTLP 独立保存最近一帧的引用，不改变历史接口、告警和本地落盘开关。

`kibikv_monitor_<字段>` 按 `scope` 和 `resource` 区分集群、节点、组、命令、规则、错误、迁移和 slot。[累计字段判定](../pkg/topom/telemetry.go)复用 [engineRates](../pkg/topom/engine_metrics.go) 的 10 个原始计数，另含 `expired_total`、`evicted_total`、`audit_dropped_total`、`ha_switches`、`reconnect_attempts`、`reconnects`，共 16 个单调 Sum。当前任务失败数、窗口错误、当前复制连接的字节汇总和速率仍为 Gauge。原有数值、标签和 Prometheus 接口不变。[单位](../pkg/telemetry/measure.go)依据原始值设置，例如 `By`、`By/s`、`us`、`s`、`%`、`1/s`。部分指标要求连续的有效采样或另行开启诊断。超过三个采集周期的帧不再导出数值，查看 `kibikv_monitor_fresh` 和 `kibikv_monitor_age_seconds`。资源维度包含拓扑地址、规则及作业 ID，部署时限制后端访问和保留周期。

### 连接与 Reactor

- [后端计时](../pkg/proxy/telemetry_io.go)与请求采样分开。按 `pool` 分组，shared 覆盖共享、ACL 与 RESP3 连接的拨号和握手，reactor 含拨号、握手与套接字转换，dedicated 计 TCP/TLS，后续协议读写按 I/O 统计。超时的 `phase` 区分 connect 和 io。重试只统计新建连轮次，同一故障可能触发多个连接重建。
- [事件循环](../pkg/proxy/reactor.go)按 `reactor` 序号观察忙时和定时扫描滞后。忙时扣除 poll 等待，滞后为实际执行扫描与应执行时间的差。队列区分 inbox、client_ring、backend、parked，慢路径工作池和请求采样队列分别看深度与容量。环中请求、后端待回包和待写字节取最近扫描的快照。
- [客户端背压](../pkg/proxy/reactor_client.go)在输出达到高水位时开始计时，恢复或断连时结束。另有当前暂停客户端、写入暂不可用、慢客户端超时断开和慢路径提交拒绝计数。不会向导出端传送客户端地址、键或后端地址。

### 协调器与故障切换

- [etcd](../pkg/models/etcd/metrics.go) 的一元 RPC 在挂接观察器后记录耗时分布和失败码，启动早期的请求可能已计入原始总数。Proxy 的[注册与续租](../pkg/proxy/etcdonline/registry.go)单独记录注册状态、估计 TTL、有效回执及其年龄、续租异常退出、重试和补登记。Core 的锁值表示最近一次获取或[所有权检查](../pkg/topom/route_dispatch.go)已确认，检查失败或释放时为 0。没有额外轮询锁。
- [HA 轮询](../cmd/ha/telemetry.go)的 `source=ha` 从首次疑似主库异常计到针对异常节点再次探测确认，恢复或主库变化后丢弃旧起点。选举耗时只含本地候选选择，未选出候选时 `success=false`。禁用自动维护时不执行这两步。
- [Core](../pkg/topom/telemetry_ha.go) 对每台已配置 Sentinel 增加一个[独立只读订阅](../pkg/utils/redis/sentinel_metrics.go)，仅在启用指标时建立。按单台、单组配对 `+sdown` 到 `+odown`，以及 `+try-failover` 到 `+elected-leader` 或 `-failover-abort-not-elected`。解除下线只清理检测起点，换连接或主库切换才清空整组。不同观察者可能同时记录同一次事件，缺少一端时没有样本。订阅失败单独计数，不阻塞已有主库切换通知。
- [主库地址核对](../pkg/internal/masterprobe/probe.go)在 Proxy 和 Core 分别计时。只统计需要解析别名的轮次，按结果累计去重地址数。监控已替换或相关组在提交前变化时另计过期批次。Proxy 的[别名复核](../pkg/proxy/master_alias.go)复用相同的探测指标，另报仍待复核的组数和同一 Sentinel 配置版本下实际校正主库地址的累计次数。重试用尽但身份仍未明时保留计数。确认是不同主库进程、组被移除也会降低待复核数，只有实际校正地址才增加收敛次数。只记录固定类别，不包含地址、组号、凭据和 run_id。见[地址字典](shared/otel_metrics_zh.md#主库地址核对)。
- 路由收敛计时覆盖普通提升、主库计划切换和 Sentinel 接管最终一次下发调用到代理确认或错误。按 `source=promotion|ha_deferred|ha_retained|planned|sentinel` 和 `success` 分开。带[已确认停服入口](runtime_and_recovery_zh.md#ha-提升与入口停服)的 HA 发布单列为 `ha_deferred`，成功只证明本轮必要入口完成下发，没有受影响的代理或 slot 时不计时。`ha_retained` 仅表示在发升主命令前保留原主库、重新发布路由的尝试，不计为主库切换。Sentinel 路径按组和配置版本关联本进程实际观测到的主库地址变化，跳过同地址的首次同步。重启前遗留的路由补发缺少本地起点，不计入该样本。各段时间不代表实际故障发生到业务完全恢复的时长。

### 自身可观测性

- [进程采样](../pkg/telemetry/process.go)统计本进程的 CPU 累计微秒和相邻采样间使用的核数，排除子进程。当前 RSS 在 Linux 读取进程统计，在启用 cgo 的 macOS 使用 Mach。取不到当前值时省略该序列。
- Core 记录整帧采集耗时、未生成新帧的失败次数以及缺少有效 Proxy 样本的次数。各组件另有快照构造耗时、取消或超时次数和点数预算丢弃量。
- [导出监测](../pkg/telemetry/export.go)按信号统计批次尝试、最终失败、在途和耗时。日志和链路在进入 SDK 批处理前预留名额，交给导出器时释放，排队量含已组批但尚未交付的记录。容量满时拒绝新记录并计数。指标按周期直接导出，无此队列。导出器内部重试不逐次计数，接收成功后的下游丢弃无法从这里判断。

## 共享 Core 的采集边界

[共享任务](../cmd/core/work.go)按集群上报队列、执行、待核对和未确认通知四个 Gauge，累计领取、提交、终结和容量拒绝只用 `result` 区分。查看当前 Master 时取最新采样，累计值按进程计算增量。禁止用任务号、文件、URL 或请求号作标签。控制面看板和 `--otel` 告警覆盖待核对、通知积压及容量拒绝。

[内置巡检](../pkg/topom/failover_metrics.go)按本机集群保留累计量，每次重新选主后重置巡检样本和故障确认起点。观察时以 Core 来源查看健康、代理和复制节点数量，独立 HA 的进程指标单独展示。健康样本缺失时不补节点零值。管理接管和数据主库切换耗时分开。新增巡检失效、排空待确认、隔离待核对与旧身份拒绝告警，具体判断条件见[指标字典](shared/otel_metrics_zh.md)。

Console 静态文件命中沿用 `kibikv_http_request_duration_seconds`，按 `http.route=/{asset...}` 区分普通转发，未引入文件名或账号标签。代理响应不透传上游同名命中头。[本机回归](../cmd/console/http_contract_test.go)区分静态命中与上游 503，历史公网问题缺少同期记录。容量预留复用等待切换指标，实际竞选再开始计时。固定清单和动态目录均记录发现校验失败。隔离迁移的未决状态可在持久记录和受限 slot 中核对，未发布的执行协议不混入已发布的调度器统计。

[共享 Core](managed_core_zh.md) 由节点上报 `kibikv_core_cluster_online`，按清单中的集群 ID 和名称区分启动失败、停止与运行。进程时长、goroutine、CPU 和内存只在节点采集。每个集群的独立导出器沿用节点实例 ID，附带集群身份、部署版本号和兼容名称。看板变量同时检索进程时长与该在线指标，使无 Proxy 样本的共享集群也能被选择。租约模式下，健康备节点的在线和就绪值均为 0。按集群聚合 `kibikv_core_leader_ready`，持续没有就绪的 Master 时，先排查进程缺测、容量和恢复阻塞，再比较距上次续租、确认 Master 身份和控制器自检的时间。动态目录按进程统计，在运行时看板核对已载入数、待载入数和同步失败增量，无需按集群筛选。只读 Master 的空分组增删可用值为 0。详见[多节点指标](shared/otel_metrics_zh.md#多节点-core-选主与接管)和[故障注入](../cmd/core/election_integration_test.go)。测试见 [provider_test.go](../pkg/telemetry/provider_test.go) 与 [node_integration_test.go](../cmd/core/node_integration_test.go)。

[独立告警规则](../deploy/observability/rules.py)的 `--otel` 使用清单样本兼容共享 Core 的进程心跳。租约模式按集群聚合近期就绪、容量和阻塞采样。全体缺测时用采集中断规则识别，单个备节点的零值不触发缺少 Master 的告警。

## 指标字典与 Grafana

[共享字典](shared/otel_metrics_zh.md)按指标名维护简称、类型、单位、来源或范围、额外属性和读数含义。[用户指标字典](../site/content/docs/monitoring/metrics.md)通过 OINK 引入同一文件。

[Grafana 看板图解](../site/content/docs/monitoring/grafana.md)按模板编号说明入口和读数。更新模板的变量、图例或分组时，用独立演示数据源核对并更新对应截图，保留时间范围和筛选条件，避免拍入真实实例及账号信息。

[看板生成器](../deploy/observability/dashboards.py)解析表格，为每个 scope 分开生成查询，按服务拆分跨组件指标。承载分组的三级标题也用于看板折叠行。固定指标表有额外属性列，快照表的范围列对应 `scope`。范围和标签使用顿号分隔，指标名及单位用行内代码。

布局参考 Pigsty 的 Redis 总览、集群和实例分层，以及稳定 UID、变量联动和主题导航。KibiKV 直接查询原生 OTLP 数据，保留集群、采集进程、资源与阶段等维度。无需部署 Pigsty 的 exporter、记录规则或外部面板插件。[导入与维护](../deploy/observability/README.md#grafana-看板)说明生成、离线校验和独立演示方式。

累计值与每秒速率分轴显示。直方图在查询中同时使用桶、计数和总和，分位数按时间窗口计算，累计均值保留短任务的单次读数。Grafana 变量保留 `service.instance.id` 以区分重启，避免把不同来源的数值拼在一起。

`kibikv_dashboard_replication_actions` 从 Core 已发布的不可变拓扑读取每种复制动作状态的节点数，独立于监控帧和后端 INFO。动作结果补记成功后计数随拓扑更新，重试不会累加。实现见 [collectReplicationActions](../pkg/topom/telemetry.go)，导出检查见 [TestOTelReplicationActions](../pkg/topom/telemetry_test.go)。

[节点试排](../cmd/core/placement_cache.go)与[普通调度](../cmd/core/reconcile.go)按 Core 进程计量，不带集群维度。目录拒绝过期发布同样按节点核对。补读、入口差额和能力准入按已登记集群拆分，沿用 `cluster_id`。版本、操作号及地址不能成为本次新增维度。计数类直方图通过 [Counts](../pkg/telemetry/measure.go)采集，单位与桶见[共享字典](shared/otel_metrics_zh.md)。累计值在进程重启或同名集群重新建立后按各实例重新计算增量。

### 变更时的指标检查

[历史基线与查询回放](../deploy/observability/README.md#历史兼容检查)独立核对固定名称与各监控帧范围。兼容检查以 `0f363650` 为同仓改动前参照，未推定公开发布的支持范围。[事件测试](../pkg/telemetry/contract_test.go)直接读取 Producer 的累计值、采集起点和桶，[告警测试](../pkg/alert/contract_test.go)使用旧规则和当前规则分别重放缺测、中断及恢复。旧查询在隔离 VictoriaMetrics 中使用合成样本，不能单独证明应用一定发出目标样本。

新增功能、调整行为或修复缺陷时，沿受影响的执行路径检查下面两项。即使没有修改 OTel 代码，也要检查业务统计和监控帧。[Core](../pkg/topom/telemetry.go) 会把帧中的数值字段按 `scope` 转换为 `kibikv_monitor_<字段>`，同一字段新增适用范围也会影响字典和查询。

1. **现有指标的解释还准确吗？** 对照[指标字典](shared/otel_metrics_zh.md)核实统计对象、计数条件、计时起止、单位、标签取值、聚合范围及缺测条件。尤其要检查重试是否重复计数、开关关闭后是零值还是缺测。名称没变也可能需要修订字典和面板提示。
2. **是否需要新增指标？** 用现有指标能否判断新路径有没有执行、耗时或积压是否异常、失败发生在哪一步？能可靠判断时直接复用。统计含义相同但需要区分来源时，优先考虑取值有限的标签。仍有缺口时补充指标，避免用键名、请求 ID 或原始错误作为标签。

例如，新增一种后端连接池时，若超时仍分为建连和读写，可复用 [`kibikv_proxy_backend_timeouts_total`](../pkg/proxy/telemetry_io.go)，补齐 `pool` 取值及图例。若要判断请求在池中等待连接有多久，超时次数无法回答。应先核对已有排队耗时的计时边界，未覆盖这段等待时再补耗时分布。

**有影响时，同步更新并验证**

- 对照埋点、[单位映射](../pkg/telemetry/measure.go)和实际导出结果，更新共享字典及受影响的测试。监控帧字段要逐个核对 `scope`。指标增删或类型、范围变化时，同步核对字典和用户页中的数量说明。
- 字典或看板查询有改动时，按[模板生成与校验步骤](../deploy/observability/README.md#grafana-看板)重新生成 JSON，检查查询、筛选项、单位和图例。同步更新受影响的[用户指标字典](../site/content/docs/monitoring/metrics.md)、看板图解及截图。
- 运行受影响的[埋点测试](#验证)、[看板覆盖测试](../deploy/observability/test_dashboards.py)和 `python3 -B site/check.py`。用正常和异常样本核对读数。覆盖测试可以检查字典里的指标是否有对应面板，无法发现从未埋点的失败路径。

## 新增观测与可选外部信号

- [Core](../pkg/topom/telemetry.go)在启用告警引擎时读取外发队列与本进程计数。投递失败按通知记录计数，部分失败也计一次。每种已启用的出口保留最近成功或失败时间，供[监控链路](../site/content/docs/monitoring/coverage.md)核对，避免用成功发送代替接收端回读。
- [备份采样](../pkg/topom/backups.go)区分逐组文件覆盖、当前拓扑可供预检的候选、时间差、回读与目标侧恢复。只增加集群级字段，备份 ID、组地址、任务号和对象位置不会成为新标签。无候选不报年龄，无执行证据不报成功率。详见[灾备说明](backup_zh.md#灾备就绪度与恢复历史)。
- [外部模板](../deploy/observability/external.py)通过独立的主机、etcd 与业务探测标签生成专题 13 和 15，不进入 OTLP 计数。专题 14 归集原生备份与恢复指标。业务和入口下钻保留集群、时间和单个资源。告警趋势定位由模板生成器生成稳定 UID 和面板号，当字段转移到新专题时同步检查 [panels_gen.json](../pkg/alert/panels_gen.json)。
- 本次在 macOS 临时 Grafana 和 VictoriaMetrics 使用隔离合成数据核对 16 张看板、679 个查询目标和 50 个变量查询，另外核对正常、局部异常和无数据的规则表达式。独立构造缺字段、超时未观测、读失败、成功、过期、未来时间、重复或矛盾来源、非法值，逐目标确认缺测告警不重复且不被计入读失败。未接入真实主机 exporter、外部规则引擎或生产通知服务。下列历史记录保留原有版本范围。

## 验证

```sh
go test -mod=readonly -race -count=1 ./pkg/telemetry ./pkg/proxy ./pkg/topom ./pkg/models/etcd ./pkg/proxy/etcdonline ./pkg/utils/redis ./cmd/console ./cmd/ha ./cmd/admin -run '^TestOTel'
```

[测试接收器](../internal/oteltest/receiver.go)在回环端口解码 OTLP/HTTP protobuf。测试覆盖关闭与逐信号开关、请求脱敏、日志与 span 关联、计数重置、快照预算、请求队列、接收器停滞、历史开关隔离及 Admin 异常退出。Mac 的 Reactor 测试使用便携轮询器。

2026-12-22 在 Apple Silicon Mac 做功能联调，使用内存协调器、临时 KibiKV Server、Proxy 和 Core 实例以及独立 Console、HA、Admin 与 Shake 进程。两种协议经本机 Collector 写入 VictoriaMetrics、VictoriaLogs、VictoriaTraces。按实例 ID 核对三种信号，检查 GET 阶段、Server 内存、Console 到 Core 的父子 span、HA 就绪数和 16 条迁移写入。同日追加原生 etcd 的注册续租、RPC 和 Core 锁状态检查，在 VictoriaMetrics 回读结果。[主库切换用例](../pkg/topom/telemetry_ha_test.go)另用三个本机 Sentinel 执行计划切换和临时主库停机后的自动切换，从测试接收器核对选举和最终路由计时，切换后通过 Proxy 读取原数据。自动切换的一次实测收到三个故障确认、一个成功选举和一次成功路由下发。

与接入前的 `e16f98d6` 对照，同一帧的旧 Prometheus 数据和 OTLP 记录按资源与字段核对。9 类资源覆盖 202 个不同字段、275 个资源类型与字段组合，含专门触发或构造的样本。首帧 94 个、连续采样后 130 个、启用诊断并产生请求后 137 个。加上六个组件共用和独有的 118 个固定名称，合计 320 个名称，分为 230 个 Gauge、76 个累计单调 Sum 和 14 个 Histogram。按名称去重，不含直方图展开的桶或属性组合。以上为引入主库地址核对指标前的统计，现行数量见[共享字典](shared/otel_metrics_zh.md)。这些数据描述当时版本的可导出范围，不能据此推断任一运行实例会同时产生全部指标。

配套模板在本机 Grafana 13.4.0 通过文件预置加载。2026-12-22 用独立 Collector 将合成 OTLP 数据写入临时 VictoriaMetrics，核对全部资源组合及直方图三类查询。另在原生验收环境使用独立演示数据源回读 13 张看板、609 条面板查询及 42 条变量查询，检查浏览器中的集群筛选、跨页跳转和折叠分组。这些验证确认模板和查询可用，不能证明线上已发生所有故障。

本机检查未覆盖生产负载、远端 TLS、多机网络故障或 Linux epoll。

[ENV-05 观测补验](validation/env05_linux_regression_zh.md#部署与观测)以独立 Linux Collector 分别接收 OTLP/HTTP protobuf 与 gRPC，确认六种服务名及三类信号，并在停采和重启期间核对业务读回与信号恢复。未核对生产采集系统的留存和告警。
