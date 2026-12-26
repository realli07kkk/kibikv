## KibiKV 原生 OpenTelemetry 指标字典

这份字典覆盖 397 个 OTLP 指标名。先用完整指标名搜索，再确认组件、范围和单位。185 个由 Go 组件直接上报，212 个由 Core 从集群监控帧转换。不同资源可以使用同一个名称，共有 285 个范围与字段组合。一个指标的多个标签取值、桶边界和统计后缀只算一个名称。

## 读数约定

- **Gauge**（271 个）表示当前值、窗口值或已算好的速率。带 `_per_second` 的数值直接使用。缺测、关闭功能、未触发事件和真实零值要分开判断。
- **Sum**（102 个）是单调累加的累计值。按实例和标签分开计算增量或速率，再按需要聚合。实例重启或手动清零可能重置基线。只有一个样本的短任务请查原值。
- **Histogram**（24 个）是累计分布。耗时用秒，步数、命令数用 `1`。在配套 VictoriaMetrics 中，`_count` 为样本数，`_sum` 为观测值之和，`_bucket` 按 `le` 标记不超过桶边界的样本数。区间均值用同段总和增量除以样本增量，分位数从桶计算。没有新样本不能解释为零。计数桶上界为 0、1、2、4、8、16、32、64、128、256、512、1024、4096、16384、65536 及正无穷。
- **单位**沿用 OTLP 元数据。`1` 表示数量、状态、标识或无量纲比值，`1/s` 表示每秒次数，`{cpu}` 表示核数，`%` 表示百分数。`By` 表示字节，`By/s` 和 `KiBy/s` 分别表示字节每秒和 KiB 每秒。`s`、`us` 表示秒和微秒，`ms/s` 与 `us/s` 表示每秒累计的毫秒和微秒。
- **资源**用 `service.name` 区分 `kibikv-proxy`、`kibikv-core`、`kibikv-ha`、`kibikv-console`、`kibikv-admin` 和 `kibikv-shake`，另有 `service.instance.id`、`service.version` 和 `kibikv.component`。单机每次初始化生成新实例标识。共享 Core 同一进程共用实例标识，进程指标只上报一次。每个运行集群带 `kibikv.product`、`kibikv.cluster.id` 和 `kibikv.cluster.generation`。节点上报的集群在线状态用数据点属性 `kibikv.product` 和 `cluster_id` 区分集群。表中「通用」指全部六种组件，短任务可能只在退出时上报一次。
- **升级查询**　旧服务名为 `kibikv-dashboard`、`kibikv-fe`。查询跨版本区间时同时选择新旧服务。`kibikv_dashboard_*` 指标由 Core 上报，名称保持不变。
- **时间窗口**由代理即时统计、Core 周期采集和 OTLP 导出分别决定。Core 对累计值求差需要同一进程的连续有效帧，首次采集、计数回退、重启或间隔超过两个采集周期时可能缺测。扩展探测失效时仍可能有部分基础数据。

## 属性与范围

| 属性 | 取值和使用方法 |
| --- | --- |
| `scope`、`resource` | `cluster` 为整个集群，`proxy` 和 `server` 为节点地址，`group` 和 `slot` 为编号，`command` 为命令名，`rule` 为策略类型和规则 ID，`error` 为错误码，`migration` 为作业 ID。不要跨层相加。 |
| `command`、`stage` | 请求采样按命令区分。total 为端到端，route 为路由，queue 为后端排队，roundtrip 为往返，ordered_wait 为等待按序输出，write 为写回。各阶段分位数不能相加。 |
| `pool`、`phase` | shared 为共享连接，reactor 为事件循环连接，dedicated 为独享连接。connect 表示建连，io 表示读写。 |
| `reactor`、`queue` | 每个代理内部的循环编号。inbox 为消息，client_ring 为客户端请求环，backend 为后端未完成请求，parked 为等待再次处理输入的客户端。 |
| `source`、`success` | ha 为独立 HA 轮询，sentinel 为 Sentinel 观察或接管，planned 为计划切换，promotion 为普通提升，ha_deferred 为有已确认停服入口需要补发路由的 HA 提升，ha_retained 为提交提升副本的请求前恢复原主库路由。成功与失败分别为 true 和 false。 |
| `signal`、`code` | 导出信号为 metrics、logs、traces。协调器错误码采用 gRPC 状态名。 |
| `operation`、HTTP 属性 | 管理动作使用固定操作名。HTTP 只保留请求方法、路由模板与状态码。 |

## 组件直接上报

### 进程与服务入口

| 指标名 | 简称 | 类型 | 单位 | 组件 | 额外属性 | 含义与判读 |
| --- | --- | --- | --- | --- | --- | --- |
| `kibikv_process_uptime_seconds` | 启动时长 | Gauge | `s` | 通用 | — | 自当前进程初始化观测管道以来的秒数。回落时按实例标识确认是否重启。 |
| `kibikv_process_cpu_cores` | CPU核数 | Gauge | `{cpu}` | 通用 | — | 本进程用户态与内核态 CPU 时间增量除以经过时间，1 表示占用一个核。连续两次采样后才有值，排除子进程。 |
| `kibikv_process_cpu_microseconds_total` | CPU累计时间 | Sum | `us` | 通用 | — | 本进程用掉的用户态和内核态 CPU 微秒数。每秒增量除以一百万可换算为核数。 |
| `kibikv_process_rss_bytes` | 常驻内存 | Gauge | `By` | 通用 | — | 当前留在物理内存中的进程页大小。Linux 与启用 cgo 的 macOS 可用，读取失败时省略。 |
| `kibikv_go_goroutines` | 协程数 | Gauge | `1` | 通用 | — | 采集时存活的 Go 协程总数。结合请求量查看空闲后是否回落。 |
| `kibikv_http_request_duration_seconds` | HTTP处理耗时 | Histogram | `s` | Console、Proxy、Core | `http.request.method`、`http.route`、`http.response.status_code` | 从进入 HTTP 中间件到处理器返回，按方法、路由模板、响应状态码分布。Console 静态文件命中记作 `/{asset...}`，按账户渲染的首页另计。未匹配的路径归入 unmatched，4xx 与 5xx 可分开查看。 |
| `kibikv_operation_duration_seconds` | 组件操作耗时 | Histogram | `s` | Admin、HA、Shake、Core | `operation`、`success` | 按固定操作名和是否成功记录，包括管理命令、控制台任务、HA 轮询与提升、Shake 任务。单次进程应查累计样本和耗时总和。 |

### 采集与导出

| 指标名 | 简称 | 类型 | 单位 | 组件 | 额外属性 | 含义与判读 |
| --- | --- | --- | --- | --- | --- | --- |
| `kibikv_otel_collect_duration_seconds` | 指标快照生成耗时 | Histogram | `s` | 通用 | — | 构造一轮组件快照和整理数据点的时间，不含将快照发到 Collector 的时间。 |
| `kibikv_otel_collect_failures_total` | 快照生成失败 | Sum | `1` | 通用 | — | 采集上下文在生成前或生成期间取消、超时的累计次数。下一次成功上报后可见。 |
| `kibikv_otel_snapshot_dropped` | 快照超限丢点 | Gauge | `1` | 通用 | — | 本轮超过快照点数或估算字节预算而省略的点数。按当轮读数查看，不对它求速率。 |
| `kibikv_otel_export_attempts_total` | 导出批次 | Sum | `1` | 通用 | `signal` | 每种信号交给导出器的批次数，包括失败批次。SDK 内部网络重试不单独累加。 |
| `kibikv_otel_export_failures_total` | 导出失败 | Sum | `1` | 通用 | `signal` | 每种信号最终返回错误的批次数。无法反映 Collector 接受之后下游的丢弃。 |
| `kibikv_otel_export_inflight` | 在途批次 | Gauge | `1` | 通用 | `signal` | 当前正在导出且尚未返回的批次数。指标自身的读数在本轮发送之前取得。 |
| `kibikv_otel_export_duration_seconds` | 导出耗时 | Histogram | `s` | 通用 | `signal` | 导出器收到批次到返回的时间，含内部重试和失败等待。结合失败批次区分慢与不可达。 |
| `kibikv_otel_queue_depth` | 等待导出记录 | Gauge | `1` | 通用 | `signal` | 日志或链路已占用队列名额、尚未交给导出器的记录数。含已组批待交付的记录，排除在途批次。 |
| `kibikv_otel_queue_capacity` | 导出队列容量 | Gauge | `1` | 通用 | `signal` | 每种信号允许同时等待交付的记录上限。指标走周期直发，只有日志和链路提供此值。 |
| `kibikv_otel_queue_dropped_total` | 导出队列丢弃 | Sum | `1` | 通用 | `signal` | 日志或链路入队超限、处理器拒绝而丢失的记录总数。与导出失败批次的统计单位不同。 |

### Core 采集与路由

| 指标名 | 简称 | 类型 | 单位 | 组件 | 额外属性 | 含义与判读 |
| --- | --- | --- | --- | --- | --- | --- |
| `kibikv_monitor_fresh` | 采集帧有效性 | Gauge | `1` | Core | — | 1 表示最新帧在三个采集周期内且时间未超前。初次尚无帧、帧过期或时钟异常为 0，此时资源数值暂停上报。 |
| `kibikv_monitor_age_seconds` | 采集帧年龄 | Gauge | `s` | Core | — | 当前时刻与最近一次采集帧时间之差。首次采集前缺测，负数提示时钟异常。 |
| `kibikv_monitor_dropped` | 帧内丢弃 | Gauge | `1` | Core | — | 最新有效帧因资源、字段、事件或诊断条目预算而丢弃的记录数。发生在 OTLP 快照生成之前。 |
| `kibikv_monitor_collect_duration_seconds` | 集群采集耗时 | Histogram | `s` | Core | — | Core 执行一次采集的总时间，含等待、读拓扑、请求 Proxy、整理帧和已启用的本地处理。 |
| `kibikv_monitor_collect_failures_total` | 集群采集失败 | Sum | `1` | Core | — | 未发布新监控帧且 Core 仍在运行的采集轮数。部分代理缺测单独统计。 |
| `kibikv_monitor_proxy_probe_failures_total` | 代理探测失败 | Sum | `1` | Core | — | 每轮未取得有效扩展样本的 Proxy 数量累计。基础统计仍可能来自较新的缓存。 |
| `kibikv_dashboard_pending_slots` | 待核对路由 slot 数 | Gauge | `1` | Core | — | 已持久化、需要按当前拓扑重新下发或核对的 slot 数。与 slot 迁移任务排队数分开观察。 |
| `kibikv_dashboard_replication_actions` | 复制动作节点数 | Gauge | `1` | Core | `state` | 按已发布拓扑统计 pending、syncing、synced_failed 三种状态的节点数。无拓扑时缺测，已有拓扑时空状态报零。同步结果待补记时仍计入 syncing，不能据此推断后端命令仍在执行。 |
| `kibikv_dashboard_deferred_probes_total` | 延后发布探测 | Sum | `1` | Core | — | 探测结果在同步等待预算内未合并，转由后台继续发布的次数。 |
| `kibikv_dashboard_skipped_probes_total` | 跳过发布探测 | Sum | `1` | Core | — | 拓扑锁忙且后台发布名额已满时仅验证、不合并结果的次数。持续增长时检查控制面争用。 |
| `kibikv_core_cluster_online` | 共享 Core 集群在线状态 | Gauge | `1` | Core | `cluster_id` | 按节点清单中的合法集群身份采样。持久模式运行中或租约模式本机 Master 就绪为 1，备节点、启动失败或停止为 0。进程退出后缺测。单机模式不产生此指标。 |

### 多节点 Core 选主与接管

