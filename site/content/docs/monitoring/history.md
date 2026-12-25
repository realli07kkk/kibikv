---
title: 历史趋势、快照与指标导出
weight: 60
description: 比较变更前后的代理和存储组，导出 CSV，配置 OpenTelemetry、Prometheus 或 Proxy 指标上报。
---

## 对比变更前后

先按[监控与诊断](/docs/monitoring/)启用 Core 历史采集。进入「集群总览 → 历史监控」，选择同一组资源、指标和时段。可比较上一时段、前一天或前一周。按峰值排名找出偏离最大的 Proxy 或 Group。

在异常时间点点击「查看快照」，检查实际采集时刻、事件、可用节点数和诊断快照。指定时间会取该时间或之前最近一帧。代理诊断未开启时不会补出过去的慢请求。进程重启、计数回退、采集不连续时首个速率点可能为空。

选择「导出 CSV」保留查询结果。导出时间使用 UTC，比较曲线保留各自原时间。跨时区排障时标出本地时间与 UTC 的对应关系。

## 选择指标接入方式

| 需求 | 配置或接口 | 验证 |
| --- | --- | --- |
| 向 OpenTelemetry Collector 发送指标、日志和链路 | 在目标进程启动时设置下方的 OTLP 环境变量 | 按服务名核对三种信号和最新时间 |
| Prometheus 抓取集群指标 | Core 管理接口 `GET /api/topom/monitor/metrics/{xauth}` | 查找 `codis_` 前缀以及 `product`、`scope`、`resource` 标签 |
| 读取一张快照 | `GET /api/topom/monitor/snapshot/{xauth}?at=时间戳` | 时间使用 Unix 秒，核对返回值、事件及诊断信息 |
| 查询趋势 | `GET /api/topom/monitor/history/{xauth}` | 核对时间范围，按需增加 `format=csv` |
| 让各 Proxy 主动上报 | 按接收端配置 `metrics_report_server`、`metrics_report_influxdb_server` 或 `metrics_report_statsd_server` | 分别检查 JSON、InfluxDB 或 StatsD 接收端的最新时间和节点标识 |

Prometheus 读取最近一帧。历史和告警均未启用，或尚未采到数据时，接口返回 503。只开[告警](../alerts/)也能提供最近指标，长期回看仍需历史存储。

管理接口需要鉴权。开启管理分权后核实调用身份和签名，保护采集配置及访问日志。Proxy 主动上报使用各自的启动配置和周期，变更后按节点重启、核对接收端，避免把完整运行概览发往未授权地址。

旧版 InfluxDB 若拒绝 `runtime_gc_total_pausems` 的无符号整数，Proxy 会对明确的数字解析错误以有符号整数重试同一采样点。成功后该进程沿用兼容编码。已有支持无符号字段的库保持原类型。确认接收效果时按 `proxy_addr` 查看 `codis_usage` 中的最新记录。

## 接入 OpenTelemetry

先确认 Collector 已启用需要的接收协议，且对应信号有可查询的后端。KibiKV 默认关闭 OTLP。按进程启用，保留原有启动参数，不需要开启 Core 历史、告警或 Proxy 在线诊断。Core 启动的 Shake 子进程会继承它的环境变量。

以下命令在开发机使用本地 Collector，示例 Proxy 仍需按原有流程上线。生产环境应选用受信任的 HTTPS 入口，凭据通过运行环境注入，不要放进 URL。

```sh
env KIBIKV_OTEL_ENABLED=true \
  OTEL_EXPORTER_OTLP_PROTOCOL=grpc \
  OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:4317 \
  ./bin/kibikv-proxy --config=config/proxy.toml
```

| 按需调整 | 设置和影响 |
| --- | --- |
| 改用 OTLP/HTTP | 协议设为 `http/protobuf`，公共端点填 `http://127.0.0.1:4318`，自动追加各信号的路径。单独指定 `OTEL_EXPORTER_OTLP_METRICS_ENDPOINT` 等地址时填完整路径，如 `http://127.0.0.1:4318/v1/metrics` |
| 只上报指标 | 将 `OTEL_LOGS_EXPORTER` 与 `OTEL_TRACES_EXPORTER` 都设为 `none`。三种信号各自支持 `otlp` 和 `none`，指标开关为 `OTEL_METRICS_EXPORTER` |
| 调整指标频率 | `OTEL_METRIC_EXPORT_INTERVAL` 单位毫秒，默认 15000，可设 1000 到 3600000。Core 独立采集集群指标最快每 5 秒一次，启用历史或告警时跟随其采样周期 |
| 调整 Proxy 请求采样 | `KIBIKV_OTEL_SAMPLE_EVERY` 默认 100，每条请求约 1% 概率入样。取值 1 到 1000000 表示约 1/N。仅在小流量验证时设为 1。设为 0 关闭请求样本，保留累计指标和管理接口观测 |
| 停止上报 | 移除 `KIBIKV_OTEL_ENABLED` 或设置 `OTEL_SDK_DISABLED=true`。变更环境变量后重启目标进程 |