| 指标名 | 简称 | 类型 | 单位 | 来源 | 额外属性 | 含义与判读 |
| --- | --- | --- | --- | --- | --- | --- |
| `kibikv_core_catalog_loaded_clusters` | 动态集群已载入 | Gauge | `1` | Core | — | 开启动态目录的节点已载入的动态路由数，包含候选，按进程查看。 |
| `kibikv_core_catalog_pending_clusters` | 动态集群待载入 | Gauge | `1` | Core | — | 本节点最近一次成功同步时，已批准但等待本地配置、校验或旧实例退出的动态集群数。 |
| `kibikv_core_catalog_sync_errors_total` | 集群目录核对失败 | Sum | `1` | Core | — | 本节点动态同步、整体容量校验或处理发现请求时核对固定及动态目录快照失败的累计次数。单条配置未就绪另计待载入数。 |
| `kibikv_core_lease_remaining_seconds` | 续租确认剩余时间 | Gauge | `s` | Core | `cluster_id` | 本机持锁期间，续租截止间隔减去距上次已确认请求发出的时间，最小为零。尚未确认时缺测。 |
| `kibikv_core_blocked_resources` | 受限资源数量 | Gauge | `1` | Core | `cluster_id`、`resource_type` | 本机最近一次完整核对中，受限分组 group、slot 和受影响入口 proxy 的数量。全局受限、未核实或备节点为零，同时检查接管受阻和 Master 就绪指标。 |
| `kibikv_core_handoff_pending` | 等待切换 Master | Gauge | `1` | Core | `cluster_id` | 本机等待手动切换或节点维护收尾，或作为迁入候选正在预留接管容量时为 1。 |
| `kibikv_core_takeover_incomplete_duration_seconds` | 未就绪的接管耗时 | Histogram | `s` | Core | `cluster_id`、`result` | 从发起竞选到失败返回（failed，含其他节点胜出），或到成为 Master 后始终未就绪就退出并完成清理（abandoned）。 |
| `kibikv_core_leader_ready` | Master 就绪 | Gauge | `1` | Core | `cluster_id` | 本节点已确认是 Master 且状态为 Ready 时为 1。按集群跨节点求和，正常为 1。备节点为 0，缺测另查进程。 |
| `kibikv_core_metadata_write_ready` | 空分组增删是否可用 | Gauge | `1` | Core | `cluster_id` | Master 就绪且启用空分组增删时为 1。只允许新建空分组或删除没有 slot 引用的空分组。不能据此判断业务写入或后端操作是否可用。 |
| `kibikv_core_failover_sample_age_seconds` | 距上次内置巡检的时间 | Gauge | `s` | Core | `cluster_id` | 最近一次完整巡检距今的秒数。仅在启用内置巡检且 Master 本次接管后已有样本时提供。 |
| `kibikv_core_failover_sample_stale` | 内置巡检样本失效 | Gauge | `1` | Core | `cluster_id` | Master 本次接管后尚无样本，或样本距今超过两轮巡检周期与 5 秒中的较大值时为 1。未启用巡检或节点为备节点时不上报。 |
| `kibikv_core_failover_drain_pending` | 入口排空未确认 | Gauge | `1` | Core | `cluster_id` | 排空超时或紧急暂停转发的确认不全为 1。不能据此释放连接或重放业务。 |
| `kibikv_core_failover_fenced_pending` | 原主库隔离待核对 | Gauge | `1` | Core | `cluster_id` | 隔离结果未知、已隔离尚未确认副本提升结果或持续隔离证明失效时为 1。 |
| `kibikv_core_failover_decisions_total` | 内置巡检与提升 | Sum | `1` | Core | `cluster_id`、`result` | 本机累计分组评估 observe、阻塞判定 blocked、执行端提交尝试 submitted、完成提交 completed。阻塞可跨轮重复，提交尝试不代表实际送达。 |
| `kibikv_core_failover_legacy_rejected_total` | 旧 HA 身份拒绝 | Sum | `1` | Core | `cluster_id` | 租约模式拒绝已验签的旧 HA 服务请求次数。无效签名不计。 |
| `kibikv_core_tasks_queued` | 共享任务待调度 | Gauge | `1` | Core | `cluster_id` | 开启共享任务后，Master 最近一次采样的排队任务数，包括尚未到期的计划。备节点不报。 |
| `kibikv_core_tasks_running` | 共享任务执行中 | Gauge | `1` | Core | `cluster_id` | 已领取或已提交但尚未结束的任务数，不含通知。 |
| `kibikv_core_tasks_review` | 待核对的共享任务执行记录 | Gauge | `1` | Core | `cluster_id` | 可能已执行但结果尚未确认的任务执行次数。请在原执行节点核对执行记录。 |
| `kibikv_core_task_deliveries_pending` | 任务通知待确认 | Gauge | `1` | Core | `cluster_id` | 排队、发送中及结果未知的通知数。结果未知时不自动重发。 |
| `kibikv_core_task_transitions_total` | 共享任务状态变更 | Sum | `1` | Core | `cluster_id`、`result` | 本节点累计领取或接续 claimed、提交 submitted、回写结果 finished、容量拒绝 capacity。提交和回写含通知，容量拒绝可能重复计数，不能据此统计业务成功数。 |
| `kibikv_core_recovery_blocked` | 接管受阻 | Gauge | `1` | Core | `cluster_id` | 本节点接管时仍有恢复检查未通过则为 1。可在 Core 高可用页查看原因。 |
| `kibikv_core_capacity_exhausted` | 接管容量不足 | Gauge | `1` | Core | `cluster_id` | 本轮因活动集群、资源或并发恢复预算不足而等待时为 1。 |
| `kibikv_core_lease_ack_age_seconds` | 距上次续租确认的时间 | Gauge | `s` | Core | `cluster_id` | 从最后一次成功续租的请求发出到采样的秒数。尚未确认或本机为备节点时缺测。 |
| `kibikv_core_ownership_age_seconds` | 距上次确认 Master 身份的时间 | Gauge | `s` | Core | `cluster_id` | 从最近一次成功确认 Master 身份的请求发出到采样的秒数。尚未确认或本机为备节点时缺测。 |
| `kibikv_core_progress_age_seconds` | 距上次自检或恢复进展的时间 | Gauge | `s` | Core | `cluster_id` | 从最近一次完成自检或恢复步骤到采样的秒数。首次检查前从开始接管时算起。备节点缺测。 |
| `kibikv_core_election_attempts_total` | 选主尝试次数 | Sum | `1` | Core | `cluster_id` | 本节点通过容量检查后参与选主的次数，包括请求失败和其他节点成为 Master 的情况。容量预留本身不计，交回后真正开始竞选才计。 |
| `kibikv_core_leadership_losses_total` | 本节点退出 Master 的次数 | Sum | `1` | Core | `cluster_id` | 本节点停止作为 Master 运行并完成清理的次数，包括手动切换和停机。 |
| `kibikv_core_forward_total` | 转发到 Master 的请求 | Sum | `1` | Core | `cluster_id` | 转给已确认的 Master 的尝试次数。仅首个接入节点记录。 |
| `kibikv_core_slot_move_active` | 在线 slot 迁移中 | Gauge | `1` | Core | `cluster_id` | 本节点正在执行已受理的迁移为 1。只统计执行期间，待核对时另查操作回执和接管受阻指标。 |
| `kibikv_core_slot_moves_total` | 在线 slot 迁移结果 | Sum | `1` | Core | `cluster_id`、`result` | 本机执行结束计一次。committed 为确认完成，aborted 为复制期确认撤销，review 为未确认完成或撤销。排除受理前拒绝和重复查询，进程崩溃可能漏计。 |
| `kibikv_core_slot_copy_cleanup_errors_total` | 迁移副本清理失败 | Sum | `1` | Core | `cluster_id` | 本机确认迁移提交后，删除私有核对副本或同步目录失败的次数。核实原操作号和本机磁盘。 |
| `kibikv_core_write_outcome_unknown_total` | 写入结果未知 | Sum | `1` | Core | `cluster_id` | 本地提交或节点转发未取得明确结果的次数，包括停服证明提交结果未知。按操作 ID 查证，不能按失败重发。 |
| `kibikv_core_takeover_duration_seconds` | Master 接管耗时 | Histogram | `s` | Core | `cluster_id` | 从本节点开始参与选主到成为 Master 并首次就绪的秒数。仅统计成功就绪的样本，不含等待旧租约过期的时间。 |

### 告警外发

| 指标名 | 简称 | 类型 | 单位 | 来源 | 额外属性 | 含义与判读 |
| --- | --- | --- | --- | --- | --- | --- |
| `kibikv_alert_queue_depth` | 等待外发的通知 | Gauge | `1` | Core | — | 当前等待处理的通知记录数，不含正在发送的记录。告警引擎未启用时缺测。 |
| `kibikv_alert_delivery_failures_total` | 外发未全部成功 | Sum | `1` | Core | — | 本次启动后至少一个渠道投递失败的通知记录数，多渠道失败只计一次。另查通知历史区分部分与全部失败。 |
| `kibikv_alert_queue_dropped_total` | 外发队列满丢弃 | Sum | `1` | Core | — | 本次启动后因外发队列已满而未入队的记录数。与持久化历史中的跨重启累计分开观察。 |

### etcd 请求与所有权

| 指标名 | 简称 | 类型 | 单位 | 组件 | 额外属性 | 含义与判读 |
| --- | --- | --- | --- | --- | --- | --- |
| `kibikv_coordinator_rpc_total` | 协调器请求 | Sum | `1` | Core | — | Core 驱动完成的一元 RPC 总次数，含启动早期请求。一次调用内的 SDK 重试合在一起。 |
| `kibikv_coordinator_duration_microseconds_total` | RPC累计耗时 | Sum | `us` | Core | — | Core 驱动所有一元 RPC 的耗时之和。与同段请求增量相除可估计平均微秒数。 |
| `kibikv_coordinator_rpc_duration_seconds` | RPC耗时分布 | Histogram | `s` | Core、Proxy | — | 挂接观察器后的一元 RPC 时延。按组件区分 Core 和 Proxy 注册客户端，启动前置检查可能只进原始总数。 |
| `kibikv_coordinator_rpc_failures_total` | RPC失败 | Sum | `1` | Core、Proxy | `code` | 挂接观察器后按 gRPC 状态码累计失败次数。超时等分类与 Core 专项计数可能重叠。 |
| `kibikv_coordinator_timeouts_total` | 协调器超时 | Sum | `1` | Core | — | Core 一元调用返回 DeadlineExceeded 或上下文截止的次数。 |
| `kibikv_coordinator_rejected_total` | 协调器拒绝 | Sum | `1` | Core | — | Core 驱动将错误归为明确拒绝的次数，优先查权限、参数与协调器返回状态。 |
| `kibikv_coordinator_unknown_writes_total` | 结果未知的写入 | Sum | `1` | Core | — | Core 的写、删除或含写入的事务因通信等异常无法判断是否执行的次数。先回读状态再决定是否重试。 |
| `kibikv_coordinator_confirmed_writes_total` | 回读确认写入 | Sum | `1` | Core | — | Core 对不确定写入通过后续核验确认已落地的次数。它只反映可核验路径。 |
| `kibikv_coordinator_lock_held` | 控制权确认 | Gauge | `1` | Core | — | 最近获取或核对 Core 所有权成功为 1，未取得、校验失败或释放为 0。未额外轮询锁。 |
| `kibikv_coordinator_lock_acquire_failures_total` | 获取锁失败 | Sum | `1` | Core | — | Core 获取协调器排他锁失败的次数，检查现有持有者和连接状态。 |
| `kibikv_coordinator_lock_check_failures_total` | 所有权核验失败 | Sum | `1` | Core | — | Core 核对同一版本的拓扑锁时读取失败、记录缺失或持有者不符的次数。 |

### Proxy 注册与续租

| 指标名 | 简称 | 类型 | 单位 | 组件 | 额外属性 | 含义与判读 |
| --- | --- | --- | --- | --- | --- | --- |
| `kibikv_coordinator_registered` | 在线登记状态 | Gauge | `1` | Proxy | — | 注册客户端最近确认本机在线记录归属时为 1，未确认或续租结束为 0。仅注册功能启用时提供。 |
| `kibikv_coordinator_lease_ttl_seconds` | 租约剩余时间 | Gauge | `s` | Proxy | — | 按有效续租确认和本地时间估算的剩余秒数。结合注册状态判断，不能当成远端实时查询。 |
| `kibikv_coordinator_keepalive_age_seconds` | 距上次续租确认的时间 | Gauge | `s` | Proxy | — | 距最近一次有效续租确认的秒数。尚无确认记录时缺测。 |
| `kibikv_coordinator_keepalive_responses_total` | 续租确认 | Sum | `1` | Proxy | — | 收到 TTL 大于零的有效续租响应总数。长期停止增长时结合剩余时间核对。 |
| `kibikv_coordinator_keepalive_failures_total` | 续租异常退出 | Sum | `1` | Proxy | — | 建立续租失败、流关闭或登记归属变化等导致续租意外结束的累计次数。排除正常关闭。 |
| `kibikv_coordinator_registration_retries_total` | 在线登记重试 | Sum | `1` | Proxy | — | 在线登记循环进入重试的次数，可与 RPC 失败码对照。 |
| `kibikv_coordinator_registration_repairs_total` | 在线记录修复 | Sum | `1` | Proxy | — | 租约仍在但在线键缺失时，补写并确认成功的累计次数。 |

### HA 巡检与主库切换

| 指标名 | 简称 | 类型 | 单位 | 组件 | 额外属性 | 含义与判读 |
| --- | --- | --- | --- | --- | --- | --- |
| `kibikv_ha_health_available` | 巡检样本可用 | Gauge | `1` | HA、Core | `cluster_id` | 独立 HA 无集群标签，内置 HA 由 Master 上报并带集群标签，以下四项相同。最近一次 HA 轮询成功取得有效的健康样本为 1，取不到为 0。为 0 时本轮节点数会缺失。 |
| `kibikv_ha_proxies` | 受检代理数 | Gauge | `1` | HA、Core | `cluster_id` | HA 轮询样本中按代理标识统计的 Proxy 总数，包含异常和缺测成员。 |
| `kibikv_ha_proxies_alive` | 正常代理数 | Gauge | `1` | HA、Core | `cluster_id` | HA 把状态判为存活的 Proxy 数。与同轮受检代理数比较。 |
| `kibikv_ha_servers` | 受检节点数 | Gauge | `1` | HA、Core | `cluster_id` | 轮询结果中按地址计数的存储节点总数，包含主库与副本。 |
| `kibikv_ha_servers_ready` | 同步就绪节点数 | Gauge | `1` | HA、Core | `cluster_id` | 巡检判为同步就绪的节点数，包括角色正确的主库以及上游匹配且链路正常的副本。 |
| `kibikv_ha_failure_detection_duration_seconds` | 故障确认耗时 | Histogram | `s` | HA、Core | `source` | 独立 HA 统计从首次发现异常到再次探测确认故障的时间，内置 core 记录各组首次通过再次探测确认故障的耗时，Sentinel 从主观到客观下线。每台 Sentinel 分别计时，样本数不等于故障次数。 |
| `kibikv_ha_election_duration_seconds` | 候选选择与选举耗时 | Histogram | `s` | HA、Core | `source`、`success` | 独立 HA 和内置 core 记录本地选择副本所用时间，Sentinel 记录发起选举到结果确认的耗时。按来源和成功标记分开分析。 |
| `kibikv_ha_route_convergence_duration_seconds` | 路由下发耗时 | Histogram | `s` | Core | `source`、`success` | 内置 core 统计锁定状态的新路由下发与核对。其他来源统计 Core 最终下发变更路由至得到确认或报错的单次耗时，区分普通提升、带停服入口的 HA 提升、主库计划切换与 Sentinel。ha_deferred 成功表示其余入口已确认，停服入口待补发。ha_retained 计原路由重新下发，无角色变化。没有受影响的 slot 或代理时不计。 |
| `kibikv_ha_subscription_failures_total` | 选举订阅失败 | Sum | `1` | Core | `source` | Core 独立监听 Sentinel 选举事件失败的次数。上升时检查订阅权限和网络，原有主库切换通知通道独立。 |

### 主库地址核对

| 指标名 | 简称 | 类型 | 单位 | 组件 | 额外属性 | 含义与判读 |
| --- | --- | --- | --- | --- | --- | --- |
| `kibikv_ha_identity_probe_duration_seconds` | 地址核对耗时 | Histogram | `s` | Core、Proxy | — | 每轮主库别名探测耗时，包括 Proxy 在 Sentinel 配置版本不变且再次报告同一地址时的复核，以及接收 Core 路由下发时的复核。包括排队、连接、认证和 INFO，截止或取消也计入。无需探测时无新样本，不含获取拓扑锁和路由提交。 |
| `kibikv_ha_identity_addresses_total` | 核对地址数 | Sum | `1` | Core、Proxy | `result` | 每轮按地址去重。ok 取得非空 run_id，failed 表示请求失败或缺少标识，timeout 表示探测超时，canceled 表示执行中取消，skipped 表示截止或取消前未开始。取得标识不代表两个地址相同。 |
| `kibikv_ha_identity_stale_total` | 过期核对批次 | Sum | `1` | Core、Proxy | — | 因监控实例失效、Proxy 拒绝缺少版本或版本过旧的路由下发请求、相关分组状态变化等原因，导致至少一组探测结果作废的批次数。每轮最多一次，进程关闭不计。持续增加时核对拓扑变更与订阅重建记录。 |
| `kibikv_ha_identity_pending_groups` | 待复核组数 | Gauge | `1` | Proxy | — | 采用选举地址后仍未核实旧地址身份的组数，包含已用尽重试次数的组。确认是同一进程或不同主库进程、Core 接受当前地址、选举更新或组退出时移除。与等待下发确认的 slot 数不同。 |
| `kibikv_ha_identity_recovered_total` | 别名收敛次数 | Sum | `1` | Proxy | — | Sentinel 在同一配置版本下再次报告地址或 Core 下发路由后，Proxy 确认两个地址指向同一进程并实际校正主库地址的累计组次，每组每次变更只计一次。首次直接识别、确认是不同主库进程、探测结果失效和重复下发同一地址不计。 |

### Shake 迁移进程

| 指标名 | 简称 | 类型 | 单位 | 组件 | 额外属性 | 含义与判读 |
| --- | --- | --- | --- | --- | --- | --- |
| `kibikv_shake_read_entries_total` | 读取条目 | Sum | `1` | Shake | — | 迁移 worker 已读取的条目总数。多次启动按进程实例分别看。 |
| `kibikv_shake_written_entries_total` | 写入条目 | Sum | `1` | Shake | — | 迁移 worker 记录的已写条目总数。过滤或转换可能使读写数不一致。 |
| `kibikv_shake_read_ops` | 读取速率 | Gauge | `1/s` | Shake | — | Shake 最近统计窗口内每秒读取的条目数。 |
| `kibikv_shake_write_ops` | 写入速率 | Gauge | `1/s` | Shake | — | Shake 最近统计窗口内每秒写入的条目数。持续低于读取速率时核对积压。 |

### Proxy 请求与连接

| 指标名 | 简称 | 类型 | 单位 | 组件 | 额外属性 | 含义与判读 |
| --- | --- | --- | --- | --- | --- | --- |
| `kibikv_proxy_qps` | 请求吞吐 | Gauge | `1/s` | Proxy | — | Proxy 周期统计报告的每秒操作数。窗口与 Core 两帧差分的调用速率可能不同。 |
| `kibikv_proxy_requests_total` | 请求总数 | Sum | `1` | Proxy | — | Proxy 命令统计中的操作累计数，不受 OTLP 请求采样比例影响。 |
| `kibikv_proxy_failures_total` | 代理处理失败 | Sum | `1` | Proxy | — | Proxy 处理操作失败的累计数，与收到的 Redis 错误回复分开记录。 |
| `kibikv_proxy_redis_errors_total` | Redis错误回复 | Sum | `1` | Proxy | — | 已统计操作中响应类型为 Redis 错误的累计数，包括业务命令错误。 |
| `kibikv_proxy_connections` | 当前会话 | Gauge | `1` | Proxy | — | 采样时仍存活的前端客户端会话数。 |
| `kibikv_proxy_connections_total` | 累计会话 | Sum | `1` | Proxy | — | 已创建的客户端会话累计数。查看增量可识别短连接频繁建立。 |
| `kibikv_proxy_input_bytes_total` | 客户端输入量 | Sum | `By` | Proxy | — | 从客户端读入的总字节数，包括已关闭和仍在线的会话。 |
| `kibikv_proxy_output_bytes_total` | 客户端输出量 | Sum | `By` | Proxy | — | 发往客户端的总字节数，包括已关闭和仍在线的会话。 |
| `kibikv_proxy_request_duration_seconds` | 请求分阶段耗时 | Histogram | `s` | Proxy | `command`、`stage` | 采样请求的全程、路由、后端排队、往返、保序等待和写回耗时。按命令和阶段区分，纯本地请求没有后端阶段。 |
| `kibikv_proxy_samples_dropped_total` | 请求样本丢弃 | Sum | `1` | Proxy | — | 观测队列已满或无法完成计时导致的样本丢弃总数，不含后续 SDK 导出失败。 |
| `kibikv_proxy_sample_queue_depth` | 采样队列积压 | Gauge | `1` | Proxy | — | 已完成计时、等待后台生成直方图或链路的请求数。关闭请求采样后缺测。 |
| `kibikv_proxy_sample_queue_capacity` | 采样队列容量 | Gauge | `1` | Proxy | — | 后台请求样本队列能同时容纳的样本数。与导出器批处理队列互相独立。 |

### Proxy 内存与管线

| 指标名 | 简称 | 类型 | 单位 | 组件 | 额外属性 | 含义与判读 |
| --- | --- | --- | --- | --- | --- | --- |
| `kibikv_proxy_cpu_cores` | 代理CPU核数 | Gauge | `{cpu}` | Proxy | — | 沿用 Proxy 既有进程资源采样所得的 CPU 使用核数。与通用进程指标的时间窗口可能不同。 |
| `kibikv_proxy_rss_bytes` | 代理内存读数 | Gauge | `By` | Proxy | — | Proxy 既有资源统计的内存值，Linux 对应 RSS。macOS 该口径可能为零，当前驻留内存优先查通用进程指标。 |
| `kibikv_proxy_heap_bytes` | Go堆内存 | Gauge | `By` | Proxy | — | Go 运行时当前分配给堆对象的字节数，不含堆外缓冲。 |
| `kibikv_proxy_offheap_bytes` | 堆外内存 | Gauge | `By` | Proxy | — | Proxy 内存分配器跟踪的堆外分配字节数。它只是进程驻留内存的一部分。 |
| `kibikv_proxy_gc_total` | GC次数 | Sum | `1` | Proxy | — | Go 进程已经完成的垃圾回收轮数。 |
| `kibikv_proxy_pipeline_pending` | 未完成命令 | Gauge | `1` | Proxy | — | 活跃会话中已接收操作数减去完成数，再对非负差值求和。 |
| `kibikv_proxy_pipeline_pending_bytes` | 管线占用 | Gauge | `By` | Proxy | — | 当前由流水线预算跟踪的在途字节数。高位持续不降时查看慢读连接。 |
| `kibikv_proxy_pipeline_rejected_total` | 管线预算拒绝 | Sum | `1` | Proxy | — | 流水线申请超过允许字节预算而被拒绝的累计次数。 |
| `kibikv_proxy_pipeline_disconnected_total` | 管线慢读断连 | Sum | `1` | Proxy | — | 触发流水线保护并断开慢读客户端的累计次数。 |

### Proxy 后端连接

| 指标名 | 简称 | 类型 | 单位 | 组件 | 额外属性 | 含义与判读 |
| --- | --- | --- | --- | --- | --- | --- |
| `kibikv_proxy_backend_connections` | 后端连接对象 | Gauge | `1` | Proxy | — | 默认的主库、副本和用户连接池中已创建的后端连接对象数，含暂未就绪的对象。 |
| `kibikv_proxy_backend_ready` | 就绪后端连接 | Gauge | `1` | Proxy | — | 共享连接池中连接状态为已连接的对象数。与同口径连接对象总数比较。 |
| `kibikv_proxy_backend_connect_duration_seconds` | 后端建连耗时 | Histogram | `s` | Proxy | `pool` | 记录每次拨号尝试到返回的耗时。共享池和 Reactor 含协议准备，独享连接计至 TCP 或 TLS 建立。 |
| `kibikv_proxy_backend_connect_failures_total` | 后端建连失败 | Sum | `1` | Proxy | `pool` | 每种连接池在建连计时范围内返回错误的次数。失败建连也计入耗时分布。 |
| `kibikv_proxy_backend_retries_total` | 后端建连重试 | Sum | `1` | Proxy | `pool` | 共享连接开启新的建连轮次或 Reactor 失败后再次拨号的次数。不会据此重放已发送命令。 |
| `kibikv_proxy_backend_timeouts_total` | 后端超时 | Sum | `1` | Proxy | `pool`、`phase` | 按连接池与阶段统计建连和读写超时。同一次故障可影响多个连接，不能直接换算失败请求数。 |
| `kibikv_proxy_acl_reconnects_total` | ACL连接重建 | Sum | `1` | Proxy | — | 按用户隔离的后端通道发生重连的累计次数。与共享池建连计数可能重叠。 |

### Proxy 命令与策略