按 [Grafana 看板图解](../grafana/)导入模板、固定异常窗口并逐层排查。要确认单个指标的单位、属性和缺测条件，查 [OpenTelemetry 指标字典](../metrics/)。

### 检查上报

1. 按 `service.name` 过滤 `kibikv-proxy`、`kibikv-core`、`kibikv-console`、`kibikv-ha`、`kibikv-admin` 或 `kibikv-shake`。先查 `process.started` 事件与 `kibikv_process_uptime_seconds`，再用 `service.instance.id` 核对同一次启动。日志仅含选定事件。
2. 在已上线的开发 Proxy 上用测试键执行 GET。确认 `kibikv_proxy_requests_total` 增长。请求入样时可查 `redis GET` 链路和 `kibikv_proxy_request_duration_seconds` 直方图。按 `stage=total` 查看总耗时，避免把各阶段重复相加。
3. 在 Core 等两个采集周期。确认 `kibikv_monitor_fresh` 为 1，按 `scope=server` 查 `kibikv_monitor_used_bytes`。这里的 `resource` 可含服务节点地址或规则标识，请限制后端读取权限。不要把同一批节点的集群、组和节点数值相加。

没有数据时先检查协议、端口、单信号覆盖项和 Collector 接收日志。进程启动成功不能证明后端已收到数据。检查 `kibikv_proxy_samples_dropped_total` 和 `kibikv_otel_snapshot_dropped` 判断是否丢样或超出快照预算。导出失败不会把数据暂存到本地等待恢复。

### 用指标定位问题

先按实例拆开数据。耗时直方图的单位是秒，在本地 VictoriaMetrics 中查看同名的 `_count` 是否有增长，再看分布。仅出现指标名或计数为零时，还不能判断一次事件用了多久。

| 现象 | 先看什么 | 如何判断 |
| --- | --- | --- |
| 进程 CPU 或内存升高 | `kibikv_process_cpu_cores`、`kibikv_process_rss_bytes` | CPU 核数需要连续两次采样，1 表示用掉一个核。当前 RSS 在 Linux 和启用 cgo 的 macOS 可用 |
| Proxy 后端慢 | `kibikv_proxy_backend_connect_duration_seconds`、`kibikv_proxy_backend_timeouts_total`、`kibikv_proxy_backend_retries_total` | 按 `pool` 分开看建连和握手，独享连接的握手读写归入 I/O。超时用 `phase=connect` 或 `io` 定位。重试次数表示重新建连，无法据此判断命令执行了几次 |
| Reactor 积压 | `kibikv_reactor_loop_lag_seconds`、`kibikv_reactor_queue_depth`、`kibikv_reactor_slow_queue_depth` | 仅 Reactor 引擎提供。按 `reactor` 区分事件循环，用 `queue` 区分消息、请求环、后端和挂起客户端。慢路径工作池另看队列容量 |
| 客户端读得慢 | `kibikv_reactor_pending_output_bytes`、`kibikv_reactor_write_paused_clients`、`kibikv_reactor_write_pause_duration_seconds` | 先看待写和暂停数，再看恢复或断连后的暂停时长、慢读断连数 |
| 注册、锁或拓扑操作异常 | `kibikv_coordinator_rpc_duration_seconds`、`kibikv_coordinator_rpc_failures_total`、`kibikv_coordinator_lock_held` | etcd 失败按 `code` 分组。Core 锁为 0 表示最近没有确认持有。开启 Proxy 在线注册时，结合 `kibikv_coordinator_registered`、`kibikv_coordinator_keepalive_age_seconds` 和 `kibikv_coordinator_lease_ttl_seconds` 检查续租 |
| 部分节点或整帧缺失 | `kibikv_monitor_collect_duration_seconds`、`kibikv_monitor_collect_failures_total`、`kibikv_monitor_proxy_probe_failures_total` | 先查整帧时效和采集失败，再查 Proxy 探测。个别探测失败时仍可能有新帧 |
| 数据导出间断 | `kibikv_otel_export_failures_total`、`kibikv_otel_queue_depth`、`kibikv_otel_queue_dropped_total` | 按 `signal` 区分出口。日志和链路统计等待交付的记录，指标按周期直发。指标出口故障时，失败数要等后续上报成功才能查到 |