| 指标名 | 简称 | 类型 | 单位 | 组件 | 额外属性 | 含义与判读 |
| --- | --- | --- | --- | --- | --- | --- |
| `kibikv_proxy_command_calls_total` | 分命令调用 | Sum | `1` | Proxy | `command` | 每个已识别命令累计调用次数。未识别命令不单列。 |
| `kibikv_proxy_command_errors_total` | 分命令错误 | Sum | `1` | Proxy | `command` | 每个命令的处理失败与 Redis 错误回复之和，和同命令调用增量配对看错误率。 |
| `kibikv_proxy_command_duration_microseconds_total` | 分命令累计耗时 | Sum | `us` | Proxy | `command` | 每个命令的操作耗时累计微秒数。用区间增量除以同区间调用增量求均值。 |
| `kibikv_proxy_rate_accepted_total` | QPS放行 | Sum | `1` | Proxy | — | 经单代理 QPS 限制器检查后放行的次数。只代表进入限制器的请求。 |
| `kibikv_proxy_rate_rejected_total` | QPS拒绝 | Sum | `1` | Proxy | — | 因单代理 QPS 额度不足被拒绝的次数。与放行增量之和作为拒绝率分母。 |
| `kibikv_proxy_auth_failures_total` | 认证失败 | Sum | `1` | Proxy | — | 代理防暴破统计记录的认证失败累计次数。未启用且没有可见状态时缺测。 |
| `kibikv_proxy_cache_hits_total` | 热键缓存命中 | Sum | `1` | Proxy | — | 读请求在代理热键缓存中命中的次数。 |
| `kibikv_proxy_cache_misses_total` | 热键缓存未命中 | Sum | `1` | Proxy | — | 经过缓存查找但未命中的次数。命中率分母为命中与未命中之和。 |
| `kibikv_proxy_cache_invalidations_total` | 缓存失效 | Sum | `1` | Proxy | — | 代理记入失效统计的累计次数，不等同于本次剩余条目数。 |
| `kibikv_proxy_cache_resident_bytes` | 缓存驻留 | Gauge | `By` | Proxy | — | 热键缓存预算跟踪的当前驻留字节数。 |

### Proxy 命令镜像

| 指标名 | 简称 | 类型 | 单位 | 组件 | 额外属性 | 含义与判读 |
| --- | --- | --- | --- | --- | --- | --- |
| `kibikv_proxy_mirror_queued` | 镜像队列深度 | Gauge | `1` | Proxy | — | 所有镜像通道正在排队等待写出的命令数。 |
| `kibikv_proxy_mirror_queued_bytes` | 镜像排队字节 | Gauge | `By` | Proxy | — | 镜像队列当前占用的字节预算。与队列长度一起判断是否出现大请求。 |
| `kibikv_proxy_mirror_inflight` | 镜像在途 | Gauge | `1` | Proxy | — | 已交给镜像通道处理且尚未结束的请求数，按通道求和。 |
| `kibikv_proxy_mirror_commands_total` | 镜像入队 | Sum | `1` | Proxy | — | 成功进入镜像队列的命令总数，未通过入队检查的请求不在其中。 |
| `kibikv_proxy_mirror_written_total` | 镜像写出 | Sum | `1` | Proxy | — | 已送入镜像后端写出流程的命令总数，不保证目标端执行成功。 |
| `kibikv_proxy_mirror_replies_total` | 镜像回包 | Sum | `1` | Proxy | — | 成功读取到镜像响应的总数，含 Redis 错误响应。 |
| `kibikv_proxy_mirror_redis_errors_total` | 镜像错误回复 | Sum | `1` | Proxy | — | 收到的镜像回包中类型为 Redis 错误的数量。 |
| `kibikv_proxy_mirror_dropped_total` | 镜像丢弃 | Sum | `1` | Proxy | — | 因队列、预算或投递条件不满足等被放弃的镜像命令数。 |
| `kibikv_proxy_mirror_lost_total` | 镜像结果丢失 | Sum | `1` | Proxy | — | 连接中断等导致镜像操作无法得到确定响应的累计数。核对写出量和回复量定位缺口。 |
| `kibikv_proxy_mirror_connect_errors_total` | 镜像建连错误 | Sum | `1` | Proxy | — | 连接镜像目标失败的累计次数。优先核对目标可达性与握手设置。 |
| `kibikv_proxy_mirror_reconnects_total` | 镜像重连 | Sum | `1` | Proxy | — | 镜像通道重连累计次数。频繁增长时与连接错误和丢失计数对照。 |

### Reactor 调度与队列

| 指标名 | 简称 | 类型 | 单位 | 组件 | 额外属性 | 含义与判读 |
| --- | --- | --- | --- | --- | --- | --- |
| `kibikv_reactor_loop_duration_seconds` | 循环忙时 | Histogram | `s` | Proxy | `reactor` | 每轮处理事件和待办工作的耗时，扣除等待 I/O 就绪的时间。按事件循环编号比较。 |
| `kibikv_reactor_loop_lag_seconds` | 定时扫描滞后 | Histogram | `s` | Proxy | `reactor` | 事件循环执行维护扫描时相对预定时刻的滞后。持续抬升时检查单轮忙时与积压。 |
| `kibikv_reactor_queue_depth` | 分队列积压 | Gauge | `1` | Proxy | `reactor`、`queue` | 消息队列、客户端请求环、后端未完成请求、挂起客户端的当前数量。四种队列可能描述同一工作，不能直接求和。 |
| `kibikv_reactor_slow_queue_depth` | 慢路径积压 | Gauge | `1` | Proxy | — | 共用工作池等待执行的慢路径任务数，不含正在执行的任务。 |
| `kibikv_reactor_slow_queue_capacity` | 慢路径容量 | Gauge | `1` | Proxy | — | 慢路径工作池的队列容量，按整个引擎统计。 |
| `kibikv_reactor_slow_rejected_total` | 慢路径拒绝 | Sum | `1` | Proxy | `reactor` | 提交慢路径任务失败的累计次数，包括队列无法接收任务的情况。 |

### Reactor 客户端背压

| 指标名 | 简称 | 类型 | 单位 | 组件 | 额外属性 | 含义与判读 |
| --- | --- | --- | --- | --- | --- | --- |
| `kibikv_reactor_pending_output_bytes` | 待写字节 | Gauge | `By` | Proxy | `reactor` | 最近维护扫描时该循环内客户端等待输出的数据量，包含已就绪但未完全写出的数据。 |
| `kibikv_reactor_write_paused_clients` | 背压暂停会话 | Gauge | `1` | Proxy | `reactor` | 当前因待写量或管线高水位暂停继续读取的客户端数。 |
| `kibikv_reactor_write_pauses_total` | 背压触发 | Sum | `1` | Proxy | `reactor` | 从正常读取进入背压暂停状态的累计次数。同一次持续暂停只记一次。 |
| `kibikv_reactor_write_pause_duration_seconds` | 背压持续时间 | Histogram | `s` | Proxy | `reactor` | 进入暂停到恢复读取或关闭会话的耗时。仍在暂停的会话尚未生成耗时样本。 |
| `kibikv_reactor_write_would_block_total` | 写入暂不可用 | Sum | `1` | Proxy | `reactor` | 非阻塞客户端写操作返回暂时不可写的次数。单个会话可重复触发。 |
| `kibikv_reactor_slow_disconnects_total` | 慢读超时断连 | Sum | `1` | Proxy | `reactor` | 输出受阻持续达到发送超时，事件循环主动断开慢客户端的累计次数。 |

### Core 试排、调度与准入

| 指标名 | 中文名 | 类型 | 单位 | 组件 | 额外属性 | 统计口径 |
| --- | --- | --- | --- | --- | --- | --- |
| `kibikv_core_catalog_placement_total` | 普通试排次数 | Sum | `1` | Core | `result` | 每个节点实际执行的试排按结果累计，未命中缓存才计。feasible 表示找到目标，insufficient_capacity 表示已确定无解，search_exhausted 表示搜索耗尽，candidate_unavailable 表示候选证据不足，stale_snapshot 表示搜索期间依据失效。 |
| `kibikv_core_catalog_placement_steps` | 普通试排搜索步数 | Histogram | `1` | Core | `result` | 每轮实际试排记录一次搜索步数，按试排结果分开。零步表示无需展开搜索。 |
| `kibikv_core_catalog_placement_reused_total` | 复用普通试排结果 | Sum | `1` | Core | — | 同版本、同候选和同资源输入命中普通试排缓存的累计次数，不包含迁出两端的独立核对。 |
| `kibikv_core_catalog_reconcile_queued` | 待领取调度名额 | Gauge | `1` | Core | — | 本节点等待普通任务领取机会的集群与选主版本组合数，包括退避及等待补位的对象。 |
| `kibikv_core_catalog_reconcile_active` | 正在核对任务领取条件 | Gauge | `1` | Core | — | 已获得节点名额且尚未归还的次数，领取后实际执行的任务不占该名额。 |
| `kibikv_core_catalog_reconcile_oldest_seconds` | 队首已等待时间 | Gauge | `s` | Core | — | 从本轮排队到采样时的秒数，队列为空时为零。 |
| `kibikv_core_catalog_reconcile_wait_seconds` | 领取调度等待时间 | Histogram | `s` | Core | — | 从本轮排队到分配名额的耗时，含本轮退避。不含执行任务的时间，取消且未取得名额时没有样本。 |
| `kibikv_core_catalog_reconcile_merged_total` | 合并调度唤醒 | Sum | `1` | Core | — | 同一集群的同一选主版本已排队或正在核对时合并的唤醒累计次数，不合并任务执行记录。 |
| `kibikv_core_catalog_reconcile_retries_total` | 调度退避次数 | Sum | `1` | Core | — | 领取检查失败后进入退避的累计次数，不重发已提交的外部操作。 |
| `kibikv_core_catalog_reconcile_overflow_total` | 队满待重查 | Sum | `1` | Core | — | 本轮队满后首次标记待重查对象的累计次数，持续溢出不重复计。 |
| `kibikv_core_catalog_reconcile_rescans_total` | 队满后取得重查名额 | Sum | `1` | Core | — | 待重查的集群重新取得名额时计一次，实际读取仍须核对身份和版本。 |
| `kibikv_core_catalog_stale_total` | 目录发布已放弃 | Sum | `1` | Core | — | 准备发布时已取消、版本无效或观察到更高版本的累计次数。旧结果不会覆盖当前目录。 |
| `kibikv_core_revision_rereads_total` | 版本下界补读 | Sum | `1` | Core | `cluster_id`、`result` | 当前快照低于要求后按结果计一次。recovered 表示补读满足要求，unavailable 包含已无剩余时间或补读失败。 |
| `kibikv_core_revision_reread_duration_seconds` | 版本下界补读耗时 | Histogram | `s` | Core | `cluster_id` | 从首次快照返回版本不足到补读结束或放弃的耗时，沿用原截止。 |
| `kibikv_core_feature_rejections_total` | 能力准入拒绝 | Sum | `1` | Core | `cluster_id`、`reason` | 按拒绝原因累计。candidate_unavailable 统计迁出两端候选核对不足，candidate_restarted 表示目标进程与预留不一致，slot_move_disabled、slot_move_preflight、slot_target_not_empty、slot_peer_unverified 统计迁移准入失败，task_scope_blocked 和 task_conflict 统计任务范围及冲突拒绝。重复检查可多次计，查询状态不增加。 |
| `kibikv_core_proxy_routes_pending` | 尚缺路由确认的入口 | Gauge | `1` | Core | `cluster_id` | 本任最近一轮应在线数量减已确认数量。仅本任有权、完成身份核对且已开始逐项确认时报告。部分确认仍可见正差额，样本过期、身份冲突、尚未核对或全部停服时缺测。 |

### Proxy 请求成本

| 指标名 | 中文名 | 类型 | 单位 | 组件 | 额外属性 | 统计口径 |
| --- | --- | --- | --- | --- | --- | --- |
| `kibikv_proxy_work_inflight` | 当前在途后端命令 | Gauge | `1` | Proxy | — | 本进程尚未完成的已接手业务帧和迁移辅助帧。逐帧收回或在终止时收回剩余数。 |
| `kibikv_proxy_work_peak` | 在途后端命令峰值 | Gauge | `1` | Proxy | — | 自进程启动以来同时在途的后端命令最大数，进程重启后重计。 |
| `kibikv_proxy_work_planned` | 预计后端命令数 | Histogram | `1` | Proxy | `path` | 每条纳入观测的前端命令一个样本。排除缓存命中后按可用聚合组或逐键数估计，迁移辅助帧不计入。 |
| `kibikv_proxy_work_commands` | 已派发后端命令数 | Histogram | `1` | Proxy | `path` | 每条前端命令被后端发送路径接手的业务帧数，打包仍逐帧计。后端断开时可能未收到或未执行。 |
| `kibikv_proxy_work_connections` | 使用的后端连接数 | Histogram | `1` | Proxy | `path` | 每条前端命令涉及的后端连接对象去重数，含迁移辅助访问。同一连接对象重连不重复计数。 |
| `kibikv_proxy_work_duration_seconds` | 后端工作完成耗时 | Histogram | `s` | Proxy | `path` | 从进入路由到派发结束且最后一份后端工作完成或终止。含本地命中和未发出，不含客户端读走回复的等待时间。 |
| `kibikv_proxy_work_unsent_total` | 未派发后端命令数 | Sum | `1` | Proxy | `path` | 每条前端命令收尾时按预计数超过已接手业务帧数的差额累计。全命中差额为零。 |
| `kibikv_proxy_work_auxiliary_total` | 迁移辅助命令数 | Sum | `1` | Proxy | `path` | 随前端请求完成累计迁移包装、重试、源端未命中探测及前台触发的转储、恢复、复核和清源辅助帧。直接返回业务结果的包装只计入业务帧。 |

观测通过准入并进入路由的 GET、MGET、EXISTS、MSET、DEL、UNLINK，随 Proxy 指标出口启用。`path` 取 `local`（缓存全部命中）、`single`（单键）、`aggregate`（聚合）、`split`（逐键）或 `migration`（涉及迁移回退）。辅助工作只含前台迁移转发，不计后台搬迁、镜像和身份检查。单个请求的完成直方图在结束时记录，在途量随接手及归还实时改变。限流和字节预算仍按原规则判断。

## Core 资源快照

本节各行都带 `scope` 和 `resource`。范围列列出可用的 `scope` 值。除特别说明外，同时覆盖 cluster 与 proxy 的速率在 cluster 层是有效代理速率之和。

### 拓扑与可用性

| 指标名 | 简称 | 类型 | 单位 | 范围 | 含义与判读 |
| --- | --- | --- | --- | --- | --- |
| `kibikv_monitor_proxies` | 已登记代理数 | Gauge | `1` | `cluster` | 当前拓扑中的 Proxy 总数，包含离线入口。 |
| `kibikv_monitor_proxies_online` | 在线代理数 | Gauge | `1` | `cluster` | 基础统计显示在线且未关闭的 Proxy 数。扩展探测失败时可能使用仍在有效期内的基础统计。 |
| `kibikv_monitor_monitor_coverage` | 扩展采集覆盖 | Gauge | `1` | `cluster` | 这一帧取得完整扩展统计且在线的 Proxy 数。与在线代理数比较，原值是台数。 |
| `kibikv_monitor_groups` | 存储组数 | Gauge | `1` | `cluster` | 当前拓扑登记的组数，含没有成员的组。 |
| `kibikv_monitor_primaries_online` | 主库有效数 | Gauge | `1` | `cluster` | 各组第一台节点有未过期且无错误 INFO 样本的组数。表示信息可用，不验证写权限。 |
| `kibikv_monitor_replicas_down` | 异常副本数 | Gauge | `1` | `cluster` | 未取得有效样本，或已报告上游链路且状态不是 up 的副本数。 |
| `kibikv_monitor_groups_with_capacity` | 有容量上限的组数 | Gauge | `1` | `cluster` | 当前有有效主库信息且内存上限大于零的组数。少于总组数时集群内存使用率缺测。 |
| `kibikv_monitor_ha_switches` | 主库地址变化 | Sum | `1` | `cluster` | Core 连续观察到组内第一台节点地址发生变化的累计次数，含手动提升。首次建立基线不计。 |
| `kibikv_monitor_online` | 在线状态 | Gauge | `1` | `proxy`、`group`、`server` | Proxy 在线且未关闭、Server 信息有效或组的主库信息有效时为 1，否则为 0。空组为 0。 |
| `kibikv_monitor_recovery_seconds` | 恢复前异常时长 | Gauge | `s` | `proxy`、`group`、`server` | 从观察到离线到恢复的秒数，只在状态由离线转为在线的那一帧出现。 |
| `kibikv_monitor_group` | 所属组号 | Gauge | `1` | `server` | 该存储节点在当前拓扑内的逻辑组编号。用作标识，不能相加。 |
| `kibikv_monitor_primary` | 主库标志 | Gauge | `1` | `server` | 节点是拓扑当前组的第一台时为 1，其余成员为 0。与服务端实际角色需分别核验。 |
| `kibikv_monitor_replicas` | 组内副本数 | Gauge | `1` | `group` | 当前组除第一台节点以外的成员数。 |
| `kibikv_monitor_replicas_online` | 正常副本数 | Gauge | `1` | `group` | 获取到有效信息且上游链路状态为 up 的组内副本数。 |
| `kibikv_monitor_promoting` | 正在提升 | Gauge | `1` | `group` | 该组处于提升或计划切换流程时为 1，空闲为 0。 |
| `kibikv_monitor_sentinel_mismatch` | 主库认知不一致 | Gauge | `1` | `group` | 已观察到的 Sentinel 主地址不同于 Core 拓扑中的主库时为 1，一致为 0。没有可比较的地址时缺测。 |
| `kibikv_monitor_master_pending_groups` | 路由待核对组数 | Gauge | `1` | `proxy` | 当前代理上已发现主库偏离、仍要确认路由的组数。 |
| `kibikv_monitor_master_oldest_pending_seconds` | 最久路由等待 | Gauge | `s` | `proxy` | 所有待核对组中从首次偏离至本帧的最大秒数。无待核对组时为 0，跨机时钟误差会影响读数。 |

### 业务吞吐与错误

| 指标名 | 简称 | 类型 | 单位 | 范围 | 含义与判读 |
| --- | --- | --- | --- | --- | --- |
| `kibikv_monitor_qps` | 操作速率 | Gauge | `1/s` | `cluster`、`proxy`、`group`、`server`、`command` | 集群取在线代理 QPS 之和，代理用自身采样值，组取主库值，节点用 INFO 瞬时值，命令取各代理调用差分之和。 |
| `kibikv_monitor_connections` | 客户端连接 | Gauge | `1` | `cluster`、`proxy`、`server` | 集群取在线代理活跃会话之和，代理取本机活跃会话，节点取服务端已连接客户端数。前后端连接不能相加。 |
| `kibikv_monitor_calls_per_second` | 调用速率 | Gauge | `1/s` | `cluster`、`proxy` | 连续两帧间代理操作累计数的每秒增量。集群将各代理的有效速率相加。 |
| `kibikv_monitor_errors_per_second` | 错误速率 | Gauge | `1/s` | `cluster`、`proxy`、`command` | 操作处理失败和 Redis 错误回复的每秒增量。命令范围只统计指定命令，集群按有效代理汇总。 |
| `kibikv_monitor_error_percent` | 错误率 | Gauge | `%` | `cluster`、`proxy`、`command` | 错误速率除以调用速率再乘 100，命令范围分母为命令 QPS。分母为零时缺测。 |
| `kibikv_monitor_p99_us` | 单代理P99 | Gauge | `us` | `proxy` | 在线延迟采样窗口内请求耗时的第 99 百分位。需要有效延迟样本。 |
| `kibikv_monitor_p99_max_us` | 最慢代理P99 | Gauge | `us` | `cluster`、`command` | 集群取代理 P99 中最大值，命令取该命令在各代理上的最大 P99。不能当成全局请求分位数。 |
| `kibikv_monitor_avg_us` | 命令平均耗时 | Gauge | `us` | `command` | 指定命令每秒累计耗时增量除以该命令 QPS，按所有有效代理调用量加权。 |
| `kibikv_monitor_usecs_per_second` | 命令耗时增速 | Gauge | `us/s` | `command` | 指定命令累计耗时每秒增加的微秒数。并发执行时一秒累计值可能超过一百万微秒。 |
| `kibikv_monitor_window_errors` | 窗口错误数 | Gauge | `1` | `error` | 在线延迟诊断窗口中某错误码的样本数，跨代理和命令求和。窗口滑动时可下降。 |
| `kibikv_monitor_new_connections_per_second` | 新建会话速率 | Gauge | `1/s` | `cluster`、`proxy` | 代理累计会话数在相邻有效帧之间的每秒增量，集群汇总各入口。 |
| `kibikv_monitor_accepted_per_second` | 近期接入速率 | Gauge | `1/s` | `proxy` | 单个代理最近十秒接入的连接数除以十，使用接入统计自己的短窗口。 |
| `kibikv_monitor_input_bps` | 客户端入流量 | Gauge | `By/s` | `cluster`、`proxy` | 每秒从客户端读取的字节数，含区间内关闭的连接。字段中的 bps 按字节计算。 |
| `kibikv_monitor_output_bps` | 客户端出流量 | Gauge | `By/s` | `cluster`、`proxy` | 每秒发送给客户端的字节数，含区间内关闭的连接。字段中的 bps 按字节计算。 |
| `kibikv_monitor_input_kbps` | 节点入流量 | Gauge | `KiBy/s` | `server` | 存储节点 INFO 报告的瞬时网络接收量，单位为每秒 1024 字节。 |
| `kibikv_monitor_output_kbps` | 节点出流量 | Gauge | `KiBy/s` | `server` | 存储节点 INFO 报告的瞬时网络发送量，单位为每秒 1024 字节。 |

### 资源与内存

| 指标名 | 简称 | 类型 | 单位 | 范围 | 含义与判读 |
| --- | --- | --- | --- | --- | --- |
| `kibikv_monitor_cpu_cores` | CPU使用核数 | Gauge | `{cpu}` | `proxy`、`group`、`server` | 代理沿用自身资源采样，节点用进程用户态和内核态 CPU 秒数差分，组取主库。1 表示占用一个核。 |
| `kibikv_monitor_rss_bytes` | 常驻内存 | Gauge | `By` | `proxy`、`server` | 节点取 INFO 的 used_memory_rss，代理取原有资源统计。macOS 上代理读数可能为零，优先对照进程 RSS。 |
| `kibikv_monitor_used_bytes` | 已用内存 | Gauge | `By` | `cluster`、`group`、`server` | 节点取 used_memory，组取主库，集群按可用主库求和。缺测组不计入合计。 |
| `kibikv_monitor_capacity_bytes` | 内存上限 | Gauge | `By` | `cluster`、`group`、`server` | 节点取 maxmemory，组取主库，集群仅累加正上限。节点零值表示未设置该上限。 |
| `kibikv_monitor_memory_percent` | 内存使用率 | Gauge | `%` | `cluster`、`group`、`server` | 已用内存除以正容量上限再乘 100。集群要求每个组都提供两项数据，不能用各组百分比的均值代替。 |
| `kibikv_monitor_heap_bytes` | 代理Go堆 | Gauge | `By` | `proxy` | 代理 Go 运行时当前已分配的堆内存字节数。 |
| `kibikv_monitor_goroutines` | 代理协程数 | Gauge | `1` | `proxy` | 代理运行时的存活协程数。与会话数和后端等待对照。 |
| `kibikv_monitor_gc_cpu_fraction` | GC时间占比 | Gauge | `1` | `proxy` | Go 进程启动后用于垃圾回收的 CPU 时间占可用 CPU 时间的比例，原始范围 0 到 1。 |
| `kibikv_monitor_gc_pause_ms_per_second` | GC暂停增速 | Gauge | `ms/s` | `cluster`、`proxy` | 相邻帧的累计 GC 暂停毫秒数之差除以秒数。集群汇总各入口，不能当成单次暂停长度。 |
| `kibikv_monitor_gc_per_second` | GC频率 | Gauge | `1/s` | `cluster`、`proxy` | 每秒完成的垃圾回收轮数，集群取各代理之和。 |

### 连接池与流水线