已有 OTLP 面板升级时，核对过期、淘汰、审计丢弃、主库切换、重连及 Server 原始累计计数的类型。这些序列现在按单调累计值上报，可对相邻采样求速率。已带 `_per_second` 的字段直接使用。旧 Prometheus 接口和本地历史的字段与数值保持不变。

### 核对复制动作

在控制面看板查看 `kibikv_dashboard_replication_actions`。`pending` 表示排队，`syncing` 包括已执行但仍在等待记录结果的动作，`synced_failed` 需要核对节点和上游。结合组详情和复制偏移判断，不要只因计数未回落就重新提交。

### 核对主库切换耗时

在[主库切换](../../operations/ha/)前后按 `source` 查三段耗时。

1. `kibikv_ha_failure_detection_duration_seconds` 记录 HA 从疑似到再次探测确认，或单台 Sentinel 从主观下线到客观下线。计划切换可以没有下线样本。
2. `kibikv_ha_election_duration_seconds` 区分 HA 本地副本选择和 Sentinel 选举。按 `success` 分开统计。HA 只巡检时没有候选选择样本。
3. `kibikv_ha_route_convergence_duration_seconds` 记录 Core 最终下发路由到收到确认记录或报错的单次耗时。来源为普通提升、带停服入口的 HA 提升、计划切换或 Sentinel 接管。`source=ha_deferred` 且 `success=true` 表示本轮存活入口已确认。恢复流量前仍需检查重启入口的路由。`source=ha_retained` 表示在提交提升副本的命令前恢复原主库路由，需按 `success` 核对发布结果，统计主库切换次数时排除此项。没有代理或受影响的 slot 时不计时。Sentinel 首次同步时主库地址未变化，或 Core 重启后补发旧路由时，不产生主库切换耗时样本。

主库地址不一致时，另查 `kibikv_ha_identity_probe_duration_seconds`，按组件和实例核对 `kibikv_ha_identity_addresses_total` 的各类结果。无需核对地址别名的轮次不会产生探测样本。探测期间状态变化会丢弃过期结果，查看 `kibikv_ha_identity_stale_total`。Sentinel 在同一配置版本下再次报告同一地址或 Core 再次下发路由时，Proxy 进行的别名复核也计入探测。下发时发生的复核可能与路由下发计时重叠。

按 Proxy 实例查看 `kibikv_ha_identity_pending_groups`，持续非零时检查[主库信息不一致](../../operations/ha/#主库信息不一致时)。`kibikv_ha_identity_recovered_total` 增加表示确认别名后实际校正了地址。待复核组数下降还可能来自确认了不同主库进程，或 Sentinel 报告了更高的配置版本，仍需核对各 slot 路由确认结果。

启用 Core 指标后，每台已登记的 Sentinel 会增加一个只读订阅。订阅权限不足或连接中断时查 `kibikv_ha_subscription_failures_total`。该订阅独立于原有主库切换通知。多台 Sentinel 可以观测到同一次故障，不能按样本数推算故障次数。业务恢复时间请用客户端成功读写的时间核对。

## 对照入口积压与主库切换

查看每台 Proxy 的 `pipeline_pending_bytes`、`pipeline_peak_bytes` 及 `acl_backend_connections`，结合[连接预算](../../operations/proxy-tuning/)定位总额拒绝与慢读断连。`master_pending_groups` 记录尚待核对的组数，`master_oldest_pending_seconds` 表示最久等待秒数。持续不为零时按[接管后待核对事项](../../operations/recovery/)查组号和冲突地址。

`exec_invalidated_per_second` 上升时查绑定 slot、身份和命令策略的变化。`exec_unknown_per_second` 表示已发送 EXEC 后无法确认结果，先查业务数据。`wait_lost_per_second` 表示写入确认失去原连接或依赖，`wait_reply_error_per_second` 表示后端拒绝或回包无效。WAIT 正常返回较小的确认数仍要由应用处理。旧节点可能没有这些指标，不能按零处理。

## 观察 Valkey 节点

选择 Server 资源。先核对 `io_threads_active` 和线程处理速率，再判断是否值得增加线程。脚本频繁淘汰时一起看 `evicted_scripts`、`script_evictions_per_second` 和脚本缓存占用。优先连接拒绝持续增加时核对网段和连接预留。

主库和副本都启用复制压缩且有流量时，可以从主库查看 `repl_compression_saved_percent`，按所有压缩链路的原始字节数加权。负数表示本次累计压缩后更大，空值表示缺少足够数据。修改 `repl-compression` 会重新协商链路，变更前后分段比较。