| 指标名 | 简称 | 类型 | 单位 | 范围 | 含义与判读 |
| --- | --- | --- | --- | --- | --- |
| `kibikv_monitor_backend_connections` | 共享后端连接数 | Gauge | `1` | `proxy` | 代理默认的主库、副本和用户连接池的连接对象数，包括建连中或断线等待的对象。 |
| `kibikv_monitor_backend_ready` | 就绪连接数 | Gauge | `1` | `proxy` | 采样时已连接的共享后端对象数。结合连接对象总数判断可用余量。 |
| `kibikv_monitor_pipeline_pending` | 在途命令 | Gauge | `1` | `cluster`、`proxy` | 活跃会话中尚未完成的操作数之和，集群只汇总有扩展统计的代理。 |
| `kibikv_monitor_pipeline_max` | 单会话最大积压 | Gauge | `1` | `proxy` | 当前代理所有活跃会话中最大的未完成命令数。用来识别积压是否集中于个别连接。 |
| `kibikv_monitor_pipeline_pending_bytes` | 流水线在途字节 | Gauge | `By` | `proxy` | 当前代理从流水线预算占用的总字节数。 |
| `kibikv_monitor_pipeline_peak_bytes` | 流水线峰值 | Gauge | `By` | `proxy` | 代理流水线预算记录的最大占用字节数。峰值不会随当前积压排空而立即下降。 |
| `kibikv_monitor_pipeline_rejected_per_second` | 流水线拒绝速率 | Gauge | `1/s` | `cluster`、`proxy` | 代理因总字节预算不足而拒绝申请的每秒次数。 |
| `kibikv_monitor_pipeline_slow_clients_per_second` | 慢读断连速率 | Gauge | `1/s` | `cluster`、`proxy` | 因输出积压触发管线保护而断开客户端的每秒次数。 |
| `kibikv_monitor_acl_backend_connections` | ACL后端连接数 | Gauge | `1` | `proxy` | 按用户隔离的后端连接当前占用的共享名额数。 |
| `kibikv_monitor_acl_backend_rejected_per_second` | ACL名额拒绝速率 | Gauge | `1/s` | `cluster`、`proxy` | 申请 ACL 共享后端连接名额被拒绝的每秒次数。 |
| `kibikv_monitor_acl_backend_reconnects_per_second` | ACL重连速率 | Gauge | `1/s` | `cluster`、`proxy` | ACL 后端首次连接之后再次尝试建连的每秒次数。 |
| `kibikv_monitor_acl_backend_evicted_per_second` | ACL空闲回收速率 | Gauge | `1/s` | `cluster`、`proxy` | 因空闲超时摘除 ACL 共享后端连接的每秒次数。 |

### 事务与复制确认

| 指标名 | 简称 | 类型 | 单位 | 范围 | 含义与判读 |
| --- | --- | --- | --- | --- | --- |
| `kibikv_monitor_exec_prior_error_per_second` | 事务前置错误速率 | Gauge | `1/s` | `cluster`、`proxy` | 事务入队阶段已有错误，执行 EXEC 时因之前的错误而放弃的每秒次数。 |
| `kibikv_monitor_exec_invalidated_per_second` | 事务绑定失效速率 | Gauge | `1/s` | `cluster`、`proxy` | EXEC 前检测到绑定 slot、路由、用户身份或策略条件变化而拒绝执行的每秒次数。 |
| `kibikv_monitor_exec_unknown_per_second` | 事务结果未知速率 | Gauge | `1/s` | `cluster`、`proxy` | EXEC 已发送但不能确认执行结果的每秒次数。先核实数据，避免重复写入。 |
| `kibikv_monitor_wait_lost_per_second` | 写入依赖丢失速率 | Gauge | `1/s` | `cluster`、`proxy` | WAIT 所需原始写连接或依赖失效的每秒次数。同一次等待按首个失败原因计数。 |
| `kibikv_monitor_wait_reply_error_per_second` | 等待回包异常速率 | Gauge | `1/s` | `cluster`、`proxy` | WAIT 被后端拒绝或返回无效响应的每秒次数。正常返回确认副本数不足不计入。 |
| `kibikv_monitor_wait_no_writes_per_second` | 缺少写连接速率 | Gauge | `1/s` | `cluster`、`proxy` | WAIT 执行时当前会话未保留可等待写连接的每秒次数。 |
| `kibikv_monitor_wait_pending_per_second` | 前序请求未完成速率 | Gauge | `1/s` | `cluster`、`proxy` | WAIT 未能在等待预算内等到前序操作完成的每秒次数。 |

### QPS 限制与读路由

| 指标名 | 简称 | 类型 | 单位 | 范围 | 含义与判读 |
| --- | --- | --- | --- | --- | --- |
| `kibikv_monitor_qps_limit` | 单代理限额 | Gauge | `1/s` | `proxy` | 代理配置生效的每秒请求上限，实际是否启用还需核对限制器状态。 |
| `kibikv_monitor_qps_remaining` | 可用令牌 | Gauge | `1/s` | `proxy`、`rule` | 当前可用的请求额度。代理取本机令牌桶估算值，规则取各代理该规则剩余额度之和。 |
| `kibikv_monitor_qps_checked_per_second` | QPS检查速率 | Gauge | `1/s` | `cluster`、`proxy` | 每秒经过代理 QPS 限制器的请求数，包含放行和拒绝。 |
| `kibikv_monitor_qps_rejected_per_second` | QPS拒绝速率 | Gauge | `1/s` | `cluster`、`proxy` | 单代理 QPS 限制器每秒拒绝的请求数，集群汇总有效代理。 |
| `kibikv_monitor_rate_reject_percent` | QPS拒绝比例 | Gauge | `%` | `proxy` | 同一代理的 QPS 拒绝速率除以检查速率再乘 100，无检查时缺测。 |
| `kibikv_monitor_matched_per_second` | 规则命中速率 | Gauge | `1/s` | `rule` | 每秒匹配该策略类型与规则 ID 的次数。版本变更后需要新的连续样本。 |
| `kibikv_monitor_rejected_per_second` | 规则拒绝速率 | Gauge | `1/s` | `rule` | 每秒实际由该规则拒绝的次数，按同一规则在各代理的差分汇总。 |
| `kibikv_monitor_would_reject_per_second` | 观察模式拟拒绝速率 | Gauge | `1/s` | `rule` | 观察模式中本应被规则拒绝但实际未拦截的每秒次数。 |
| `kibikv_monitor_reject_percent` | 规则拒绝比例 | Gauge | `%` | `rule` | 规则实际拒绝速率占匹配速率的百分比，不含仅观察的拟拒绝。 |
| `kibikv_monitor_primary_reads_per_second` | 主库读取速率 | Gauge | `1/s` | `rule` | 按读路由规则最终选择主库的每秒次数。 |
| `kibikv_monitor_replica_reads_per_second` | 副本读取速率 | Gauge | `1/s` | `rule` | 按读路由规则最终选中副本的每秒次数。 |
| `kibikv_monitor_replica_fallback_per_second` | 回退主库速率 | Gauge | `1/s` | `rule` | 优先读副本但最终回到主库的每秒次数。与主库读取量可能重叠。 |
| `kibikv_monitor_replica_reduced_per_second` | 副本降权影响速率 | Gauge | `1/s` | `rule` | 选路过程中遇到有效权重低于满权重的副本候选、受其影响的每秒决策次数。 |

### 热键缓存

| 指标名 | 简称 | 类型 | 单位 | 范围 | 含义与判读 |
| --- | --- | --- | --- | --- | --- |
| `kibikv_monitor_cache_entries` | 缓存条目数 | Gauge | `1` | `proxy` | 代理热键缓存当前保留的条目数量，同名键在不同数据库可分别计数。 |
| `kibikv_monitor_cache_resident_bytes` | 缓存占用 | Gauge | `By` | `cluster`、`proxy` | 当前由代理缓存预算跟踪的常驻字节数，集群取有效代理之和。 |
| `kibikv_monitor_cache_budget_bytes` | 缓存预算 | Gauge | `By` | `proxy` | 单代理配置的正缓存字节上限。未设置正预算时缺测。 |
| `kibikv_monitor_cache_reads_per_second` | 缓存查找速率 | Gauge | `1/s` | `cluster`、`proxy` | 每秒命中与未命中次数之和，只涵盖进入热键缓存查找的读取。 |
| `kibikv_monitor_cache_hits_per_second` | 缓存命中速率 | Gauge | `1/s` | `cluster`、`proxy` | 每秒由热键缓存命中的查找次数。 |
| `kibikv_monitor_cache_hit_percent` | 代理缓存命中率 | Gauge | `%` | `cluster`、`proxy` | 命中速率除以查找速率再乘 100。集群先汇总命中和查找速率再计算，无查找时缺测。 |
| `kibikv_monitor_cache_saved_requests_per_second` | 节省后端请求 | Gauge | `1/s` | `cluster`、`proxy` | 每秒因缓存而免去的后端请求数，依照预算统计中的避免访问计数。 |
| `kibikv_monitor_cache_served_bytes_per_second` | 缓存返回流量 | Gauge | `By/s` | `cluster`、`proxy` | 每秒从热键缓存返回的字节数，用于估计缓存分担的输出带宽。 |
| `kibikv_monitor_cache_invalidations_per_second` | 缓存失效速率 | Gauge | `1/s` | `cluster`、`proxy` | 代理每秒记录的缓存失效次数，结合命中率判断频繁更新的影响。 |
| `kibikv_monitor_cache_budget_rejects_per_second` | 缓存预算拒绝 | Gauge | `1/s` | `cluster`、`proxy` | 每秒因热键缓存预算约束被拒绝的申请次数。 |
| `kibikv_monitor_cache_broadcast_failures_per_second` | 失效传播异常 | Gauge | `1/s` | `cluster`、`proxy` | 每秒丢弃或失败的失效广播数量之和，增长时核对代理间传播状态。 |

### 认证与审计

| 指标名 | 简称 | 类型 | 单位 | 范围 | 含义与判读 |
| --- | --- | --- | --- | --- | --- |
| `kibikv_monitor_locked_ips` | 认证锁定地址数 | Gauge | `1` | `proxy` | 当前被该代理防暴破机制锁定的来源 IP 数。指标只上报数量。 |
| `kibikv_monitor_auth_failures_per_second` | 认证失败速率 | Gauge | `1/s` | `cluster`、`proxy` | 防暴破统计中每秒增加的认证失败次数，集群汇总入口代理。 |
| `kibikv_monitor_acl_managed_drift` | ACL受管项漂移 | Gauge | `1` | `server` | 最新有效 ACL 检查发现节点受管状态偏离为 1，检查正常为 0。缺少对应拓扑或版本的有效检查时缺测。 |
| `kibikv_monitor_audit_storage_error` | 审计存储异常 | Gauge | `1` | `cluster`、`proxy` | 启用审计的实例当前报告存储故障为 1，正常为 0。集群范围只看 Core 自己的审计。 |
| `kibikv_monitor_audit_queue_percent` | 审计队列占用 | Gauge | `%` | `cluster`、`proxy` | 等待处理的审计记录除以队列容量再乘 100。集群范围为 Core 队列，代理范围为各自队列。 |
| `kibikv_monitor_audit_dropped_total` | 审计累计丢弃 | Sum | `1` | `cluster`、`proxy` | 本实例已经丢弃的审计记录数。集群范围为 Core 累计数，不汇总代理。 |
| `kibikv_monitor_audit_dropped_per_second` | 审计丢弃速率 | Gauge | `1/s` | `cluster`、`proxy` | 本实例相邻有效采样间新增的丢弃记录数除以秒数。集群范围只看 Core。 |
| `kibikv_monitor_audit_failures_per_second` | 审计处理失败速率 | Gauge | `1/s` | `cluster`、`proxy` | 本实例审计失败计数的每秒增量。集群范围只看 Core，需另查各代理。 |

### slot 与流量窗口

| 指标名 | 简称 | 类型 | 单位 | 范围 | 含义与判读 |
| --- | --- | --- | --- | --- | --- |
| `kibikv_monitor_slots` | 组内 slot 数 | Gauge | `1` | `group` | 当前分配给该组的 slot 数量，尚未完成迁移的 slot 按当前属组计。无分配时可缺测。 |
| `kibikv_monitor_slots_unassigned` | 未分配 slot 数 | Gauge | `1` | `cluster` | 当前映射为空或尚未指定所属组的 slot 数量。 |
| `kibikv_monitor_slots_pending` | 迁移任务涉及的 slot 数 | Gauge | `1` | `cluster` | 统计已分配且带有迁移动作状态的 slot，包括正在迁移的部分。 |
| `kibikv_monitor_slots_migrating` | 正在迁移的 slot 数 | Gauge | `1` | `cluster` | 仅统计处于 migrating 状态的 slot。 |
| `kibikv_monitor_slot_data_stable` | slot 采集稳定性 | Gauge | `1` | `cluster` | 代理均上报同批次有效窗口、无拓扑变化或丢弃且 slot 归属校验通过时为 1。未采集或不完整为 0。 |
| `kibikv_monitor_key_qps` | 键访问速率 | Gauge | `1/s` | `group`、`slot` | 按代理流量采集窗口把键访问次数折算到每秒，再按 slot 或组汇总。一次多键命令可能产生多次访问。 |
| `kibikv_monitor_key_bytes_per_second` | 键流量速率 | Gauge | `By/s` | `group`、`slot` | 流量窗口统计到的字节数除以窗口秒数，按 slot 或组汇总。与整条连接的网络字节数口径不同。 |
| `kibikv_monitor_key_writes_per_second` | 键写入速率 | Gauge | `1/s` | `group`、`slot` | 流量窗口内记录的键写入次数按秒折算，再按 slot 或组累加。 |
| `kibikv_monitor_key_p99_max_us` | 键访问最慢P99 | Gauge | `us` | `group`、`slot` | 该 slot 在各入口上的采样 P99 最大值，组范围还对所属 slot 取最大值。结合 slot 采集稳定性判断。 |

### slot 迁移调度

| 指标名 | 简称 | 类型 | 单位 | 范围 | 含义与判读 |
| --- | --- | --- | --- | --- | --- |
| `kibikv_monitor_migration_executors` | slot 迁移执行器数 | Gauge | `1` | `cluster` | 当前正在执行 slot 迁移动作的执行器数量，用于核对实际并发。 |
| `kibikv_monitor_migration_interval_us` | slot 迁移基础间隔 | Gauge | `us` | `cluster` | 调度器保存的基础迁移间隔，单位微秒。实际节奏还受调速与暂停影响。 |
| `kibikv_monitor_migration_effective_us` | slot 迁移生效间隔 | Gauge | `us` | `cluster` | 当前调速结果给出的实际延迟微秒数。对比基础间隔判断是否降速。 |
| `kibikv_monitor_migration_parallel` | slot 迁移生效并行度 | Gauge | `1` | `cluster` | 调速后允许并行处理的 slot 迁移任务数。与实际运行执行器数分别观察。 |
| `kibikv_monitor_migration_paused` | slot 迁移暂停 | Gauge | `1` | `cluster` | 当前调速状态要求暂停 slot 迁移为 1，允许继续为 0。 |
| `kibikv_monitor_migration_proxy_p99_us` | 调速参考P99 | Gauge | `us` | `cluster` | 调速器本轮取得的代理延迟 P99 微秒值。没有任何入口样本覆盖时缺测。 |
| `kibikv_monitor_migration_failures` | 异常迁移作业数 | Gauge | `1` | `cluster` | 当前列表中失败或异常停止的数据迁移作业数量。作业恢复或移除后可下降。 |

### 备份覆盖

| 指标名 | 简称 | 类型 | 单位 | 范围 | 含义与判读 |
| --- | --- | --- | --- | --- | --- |
| `kibikv_monitor_backup_groups` | 应备份组 | Gauge | `1` | `cluster` | 当前拓扑中的组数，拓扑缺失时不能将零解读为全部覆盖。 |
| `kibikv_monitor_backup_fresh_groups` | 时限内组数 | Gauge | `1` | `cluster` | 各组最近成功文件中生成时间已知、未超过本集群时效阈值的组数，可能来自不同备份集。 |
| `kibikv_monitor_backup_missing` | 缺少备份 | Gauge | `1` | `cluster` | 备份视图标为缺少备份的对象数量，启用备份并有管理器视图时可见。 |
| `kibikv_monitor_backup_stale` | 过期或未知备份 | Gauge | `1` | `cluster` | 备份视图中过期与时效未知的对象数之和。缺少备份单独统计。 |
| `kibikv_monitor_backup_unavailable` | 备份视图不可用 | Gauge | `1` | `cluster` | 已启用备份但管理器缺失或视图不可用时为 1，可用为 0。未开启备份时缺测。 |
| `kibikv_monitor_backup_used_bytes` | 备份空间占用 | Gauge | `By` | `cluster` | 备份管理器当前统计到的已用字节数。缺测时先检查视图可用性。 |

### 恢复点与演练

| 指标名 | 简称 | 类型 | 单位 | 范围 | 含义与判读 |
| --- | --- | --- | --- | --- | --- |
| `kibikv_monitor_backup_candidate` | 完整候选集 | Gauge | `1` | `cluster` | 有一套与当前稳定拓扑匹配且通过归档静态条件的备份集为 1。仍需核对时效、回读与隔离恢复。 |
| `kibikv_monitor_backup_oldest_seconds` | 最旧快照年龄 | Gauge | `s` | `cluster` | 候选集中最早的文件生成时间距采样时刻的秒数。没有候选时缺测，不能直接推断实际丢失量。 |
| `kibikv_monitor_backup_skew_seconds` | 组间时间差 | Gauge | `s` | `cluster` | 同一候选集内最新与最旧快照的生成时间差。零不证明跨组一致。 |
| `kibikv_monitor_backup_coordinated` | 共同停写证据 | Gauge | `1` | `cluster` | 当前候选集具有有效的协调快照证据为 1，普通快照为 0。 |
| `kibikv_monitor_backup_remote_manifest` | 远端清单证据 | Gauge | `1` | `cluster` | 候选集已确认 S3 清单为 1，本地归档为 0。此值不反映远端实时可达性。 |
| `kibikv_monitor_backup_readback` | 候选集独立回读 | Gauge | `1` | `cluster` | 候选集最近一次操作为已成功完成的完整校验时为 1。归档或补传后需单独重新校验。 |
| `kibikv_monitor_restore_age_seconds` | 距最近成功恢复 | Gauge | `s` | `cluster` | 隔离目标当前来源保留的最近一次成功执行至今的秒数。最近 20 次无成功记录时缺测，预检不计入。 |
| `kibikv_monitor_restore_last_success` | 最近恢复结果 | Gauge | `1` | `cluster` | 目标侧最近一次实际恢复完成为 1，失败或待核对为 0。没有执行记录时缺测，不代表业务验收。 |

### 数据迁移作业

| 指标名 | 简称 | 类型 | 单位 | 范围 | 含义与判读 |
| --- | --- | --- | --- | --- | --- |
| `kibikv_monitor_failed` | 作业异常 | Gauge | `1` | `migration` | 作业失败，或停止时有错误、样本过期、退出码非零之一为 1，其他状态为 0。 |
| `kibikv_monitor_stale` | 作业统计过期 | Gauge | `1` | `migration` | 尚未结束的作业的状态样本已过期为 1。过期时不继续上报吞吐、进度和积压。 |
| `kibikv_monitor_recovering` | 恢复中分片 | Gauge | `1` | `migration` | 当前处于恢复过程的读取分片数量。大于零时应等待恢复后再判断追平。 |
| `kibikv_monitor_reconnect_attempts` | 迁移重连尝试 | Sum | `1` | `migration` | 作业各读取分片累计重连尝试次数之和，含未恢复成功的尝试。 |
| `kibikv_monitor_reconnects` | 迁移重连成功 | Sum | `1` | `migration` | 作业各读取分片已完成重连的累计次数之和。 |
| `kibikv_monitor_read_ops` | 作业读取速率 | Gauge | `1/s` | `migration` | Core 从作业最近有效统计取得的每秒读取条目数。 |
| `kibikv_monitor_write_ops` | 作业写入速率 | Gauge | `1/s` | `migration` | Core 从作业最近有效统计取得的每秒写入条目数。 |
| `kibikv_monitor_pending_entries` | 作业积压 | Gauge | `1` | `migration` | 各写入端尚待处理的条目总数。检查切换条件时应同时核对增量差距。 |
| `kibikv_monitor_rdb_percent` | RDB接收进度 | Gauge | `%` | `migration` | 各分片取已接收与已发送字节较大者后求和，除以已知 RDB 总大小再乘 100。总大小未知时缺测。 |

### 存储命中与淘汰

| 指标名 | 简称 | 类型 | 单位 | 范围 | 含义与判读 |
| --- | --- | --- | --- | --- | --- |
| `kibikv_monitor_hits_per_second` | 键空间命中速率 | Gauge | `1/s` | `server` | 节点 INFO 的 keyspace_hits 计数每秒增量。它描述存储端查找。 |
| `kibikv_monitor_misses_per_second` | 键空间未命中速率 | Gauge | `1/s` | `server` | 节点 INFO 的 keyspace_misses 计数每秒增量。 |
| `kibikv_monitor_hit_percent` | 存储命中率 | Gauge | `%` | `group`、`server` | 节点命中速率除以命中与未命中速率之和再乘 100，组取主库。没有查找时缺测。 |
| `kibikv_monitor_expired_total` | 累计过期键数 | Sum | `1` | `server` | 节点自统计起点以来因到期而移除的键数。 |
| `kibikv_monitor_expirations_per_second` | 键过期速率 | Gauge | `1/s` | `group`、`server` | 节点每秒新增的过期键数，组取主库。集中升高时核对 TTL 分布。 |
| `kibikv_monitor_evicted_total` | 累计淘汰键数 | Sum | `1` | `server` | 节点因内存约束和淘汰策略而驱逐的累计键数。 |
| `kibikv_monitor_evictions_per_second` | 键淘汰速率 | Gauge | `1/s` | `group`、`server` | 节点每秒新增的淘汰键数，组取主库。结合内存上限和使用率判断压力。 |

### 复制与压缩

| 指标名 | 简称 | 类型 | 单位 | 范围 | 含义与判读 |
| --- | --- | --- | --- | --- | --- |
| `kibikv_monitor_replication_offset` | 主复制偏移 | Gauge | `By` | `group`、`server` | 节点 INFO 的 master_repl_offset，组取当前主库。跨复制历史直接相减没有意义。 |
| `kibikv_monitor_replica_offset` | 副本复制偏移 | Gauge | `By` | `server` | 副本上报的 slave_repl_offset 字节位置。先确认上游及复制历史再与主库比较。 |
| `kibikv_monitor_link_up` | 上游链路状态 | Gauge | `1` | `server` | 副本报告上游链路 up 时为 1，其他已报告状态为 0。没有上游状态时缺测。 |
| `kibikv_monitor_last_io_seconds` | 距上游通信时长 | Gauge | `s` | `group`、`server` | 副本报告距上次与主库通信的秒数，组取有效副本中最大值。负值省略。 |
| `kibikv_monitor_lag_bytes` | 复制或迁移积压 | Gauge | `By` | `cluster`、`group`、`server`、`migration` | 节点取可比较的主库与副本的复制偏移量之差，组和集群取有效副本最大差距。迁移作业取尚未结束的各分片已接收与已应用或已发送 AOF 偏移的非负差值之和。 |
| `kibikv_monitor_repl_backlog_size` | 复制积压缓冲上限 | Gauge | `By` | `server` | 节点配置的复制 backlog 字节容量，决定可保留的增量历史规模。 |
| `kibikv_monitor_repl_backlog_histlen` | 复制历史字节数 | Gauge | `By` | `server` | 复制 backlog 当前有效的历史数据字节数。可用于判断部分重同步可利用的历史范围。 |
| `kibikv_monitor_repl_compressed_links` | 压缩复制链路数 | Gauge | `1` | `server` | 当前已协商复制压缩且具备有效计数的副本链路数。没有压缩链路时省略。 |
| `kibikv_monitor_repl_compressed_bytes` | 压缩后复制量 | Gauge | `By` | `server` | 当前压缩链路各自累计的压缩后字节总和。连接断开或重建后可能下降。 |
| `kibikv_monitor_repl_uncompressed_bytes` | 压缩前复制量 | Gauge | `By` | `server` | 当前压缩链路各自累计的原始字节总和。与压缩后字节使用同一组链路。 |
| `kibikv_monitor_repl_compression_ratio` | 复制压缩比 | Gauge | `1` | `server` | 各链路压缩后总字节除以压缩前总字节，原始字节为零时缺测。小于 1 表示节省。 |
| `kibikv_monitor_repl_compression_saved_percent` | 复制节省比例 | Gauge | `%` | `server` | 1 减去按字节加权的压缩比再乘 100。负值表示压缩后的字节数反而更多。 |

### 内存碎片与异步回收

| 指标名 | 简称 | 类型 | 单位 | 范围 | 含义与判读 |
| --- | --- | --- | --- | --- | --- |
| `kibikv_monitor_mem_fragmentation_ratio` | 整体内存碎片比 | Gauge | `1` | `server` | 进程常驻内存与已使用内存的比值。除分配器碎片外还包含其他进程开销，低负载时可能显得很高。 |
| `kibikv_monitor_mem_fragmentation_bytes` | 整体内存差额 | Gauge | `By` | `server` | 常驻内存和已使用内存的字节差，允许负值。结合绝对值判断高碎片比是否值得处理。 |
| `kibikv_monitor_allocator_frag_ratio` | 分配器碎片比 | Gauge | `1` | `server` | 分配器活跃页字节数除以实际分配字节数，用于观察分配器内部碎片。 |
| `kibikv_monitor_allocator_frag_bytes` | 分配器碎片量 | Gauge | `By` | `server` | 分配器活跃页与实际分配对象之间的字节差。与整体进程内存差额分开判断。 |
| `kibikv_monitor_active_defrag_running` | 主动整理强度 | Gauge | `1` | `server` | 当前 Valkey 主动碎片整理使用的目标 CPU 百分数，0 表示未运行。沿用 INFO 原始数值，上报单位为 1。 |
| `kibikv_monitor_lazyfree_pending_objects` | 待异步释放对象 | Gauge | `1` | `server` | 已交给后台异步释放但还未完成的对象数量。持续积压时核对大对象删除和内存回落。 |

### 脚本与函数

| 指标名 | 简称 | 类型 | 单位 | 范围 | 含义与判读 |
| --- | --- | --- | --- | --- | --- |
| `kibikv_monitor_number_of_cached_scripts` | 已缓存脚本 | Gauge | `1` | `server` | 当前脚本字典中的 EVAL 系列脚本数量。 |
| `kibikv_monitor_number_of_functions` | 已加载函数 | Gauge | `1` | `server` | 当前节点函数库中已注册的函数总数。 |
| `kibikv_monitor_number_of_libraries` | 已加载函数库 | Gauge | `1` | `server` | 当前节点已加载的函数库数量，一个库可以包含多个函数。 |
| `kibikv_monitor_used_memory_scripts` | 脚本与函数缓存 | Gauge | `By` | `server` | 脚本缓存及函数库缓存占用的总字节数，已包含 EVAL 脚本缓存。 |
| `kibikv_monitor_used_memory_scripts_eval` | EVAL脚本缓存 | Gauge | `By` | `server` | EVAL 系列脚本缓存和相关结构所占字节数。 |
| `kibikv_monitor_used_memory_vm_eval` | EVAL虚拟机 | Gauge | `By` | `server` | EVAL 脚本执行虚拟机当前使用的内存字节数，与脚本缓存分开统计。 |
| `kibikv_monitor_used_memory_vm_functions` | 函数虚拟机 | Gauge | `By` | `server` | 函数执行虚拟机使用的内存字节数。对照函数及函数库数量判断增长来源。 |
| `kibikv_monitor_evicted_scripts` | 累计脚本淘汰 | Sum | `1` | `server` | 节点因脚本缓存淘汰策略移除的脚本数量。与数据键淘汰分别计数。 |
| `kibikv_monitor_script_evictions_per_second` | 脚本淘汰速率 | Gauge | `1/s` | `server` | 相邻有效 INFO 样本中每秒新增的脚本淘汰数，持续增长时检查脚本生成方式。 |

### I/O 线程与事件循环

| 指标名 | 简称 | 类型 | 单位 | 范围 | 含义与判读 |
| --- | --- | --- | --- | --- | --- |
| `kibikv_monitor_io_threads_active` | 多线程I/O启用 | Gauge | `1` | `server` | 节点活跃 I/O 线程数大于一时为 1，否则为 0。该值不能作为线程数量读取。 |
| `kibikv_monitor_io_threaded_reads_processed` | 线程累计读取 | Sum | `1` | `server` | 交由 I/O 线程处理的读取操作累计次数。一次读取可携带多条命令。 |
| `kibikv_monitor_io_threaded_writes_processed` | 线程累计写出 | Sum | `1` | `server` | 交由 I/O 线程处理的网络写出累计次数，与业务写命令数分开统计。 |
| `kibikv_monitor_io_threaded_accept_processed` | 线程累计接入 | Sum | `1` | `server` | 交由 I/O 线程处理的连接接入累计次数。 |
| `kibikv_monitor_io_threaded_poll_processed` | 线程累计轮询 | Sum | `1` | `server` | 由 I/O 线程完成的事件轮询累计次数。 |
| `kibikv_monitor_io_threaded_reads_per_second` | 线程读取速率 | Gauge | `1/s` | `server` | 每秒由 I/O 线程处理的读取操作次数。 |
| `kibikv_monitor_io_threaded_writes_per_second` | 线程写出速率 | Gauge | `1/s` | `server` | 每秒由 I/O 线程处理的网络写出次数。 |
| `kibikv_monitor_io_threaded_accepts_per_second` | 线程接入速率 | Gauge | `1/s` | `server` | 每秒交由 I/O 线程处理的连接接入次数。 |
| `kibikv_monitor_io_threaded_polls_per_second` | 线程轮询速率 | Gauge | `1/s` | `server` | 每秒由 I/O 线程完成的事件轮询次数。 |
| `kibikv_monitor_instantaneous_eventloop_cycles_per_sec` | 节点循环频率 | Gauge | `s` | `server` | 存储节点自己的短窗口每秒事件循环轮数。与 Proxy Reactor 的循环计时区分。 |
| `kibikv_monitor_instantaneous_eventloop_duration_usec` | 节点单轮耗时 | Gauge | `us` | `server` | 存储节点在近期窗口内每轮事件循环的平均微秒数。结合循环频率看单轮处理压力。 |
| `kibikv_monitor_eventloop_priority_cycles` | 累计优先循环 | Sum | `1` | `server` | 进入优先事件处理路径的累计轮数。 |
| `kibikv_monitor_priority_cycles_per_second` | 优先循环速率 | Gauge | `1/s` | `server` | 相邻节点样本间每秒增加的优先事件循环轮数。 |

### 存储节点接入

| 指标名 | 简称 | 类型 | 单位 | 范围 | 含义与判读 |
| --- | --- | --- | --- | --- | --- |
| `kibikv_monitor_connected_priority_clients` | 优先连接数 | Gauge | `1` | `server` | 当前以优先客户端身份连接节点的客户端数量。 |
| `kibikv_monitor_rejected_connections` | 累计拒绝连接 | Sum | `1` | `server` | 节点 INFO 记录的累计连接拒绝数，排查时检查客户端连接上限和预留。 |
| `kibikv_monitor_rejected_connections_per_second` | 节点连接拒绝速率 | Gauge | `1/s` | `server` | 节点每秒新增的连接拒绝次数。 |
| `kibikv_monitor_rejected_priority_connections` | 优先连接累计拒绝 | Sum | `1` | `server` | 节点对优先连接单独记录的累计拒绝次数。应同时检查优先客户端分类和容量。 |
| `kibikv_monitor_priority_rejections_per_second` | 优先连接拒绝速率 | Gauge | `1/s` | `server` | 每秒新增的优先客户端拒绝连接次数。 |

### 后台子进程与写时复制

| 指标名 | 简称 | 类型 | 单位 | 范围 | 含义与判读 |
| --- | --- | --- | --- | --- | --- |
| `kibikv_monitor_total_forks` | 累计派生子进程 | Sum | `1` | `server` | 节点执行 fork 的累计次数。结合持久化和复制事件定位后台任务来源。 |
| `kibikv_monitor_forks_per_second` | 子进程派生频率 | Gauge | `1/s` | `server` | 相邻样本之间 fork 次数的每秒增量，短时任务可表现为小数。 |
| `kibikv_monitor_latest_fork_usec` | 最近派生耗时 | Gauge | `us` | `server` | 最近一次 fork 花费的微秒数。两次派生之间会保持同一个读数。 |
| `kibikv_monitor_current_cow_size` | 当前写时复制量 | Gauge | `By` | `server` | 正在运行的后台子进程报告的写时复制内存字节数。 |
| `kibikv_monitor_current_cow_peak` | 写时复制峰值 | Gauge | `By` | `server` | 当前后台子进程运行期间记录到的写时复制内存峰值字节数。 |

### RDB 快照

| 指标名 | 简称 | 类型 | 单位 | 范围 | 含义与判读 |
| --- | --- | --- | --- | --- | --- |
| `kibikv_monitor_rdb_changes_since_last_save` | 快照后变更 | Gauge | `1` | `server` | 自上次成功保存以来的变更计数，成功保存后可下降。不能直接当成不同键的数量。 |
| `kibikv_monitor_rdb_last_save_time` | 上次成功保存时间 | Gauge | `s` | `server` | 节点记录的最近一次成功保存时间，原值为 Unix 时间戳秒。看板转换为日期显示。 |
| `kibikv_monitor_rdb_bgsave_in_progress` | 后台保存中 | Gauge | `1` | `server` | 后台 RDB 保存进行中为 1，空闲为 0。 |
| `kibikv_monitor_rdb_current_bgsave_time_sec` | 本次保存已用时间 | Gauge | `s` | `server` | 正在执行的后台保存已持续的秒数。空闲时为 0。 |
| `kibikv_monitor_rdb_last_bgsave_time_sec` | 上次保存耗时 | Gauge | `s` | `server` | 最近一次已结束后台保存的持续秒数。尚无有效历史时缺测。 |
| `kibikv_monitor_rdb_last_cow_size` | 上次快照写时复制量 | Gauge | `By` | `server` | 最近一次 RDB 保存过程中记录的写时复制字节数。 |
| `kibikv_monitor_rdb_save_failed` | 最近快照失败 | Gauge | `1` | `server` | 最近一次后台保存结果为 err 时为 1，ok 为 0。没有有效状态时省略。 |

### AOF 持久化

| 指标名 | 简称 | 类型 | 单位 | 范围 | 含义与判读 |
| --- | --- | --- | --- | --- | --- |
| `kibikv_monitor_aof_enabled` | AOF开启状态 | Gauge | `1` | `server` | 节点开启 AOF 持久化时为 1，关闭为 0。关闭时部分 AOF 明细缺测。 |
| `kibikv_monitor_aof_current_size` | AOF当前大小 | Gauge | `By` | `server` | 节点报告的当前 AOF 字节数。与基准大小比较判断文件增长。 |
| `kibikv_monitor_aof_base_size` | AOF基准大小 | Gauge | `By` | `server` | 节点加载或完成重写后记录的 AOF 基准字节数。 |
| `kibikv_monitor_aof_rewrite_in_progress` | 重写进行中 | Gauge | `1` | `server` | AOF 后台重写正在执行为 1，空闲为 0。 |
| `kibikv_monitor_aof_rewrite_scheduled` | 重写已排期 | Gauge | `1` | `server` | 已请求重写但等待执行条件满足时为 1，没有排期为 0。 |
| `kibikv_monitor_aof_current_rewrite_time_sec` | 本次重写已用时间 | Gauge | `s` | `server` | 当前 AOF 重写已经持续的秒数，空闲时为 0。 |
| `kibikv_monitor_aof_last_rewrite_time_sec` | 上次重写耗时 | Gauge | `s` | `server` | 最近一次已结束的 AOF 重写所用秒数。尚无有效历史时缺测。 |
| `kibikv_monitor_aof_last_cow_size` | 上次重写写时复制量 | Gauge | `By` | `server` | 上次 AOF 重写期间记录的写时复制字节数。 |
| `kibikv_monitor_aof_pending_bio_fsync` | 后台刷盘积压 | Gauge | `1` | `server` | 已提交给后台 I/O 线程、仍待完成的 AOF fsync 任务数。 |
| `kibikv_monitor_aof_delayed_fsync` | 累计延迟刷盘 | Sum | `1` | `server` | 节点累计记录的 AOF 刷盘延迟次数。增长时核对存储设备延迟。 |
| `kibikv_monitor_aof_delayed_fsync_per_second` | 刷盘延迟速率 | Gauge | `1/s` | `server` | 相邻有效采样之间每秒新增的 AOF 刷盘延迟次数。 |
| `kibikv_monitor_aof_rewrites_consecutive_failures` | 连续重写失败 | Gauge | `1` | `server` | 截至当前连续失败的 AOF 重写次数。成功后可回落。 |
| `kibikv_monitor_aof_rewrite_failed` | 最近重写失败 | Gauge | `1` | `server` | 最近一次 AOF 后台重写返回 err 时为 1，ok 为 0。 |
| `kibikv_monitor_aof_write_failed` | 最近写入失败 | Gauge | `1` | `server` | 最近一次 AOF 写入状态为 err 时为 1，ok 为 0。出现时优先检查持久化可用性。 |
